// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package tunnel_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Gin-G/public-pool-src/engine/agent/orderauth"
	"github.com/Gin-G/public-pool-src/engine/agent/sitelink"
	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/hub/enrollment"
	"github.com/Gin-G/public-pool-src/engine/hub/store"
	"github.com/Gin-G/public-pool-src/engine/hub/store/storetest"
	"github.com/Gin-G/public-pool-src/engine/hub/tunnel"
	"github.com/Gin-G/public-pool-src/engine/hub/workorders"
	"github.com/Gin-G/public-pool-src/engine/internal/oidctest"
	"github.com/Gin-G/public-pool-src/engine/keys"
	"github.com/Gin-G/public-pool-src/engine/orderjws"
	"github.com/Gin-G/public-pool-src/engine/proof"
)

// fakeSessions plays the product's session backend at the site: every route
// resolves to one local HTTP server (with a WebSocket echo at /ws).
type fakeSessions struct {
	addr string
	mu   sync.Mutex
	got  []api.WorkOrder
}

func (f *fakeSessions) Offer(context.Context) (json.RawMessage, error) {
	return json.RawMessage(`{"phase":"Ready","interfaces":[{"name":"jupyterlab"}]}`), nil
}

func (f *fakeSessions) Handle(_ context.Context, o api.WorkOrder) api.WorkOrderStatus {
	f.mu.Lock()
	f.got = append(f.got, o)
	f.mu.Unlock()
	if o.Type == workorders.TypeSessionStop {
		return api.WorkOrderStatus{State: workorders.StateStopped}
	}
	// A "strip" session asks the hub to strip its path prefix (ADR-0018).
	return api.WorkOrderStatus{State: workorders.StateRunning, Message: "started", StripPrefix: strings.Contains(string(o.Payload), "strip")}
}

func (f *fakeSessions) Resolve(context.Context, string) (string, error)  { return f.addr, nil }
func (f *fakeSessions) Activity(string)                                  {}
func (f *fakeSessions) Reap(context.Context) ([]api.EndedSession, error) { return nil, nil }

func TestSessionThroughTunnel(t *testing.T) {
	defer func(d time.Duration) { tunnel.RecheckEvery = d }(tunnel.RecheckEvery)
	tunnel.RecheckEvery = 200 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st := storetest.New(t)

	// The session: plain HTTP plus a WebSocket echo.
	// Paths are matched by suffix: one session keeps the /s/<route>/ prefix,
	// another has it stripped.
	echo := func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, msg, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), typ, append([]byte("echo: "), msg...)); err != nil {
				return
			}
		}
	}
	session := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/ws"):
			echo(w, r)
		case strings.HasSuffix(r.URL.Path, "/hostile"):
			// A session (or image) trying to reach past its own path.
			w.Header().Set("Service-Worker-Allowed", "/")
			w.Header().Set("Clear-Site-Data", `"cookies"`)
			w.Header().Add("Set-Cookie", "wide=1; Path=/; Domain=pool.test")
			w.Header().Add("Set-Cookie", "__Secure-rp_s_aaaaaaaaaaaaaaaa=forged; Path=/s/aaaaaaaaaaaaaaaa/; Secure")
			fmt.Fprint(w, "hostile")
		case strings.HasSuffix(r.URL.Path, "/home"):
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		case strings.HasSuffix(r.URL.Path, "/abs"):
			// As RStudio does: an absolute URL on the public host, and
			// cookies for the whole host.
			w.Header().Add("Set-Cookie", "user-id=x; path=/; HttpOnly; secure")
			w.Header().Add("Set-Cookie", "csrf-token=y")
			w.Header().Set("Location", "https://"+r.Host+"/auth-sign-in?appUri=%2F")
			w.WriteHeader(http.StatusFound)
		default:
			fmt.Fprintf(w, "hello from the session; host=%s path=%s prefix=%s cookie=%q", r.Host, r.URL.Path, r.Header.Get("X-Forwarded-Prefix"), r.Header.Get("Cookie"))
		}
	})
	sessionSrv := httptest.NewUnstartedServer(session)
	var sessionConns atomic.Int64
	sessionSrv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			sessionConns.Add(1)
		}
	}
	sessionSrv.Start()
	defer sessionSrv.Close()

	// The hub: agent listener (TLS) and public listener.
	hubKey := keys.NewMemory() // the hub's work-order key (OpenBao in production)
	svc := &enrollment.Service{Store: st, DefaultTTL: time.Hour, VerificationURI: "https://pool.test/join"}
	enrollAPI := &enrollment.AgentAPI{Svc: svc, JoinBurst: 100, Log: log}
	orders := &workorders.Service{Store: st, Signer: hubKey, Issuer: "https://pool.test"}
	idp := oidctest.New(t)
	reg := &tunnel.Registry{Log: log}
	agentMux := http.NewServeMux()
	enrollAPI.Register(agentMux)
	(&workorders.AgentAPI{Svc: orders, Auth: enrollAPI.SiteFromProof, Log: log}).Register(agentMux)
	(&tunnel.AgentHandler{Reg: reg, Auth: enrollAPI.SiteFromProof}).Register(agentMux)
	agentSrv := httptest.NewTLSServer(agentMux)
	defer agentSrv.Close()
	enrollAPI.BaseURLs = []string{agentSrv.URL}
	hosts, err := tunnel.ParseHosts("pool-sessions-{site}.pool.test")
	if err != nil {
		t.Fatal(err)
	}
	public := (&tunnel.SessionHandler{Hosts: hosts, HubURL: "https://pool.test", Reg: reg, Svc: orders, Log: log}).Wrap(http.NotFoundHandler())
	publicSrv := httptest.NewServer(public)
	defer publicSrv.Close()

	// A joined site (the real enrollment flow).
	key, _ := proof.NewKey()
	jwk := proof.PublicJWK(key)
	fp, _ := proof.Thumbprint(jwk)
	if err := svc.SignedIn(ctx, enrollment.Person{Sub: "jane", Email: "jane@uni.example", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	inv, err := svc.CreateInvitation(ctx, "op", "site-a", "jane", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	dev, err := svc.StartDevice(ctx, api.DeviceEnrollmentRequest{SiteName: "site-a", PublicKey: jwk}, fp, "test")
	if err != nil {
		t.Fatal(err)
	}
	q, err := svc.ConfirmDevice(ctx, "jane", dev.UserCode, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "op", q.ID, ""); err != nil {
		t.Fatal(err)
	}

	// The agent: its key (OpenBao in production), the hub keys it pinned at
	// enrollment, and its check of every order.
	siteKey := keys.FromPrivate(key)
	pinned, _ := hubKey.Keys(ctx)
	cred := &memCred{hub: pinned}
	cred.key, _ = siteKey.Current(ctx)
	verifier := &orderauth.Verifier{Site: "site-a", UserTypes: []string{workorders.TypeSession},
		Login: &orderauth.LoginVerifier{Issuers: []string{idp.URL}, Audiences: []string{"hub-client"}, HTTP: idp.Client()}}
	work := &fakeSessions{addr: strings.TrimPrefix(sessionSrv.URL, "http://")}
	link := &sitelink.Link{HubURL: agentSrv.URL, Site: "site-a", Signer: siteKey, Cred: cred, Verify: verifier,
		HTTP: agentSrv.Client(), Work: work, Log: log,
		OfferEvery: 200 * time.Millisecond, PullEvery: 100 * time.Millisecond,
		TrustEvery: 100 * time.Millisecond, AnnounceWindow: 2 * time.Second}
	go func() { _ = link.Run(ctx) }()
	janeLogin := workorders.WithIDToken(idp.Token(t, "jane", "hub-client", time.Hour))

	eventually(t, "offer and tunnel", func() bool {
		offers, _ := orders.Offers(ctx)
		return len(offers) == 1 && offers[0].Health == workorders.HealthReady && reg.Connected("site-a")
	})

	// Someone else's key can't publish for this site.
	other, _ := proof.NewKey()
	target := agentSrv.URL + api.BasePath + "/sites/site-a/offer"
	req, _ := http.NewRequest("PUT", target, strings.NewReader(`{"phase":"Ready"}`))
	pr, _ := proof.Sign(other, "PUT", target, time.Now())
	req.Header.Set(proof.Header, pr)
	if resp, err := agentSrv.Client().Do(req); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("another key publishing for site-a: %v %v", err, resp.StatusCode)
	}

	// An order slipped into the database without the hub's signature (as by
	// someone with only database access) is refused by the site.
	var forged string
	if err := st.Pool.QueryRow(ctx, `INSERT INTO engine.work_orders (site_name, type, owner_sub, payload, route_id, state, created_at, updated_at)
		VALUES ('site-a', 'session.v1', 'jane', '{}', 'forgedforgedforg', 'queued', now(), now()) RETURNING id`).Scan(&forged); err != nil {
		t.Fatal(err)
	}
	eventually(t, "forged order refused", func() bool {
		got, _ := orders.Get(ctx, forged)
		return got.State == workorders.StateFailed && strings.Contains(string(got.Status), "Unverified")
	})
	// A launch without the owner's sign-in is refused too.
	noLogin, err := orders.Create(ctx, "site-a", workorders.TypeSession, "jane", json.RawMessage(`{}`), "")
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "launch without a sign-in refused", func() bool {
		got, _ := orders.Get(ctx, noLogin.ID)
		return got.State == workorders.StateFailed
	})

	// A session order reaches the site and its status comes back.
	o, err := orders.Create(ctx, "site-a", workorders.TypeSession, "jane", json.RawMessage(`{"interface":"jupyterlab"}`), "", janeLogin)
	if err != nil || o.RouteID == "" {
		t.Fatalf("create: %v %+v", err, o)
	}
	eventually(t, "running", func() bool {
		got, _ := orders.Get(ctx, o.ID)
		return got.State == workorders.StateRunning
	})

	host := "pool-sessions-site-a.pool.test"
	base := "/s/" + o.RouteID + "/"
	if got := hosts.URL("site-a", o.RouteID); got != "https://"+host+base {
		t.Fatalf("URL: %s", got)
	}
	get := func(path, cookie string) (int, string, *http.Response) {
		req, _ := http.NewRequest("GET", publicSrv.URL+path, nil)
		req.Host = host
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp
	}

	// The sessions host serves sessions only: not the console, nothing else.
	if code, _, _ := get("/", ""); code != http.StatusNotFound {
		t.Fatalf("sessions host root: %d", code)
	}
	if code, _, resp := get("/s/"+o.RouteID, ""); code != http.StatusMovedPermanently || resp.Header.Get("Location") != base {
		t.Fatalf("no trailing slash: %d", code)
	}
	// A browser that isn't signed in goes to the console to prove it is the
	// owner's login (ADR-0023 §1), carrying a state the proxy set for it.
	code, _, resp := get(base, "")
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if code != http.StatusSeeOther || loc.Host != "pool.test" || loc.Path != tunnel.AuthorizePath || loc.Query().Get("route") != o.RouteID {
		t.Fatalf("anonymous: %d %s", code, resp.Header.Get("Location"))
	}
	state := loc.Query().Get("state")
	var stateCookie string
	for _, c := range resp.Cookies() {
		if strings.HasPrefix(c.Name, "__Secure-rp_st_") && c.Path == base && c.HttpOnly && c.Secure {
			stateCookie = c.Name + "=" + c.Value
		}
	}
	if state == "" || stateCookie == "" {
		t.Fatalf("no state: %q %+v", state, resp.Cookies())
	}
	// Only the owner's login can get a code (the console checks the person;
	// the service refuses anyone else too).
	jane := signIn(t, st, "jane")
	if _, err := orders.IssueCode(ctx, o.RouteID, "mallory", signIn(t, st, "mallory"), workorders.HashState(state)); err == nil {
		t.Fatal("code issued to someone else")
	}
	code1, err := orders.IssueCode(ctx, o.RouteID, "jane", jane, workorders.HashState(state))
	if err != nil {
		t.Fatal(err)
	}
	authURL := base + "_rp/auth?" + url.Values{"code": {code1}, "state": {state}}.Encode()
	// The link alone, forwarded to another browser (no state cookie): useless.
	if code, _, _ := get(authURL, ""); code != http.StatusForbidden {
		t.Fatalf("forwarded link: %d", code)
	}
	code2, _ := orders.IssueCode(ctx, o.RouteID, "jane", jane, workorders.HashState(state))
	authURL = base + "_rp/auth?" + url.Values{"code": {code2}, "state": {state}}.Encode()
	code, _, resp = get(authURL, stateCookie)
	var cookie string
	for _, c := range resp.Cookies() {
		if strings.HasPrefix(c.Name, "__Secure-rp_s_") && c.Value != "" {
			if c.Path != base || !c.HttpOnly || !c.Secure {
				t.Fatalf("session cookie must be scoped to the session's path: %+v", c)
			}
			cookie = c.Name + "=" + c.Value
		}
	}
	if code != http.StatusSeeOther || cookie == "" || resp.Header.Get("Location") != base {
		t.Fatalf("auth: %d %+v", code, resp.Cookies())
	}
	if code, _, _ := get(authURL, stateCookie); code != http.StatusForbidden {
		t.Fatalf("code reused: %d", code)
	}
	// Served under its prefix (the site didn't ask for it to be stripped).
	code, body, _ := get(base+"lab", cookie+"; other=1")
	if code != http.StatusOK || !strings.Contains(body, "hello from the session") || !strings.Contains(body, "host="+host) || !strings.Contains(body, "path="+base+"lab") {
		t.Fatalf("proxied: %d %s", code, body)
	}
	if strings.Contains(body, "__Secure-rp_s") || !strings.Contains(body, "other=1") {
		t.Fatalf("the hub's cookie must not reach the session (and others must): %s", body)
	}

	// ADR-0029: a session is served only on its own site's host, never in
	// another site's origin (even with its cookie).
	{
		req, _ := http.NewRequest("GET", publicSrv.URL+base+"lab", nil)
		req.Host = "pool-sessions-other.pool.test"
		req.Header.Set("Cookie", cookie)
		if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusNotFound {
			t.Fatalf("session on another site's host: %v %v", err, resp.StatusCode)
		}
	}

	// A WebSocket through the tunnel.
	wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
	defer wcancel()
	ws, _, err := websocket.Dial(wctx, strings.Replace(publicSrv.URL, "http://", "ws://", 1)+base+"ws", &websocket.DialOptions{
		Host: host, HTTPHeader: http.Header{"Cookie": []string{cookie}},
	})
	if err != nil {
		t.Fatalf("websocket: %v", err)
	}
	if err := ws.Write(wctx, websocket.MessageText, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if _, msg, err := ws.Read(wctx); err != nil || string(msg) != "echo: hi" {
		t.Fatalf("echo: %q %v", msg, err)
	}
	ws.Close(websocket.StatusNormalClosure, "")

	// ADR-0026 §2: nothing a session sends reaches past its own path.
	code, _, resp = get(base+"hostile", cookie)
	if code != http.StatusOK || resp.Header.Get("Service-Worker-Allowed") != "" || resp.Header.Get("Clear-Site-Data") != "" {
		t.Fatalf("hostile headers passed: %d %v", code, resp.Header)
	}
	if cs := resp.Header.Values("Set-Cookie"); len(cs) != 1 || cs[0] != "wide=1; Path="+base {
		t.Fatalf("hostile cookies: %q", cs)
	}
	// ADR-0028 §3: a path the browser reads differently from the proxy is
	// refused: an escaped slash would put a session's script (and its
	// service worker's scope) in /s/, over every session.
	for _, p := range []string{"/s/" + o.RouteID + "%2Fsw.js", "/s/" + o.RouteID + "%2fsw.js", base + "%2e%2e/x",
		base + "a%5Cb", base + "a/../b", base + "./lab", base + "a//b"} {
		if code, _, _ := get(p, cookie); code != http.StatusBadRequest {
			t.Errorf("path %s: %d, want 400", p, code)
		}
	}
	// A service worker's script must come from the session's own path.
	{
		req, _ := http.NewRequest("GET", publicSrv.URL+base+"sw.js", nil)
		req.Host = host
		req.Header.Set("Cookie", cookie)
		req.Header.Set("Service-Worker", "script")
		if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("a session's own service worker: %v %v", err, resp.StatusCode)
		}
	}
	// ADR-0028 §6: requests share pooled connections, not one each.
	before := sessionConns.Load()
	for range 20 {
		if code, _, _ := get(base+"lab", cookie); code != http.StatusOK {
			t.Fatalf("proxied: %d", code)
		}
	}
	if n := sessionConns.Load() - before; n > 2 {
		t.Fatalf("20 requests opened %d connections to the session: the proxy isn't reusing them", n)
	}

	// A page elsewhere (here a sibling host, same-site) can't open the
	// session's WebSocket or post to it, even with the cookie attached.
	if _, _, err := websocket.Dial(wctx, strings.Replace(publicSrv.URL, "http://", "ws://", 1)+base+"ws", &websocket.DialOptions{
		Host: host, HTTPHeader: http.Header{"Cookie": []string{cookie}, "Origin": []string{"https://pool.test"}},
	}); err == nil {
		t.Fatal("cross-origin websocket accepted")
	}
	post, _ := http.NewRequest("POST", publicSrv.URL+base+"lab", strings.NewReader("x"))
	post.Host = host
	post.Header.Set("Cookie", cookie)
	post.Header.Set("Origin", "https://evil.example")
	if resp, err := http.DefaultClient.Do(post); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin post: %v %v", err, resp.StatusCode)
	}
	post, _ = http.NewRequest("POST", publicSrv.URL+base+"lab", strings.NewReader("x"))
	post.Host = host
	post.Header.Set("Cookie", cookie)
	post.Header.Set("Origin", "https://"+host)
	if resp, err := http.DefaultClient.Do(post); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("same-origin post: %v %v", err, resp.StatusCode)
	}

	// A session that wants its prefix stripped: it sees /lab, and its
	// redirects to its own root come back under the prefix.
	// The hub's key rotates (OpenBao): the old one endorses the new one, which
	// waits out its announcement window at the site (ADR-0031), so the hub
	// keeps signing this site's orders with the old one meanwhile. The
	// site's key rotates too, and the hub registers the new version.
	hubKey.Rotate()
	siteKey.Rotate()
	newSiteKey, _ := siteKey.Current(ctx)
	eventually(t, "site key registered", func() bool {
		var thumb string
		_ = st.Pool.QueryRow(ctx, "SELECT thumbprint FROM engine.sites WHERE name = 'site-a'").Scan(&thumb)
		return thumb == newSiteKey.Kid
	})
	o2, err := orders.Create(ctx, "site-a", workorders.TypeSession, "jane", json.RawMessage(`{"interface":"strip"}`), "", janeLogin)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "second running", func() bool {
		got, _ := orders.Get(ctx, o2.ID)
		return got.State == workorders.StateRunning
	})
	base2 := "/s/" + o2.RouteID + "/"
	cookie2 := openAs(t, ctx, orders, o2.RouteID, jane, get)
	if code, body, _ := get(base2+"lab", cookie2); code != http.StatusOK || !strings.Contains(body, "path=/lab ") || !strings.Contains(body, "prefix="+strings.TrimSuffix(base2, "/")) {
		t.Fatalf("stripped: %d %s", code, body)
	}
	if _, _, resp := get(base2+"home", cookie2); resp.Header.Get("Location") != base2+"elsewhere" {
		t.Fatalf("redirect not rewritten: %q", resp.Header.Get("Location"))
	}
	_, _, resp = get(base2+"abs", cookie2)
	if resp.Header.Get("Location") != base2+"auth-sign-in?appUri=%2F" {
		t.Fatalf("absolute redirect not rewritten: %q", resp.Header.Get("Location"))
	}
	if cs := resp.Header.Values("Set-Cookie"); len(cs) != 2 || !strings.Contains(cs[0], "Path="+base2) || !strings.Contains(cs[0], "HttpOnly") || !strings.HasSuffix(cs[1], "Path="+base2) {
		t.Fatalf("cookie paths not scoped to the session: %q", cs)
	}
	// One session's cookie doesn't open another.
	if code, _, _ := get(base2, cookie); code != http.StatusSeeOther {
		t.Fatalf("first session's cookie on the second: %d", code)
	}
	// Signing out of the console ends the browser's access to its sessions,
	// including a WebSocket that is already open: the hub checks open
	// connections again every RecheckEvery and closes them.
	dial := func(cookie string) *websocket.Conn {
		t.Helper()
		ws, _, err := websocket.Dial(wctx, strings.Replace(publicSrv.URL, "http://", "ws://", 1)+base2+"ws", &websocket.DialOptions{
			Host: host, HTTPHeader: http.Header{"Cookie": []string{cookie}},
		})
		if err != nil {
			t.Fatalf("websocket: %v", err)
		}
		return ws
	}
	// closes reports whether ws is closed by the hub within d; active sends
	// a message every 100ms meanwhile.
	closes := func(ws *websocket.Conn, d time.Duration, active bool) bool {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			for { // echoes, until the hub closes it
				if _, _, err := ws.Read(ctx); err != nil {
					return
				}
			}
		}()
		deadline := time.After(d)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return true
			case <-deadline:
				return false
			case <-tick.C:
				if active {
					_ = ws.Write(ctx, websocket.MessageText, []byte("typing"))
				}
			}
		}
	}
	open := dial(cookie2)
	if closes(open, 600*time.Millisecond, false) {
		t.Fatal("an open WebSocket closed while its owner is signed in")
	}
	if _, err := st.Pool.Exec(ctx, "DELETE FROM engine.web_sessions WHERE id_hash = $1", jane); err != nil {
		t.Fatal(err)
	}
	if !closes(open, 3*time.Second, false) {
		t.Fatal("an open WebSocket outlived its owner's sign-out")
	}
	if code, _, _ := get(base2+"lab", cookie2); code != http.StatusSeeOther {
		t.Fatalf("after signing out of the console: %d", code)
	}
	// The console login idles out after an hour without use. A terminal in
	// use counts as use; a tab left open with nothing passing doesn't.
	almostIdle := func() *websocket.Conn {
		login := signIn(t, st, "jane")
		ws := dial(openAs(t, ctx, orders, o2.RouteID, login, get))
		if _, err := st.Pool.Exec(ctx, "UPDATE engine.web_sessions SET last_seen = now() - interval '59 minutes 59 seconds' WHERE id_hash = $1", login); err != nil {
			t.Fatal(err)
		}
		return ws
	}
	busy, idle := almostIdle(), almostIdle()
	if closes(busy, 2500*time.Millisecond, true) {
		t.Fatal("a WebSocket in use was closed as if its login had idled out")
	}
	if !closes(idle, 2500*time.Millisecond, false) {
		t.Fatal("an untouched WebSocket kept its login alive")
	}
	busy.Close(websocket.StatusNormalClosure, "")
	jane = signIn(t, st, "jane")

	// Stopping it: the stop order reaches the site; the session is marked stopped.
	stop, err := orders.Create(ctx, "site-a", workorders.TypeSessionStop, "jane", json.RawMessage(`{}`), o.ID)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "stopped", func() bool {
		a, _ := orders.Get(ctx, o.ID)
		b, _ := orders.Get(ctx, stop.ID)
		return a.State == workorders.StateStopped && b.State == workorders.StateStopped
	})
	if code, _, _ := get(base, cookie); code != http.StatusGone {
		t.Fatalf("after stop: %d", code)
	}
	// Someone else can't stop another person's session.
	if _, err := orders.Create(ctx, "site-a", workorders.TypeSessionStop, "mallory", json.RawMessage(`{}`), o.ID); err == nil {
		t.Fatal("mallory stopped jane's session")
	}
	checkMetrics(t, st, orders, reg)

	// The hub's key rotates (ADR-0031). The site sees the new key and waits
	// out its announcement window; meanwhile the hub keeps signing this
	// site's orders with the key it trusts, so launches go on working.
	hubKeys := func() api.HubKeyTrust {
		offers, _ := orders.Offers(ctx)
		var o struct {
			HubKeys api.HubKeyTrust `json:"hubKeys"`
		}
		if len(offers) == 1 {
			_ = json.Unmarshal(offers[0].Offer, &o)
		}
		return o.HubKeys
	}
	oldKey, _ := hubKey.Current(ctx)
	eventually(t, "the earlier rotation's window is over", func() bool {
		k := hubKeys()
		return len(k.Pending) == 0 && slices.Contains(k.Trusted, oldKey.Kid)
	})
	hubKey.Rotate()
	newKey, _ := hubKey.Current(ctx)
	eventually(t, "the site reports the new key pending", func() bool {
		p := hubKeys().Pending
		return len(p) == 1 && p[0].Kid == newKey.Kid
	})
	launch := func(what string) string {
		o, err := orders.Create(ctx, "site-a", workorders.TypeSession, "jane", json.RawMessage(`{"interface":"jupyterlab"}`), "", janeLogin)
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, what, func() bool {
			got, _ := orders.Get(ctx, o.ID)
			return got.State == workorders.StateRunning
		})
		signed := o.Signed // as created: the hub clears it once delivered (ID token retention)
		h, _ := base64.RawURLEncoding.DecodeString(strings.Split(signed, ".")[0])
		var hdr struct {
			Kid string `json:"kid"`
		}
		if err := json.Unmarshal(h, &hdr); err != nil || hdr.Kid == "" {
			t.Logf("header %q of %q: %v", h, signed, err)
		}
		return hdr.Kid
	}
	if kid := launch("a launch during the window"); kid != oldKey.Kid {
		t.Fatalf("during the window the hub signed with %s, not the key the site trusts", kid)
	}
	eventually(t, "the site trusts the new key after its window", func() bool {
		k := hubKeys()
		return len(k.Pending) == 0 && slices.Contains(k.Trusted, newKey.Kid)
	})
	if kid := launch("a launch after the window"); kid != newKey.Kid {
		t.Fatalf("after the window the hub signed with %s, not the new key", kid)
	}
}

// signIn adds a console login for sub and returns its id hash.
func signIn(t *testing.T, st *store.Store, sub string) []byte {
	t.Helper()
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	h := sha256.Sum256(b)
	now := time.Now().UTC()
	if _, err := st.Pool.Exec(context.Background(), `INSERT INTO engine.web_sessions (id_hash, sub, csrf, login_at, last_seen, expires_at)
		VALUES ($1, $2, 'x', $3, $3, $4)`, h[:], sub, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return h[:]
}

// openAs goes through the sessions host's sign-in with a console login.
func openAs(t *testing.T, ctx context.Context, orders *workorders.Service, route string, web []byte,
	get func(path, cookie string) (int, string, *http.Response)) string {
	t.Helper()
	base := "/s/" + route + "/"
	_, _, resp := get(base, "")
	loc, _ := url.Parse(resp.Header.Get("Location"))
	state := loc.Query().Get("state")
	var stateCookie string
	for _, c := range resp.Cookies() {
		if strings.HasPrefix(c.Name, "__Secure-rp_st_") {
			stateCookie = c.Name + "=" + c.Value
		}
	}
	code, err := orders.IssueCode(ctx, route, "jane", web, workorders.HashState(state))
	if err != nil {
		t.Fatal(err)
	}
	_, _, resp = get(base+"_rp/auth?"+url.Values{"code": {code}, "state": {state}}.Encode(), stateCookie)
	for _, c := range resp.Cookies() {
		if strings.HasPrefix(c.Name, "__Secure-rp_s_") && c.Value != "" {
			return c.Name + "=" + c.Value
		}
	}
	t.Fatalf("no session cookie: %+v", resp.Cookies())
	return ""
}

// memCred is the agent's credential Secret, in memory.
type memCred struct {
	mu      sync.Mutex
	key     keys.Key
	hub     []keys.Key
	pending []orderjws.Pending
}

func (c *memCred) Key(context.Context) (keys.Key, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.key, nil
}
func (c *memCred) SetKey(_ context.Context, k keys.Key) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.key = k
	return nil
}
func (c *memCred) HubKeys(context.Context) ([]keys.Key, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hub, nil
}
func (c *memCred) SetHubKeys(_ context.Context, ks []keys.Key) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hub = ks
	return nil
}

func (c *memCred) PendingHubKeys(context.Context) ([]orderjws.Pending, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pending, nil
}
func (c *memCred) SetPendingHubKeys(_ context.Context, ps []orderjws.Pending) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pending = ps
	return nil
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
