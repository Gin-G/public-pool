// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"encoding/json"
	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/hub/enrollment"
	"github.com/Gin-G/public-pool-src/engine/hub/mail"
	"github.com/Gin-G/public-pool-src/engine/hub/store/storetest"
	"github.com/Gin-G/public-pool-src/engine/hub/tunnel"
	"github.com/Gin-G/public-pool-src/engine/hub/workorders"
	"github.com/Gin-G/public-pool-src/engine/keys"
	"github.com/Gin-G/public-pool-src/engine/proof"
)

func TestSafeReturn(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "/",
		"/requests/x":            "/requests/x",
		"/?flash=hi":             "/?flash=hi",
		"https://evil.example":   "/",
		"//evil.example/x":       "/",
		"/\\evil.example":        "/",
		"relative":               "/",
		"/ok\r\nSet-Cookie: x=y": "/",
	} {
		if got := safeReturn(in); got != want {
			t.Errorf("safeReturn(%q) = %q, want %q", in, got, want)
		}
	}
}

type env struct {
	t   *testing.T
	c   *Console
	svc *enrollment.Service
	mux *http.ServeMux
}

// user is a signed-in browser.
type user struct {
	e            *env
	sub          string
	cookie, csrf string
}

func newEnv(t *testing.T) *env {
	s := storetest.New(t)
	if _, err := s.SeedOperators(context.Background(), []string{"op-sub"}); err != nil {
		t.Fatal(err)
	}
	svc := &enrollment.Service{Store: s, DefaultTTL: 24 * time.Hour, VerificationURI: "https://pool.test/join"}
	// Most tests sign people in directly, so they run with "open"; the
	// invited rules have their own test (TestInvitedSignIn).
	c, err := New(Config{PublicURL: "https://pool.test", AgentURL: "https://pool-agents.test", Issuer: "https://idp.test",
		RecoveryKeyFingerprint: "RECOVERY-FP", SignIn: "open"}, svc, s, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	c.Register(mux)
	return &env{t: t, c: c, svc: svc, mux: mux}
}

// signIn creates a session for sub, as the OIDC callback would, signed in loginAge ago.
func (e *env) signIn(sub, email string, loginAge time.Duration) *user {
	e.t.Helper()
	ctx := context.Background()
	if err := e.svc.SignedIn(ctx, enrollment.Person{Sub: sub, Email: email, EmailVerified: true}); err != nil {
		e.t.Fatal(err)
	}
	u := &user{e: e, sub: sub, cookie: randomString(), csrf: randomString()}
	if _, err := e.svc.Store.Pool.Exec(ctx, `INSERT INTO engine.web_sessions (id_hash, sub, email, csrf, login_at, last_seen, expires_at)
		VALUES ($1, $2, $3, $4, $5, now(), now() + interval '1 hour')`, hash(u.cookie), sub, email, u.csrf, time.Now().Add(-loginAge)); err != nil {
		e.t.Fatal(err)
	}
	return u
}

func (e *env) do(u *user, method, path string, form url.Values, origin string) *httptest.ResponseRecorder {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r := httptest.NewRequest(method, "https://pool.test"+path, body)
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if u != nil {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: u.cookie})
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, r)
	return w
}

func (u *user) get(path string) *httptest.ResponseRecorder { return u.e.do(u, "GET", path, nil, "") }

// post submits a same-origin form with the user's CSRF token.
func (u *user) post(path string, form url.Values) *httptest.ResponseRecorder {
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf", u.csrf)
	return u.e.do(u, "POST", path, form, "https://pool.test")
}

// device starts a cluster's device enrollment and returns its code.
func (e *env) device(site string) string {
	e.t.Helper()
	agent, _ := proof.NewKey()
	jwk := proof.PublicJWK(agent)
	fp, _ := proof.Thumbprint(jwk)
	d, err := e.svc.StartDevice(context.Background(), api.DeviceEnrollmentRequest{SiteName: site, PublicKey: jwk, ClusterID: "cluster-uid-42"}, fp, "203.0.113.9")
	if err != nil {
		e.t.Fatal(err)
	}
	return d.UserCode
}

func TestRoles(t *testing.T) {
	e := newEnv(t)
	if w := e.do(nil, "GET", "/", nil, ""); w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/auth/login") {
		t.Fatalf("anonymous: %d %s", w.Code, w.Header().Get("Location"))
	}
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	w := op.get("/")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `aria-current="page">Pool`) || !strings.Contains(w.Body.String(), "No sites yet") {
		t.Fatalf("operator dashboard opens on the Pool tab: %d", w.Code)
	}
	if b := op.get("/?tab=requests").Body.String(); !strings.Contains(b, "No active requests.") || !strings.Contains(b, "Invite a new cluster") {
		t.Fatal("requests tab: empty requests and the invite form")
	}
	// Proxies must not rewrite pages (Cloudflare's email obfuscation hides every address).
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") || !strings.Contains(cc, "no-transform") {
		t.Fatalf("Cache-Control %q", cc)
	}
	// "no-referrer" makes browsers send "Origin: null" on form POSTs, which the CSRF check refuses.
	if rp := w.Header().Get("Referrer-Policy"); rp != "same-origin" {
		t.Fatalf("Referrer-Policy %q: must keep the Origin header on same-origin POSTs", rp)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "form-action 'self' https://idp.test") {
		t.Fatalf("CSP: %s", csp)
	}

	// A member who signs in lands on Launch, with nothing of the operator console.
	jane := e.signIn("jane-sub", "jane@uni.example", time.Minute)
	if w := jane.get("/"); w.Code != http.StatusFound || w.Header().Get("Location") != "/app/" {
		t.Fatalf("jane home: %d %s", w.Code, w.Header().Get("Location"))
	}
	if w := jane.get("/my"); w.Code != 200 || !strings.Contains(w.Body.String(), "access to any site yet") || strings.Contains(w.Body.String(), "Operator console") {
		t.Fatalf("jane /my: %d", w.Code)
	}
	if b := jane.get("/my?tab=requests").Body.String(); !strings.Contains(b, "Ask to host a site") || !strings.Contains(b, "No active requests.") {
		t.Fatal("jane's requests tab: the ask-to-host form and no requests")
	}
	if w := jane.get("/?tab=audit"); w.Code != http.StatusFound || w.Header().Get("Location") != "/app/" {
		t.Fatalf("jane audit log: %d %s", w.Code, w.Header().Get("Location"))
	}
	if w := jane.get("/requests/00000000-0000-0000-0000-000000000000"); w.Code != http.StatusForbidden {
		t.Fatalf("jane request page: %d", w.Code)
	}
	for _, path := range []string{"/invitations", "/hosting-requests/x/approve", "/requests/x/approve", "/requests/x/reject", "/invitations/x/revoke"} {
		if w := jane.post(path, url.Values{"site": {"site-x"}, "owner": {"jane@uni.example"}}); w.Code != http.StatusForbidden {
			t.Errorf("jane POST %s: %d", path, w.Code)
		}
	}
	if invs, _ := e.svc.ListInvitations(context.Background(), "", 10); len(invs) != 0 {
		t.Fatalf("a non-operator created %d invitation(s)", len(invs))
	}

	// Removing an operator ends their operator access at once.
	e.svc.Store.Pool.Exec(context.Background(), "DELETE FROM engine.operators")
	if w := op.get("/"); w.Code != http.StatusFound || w.Header().Get("Location") != "/app/" {
		t.Fatalf("after removal: %d %s", w.Code, w.Header().Get("Location"))
	}
}

func TestNoOperatorsNotice(t *testing.T) {
	e := newEnv(t)
	jane := e.signIn("jane-sub", "jane@uni.example", time.Minute)
	if b := jane.get("/my").Body.String(); strings.Contains(b, "no pool operators yet") || !strings.Contains(b, "jane-sub") {
		t.Fatal("with an operator: no notice, but the subject is shown")
	}
	e.svc.Store.Pool.Exec(context.Background(), "DELETE FROM engine.operators")
	if b := jane.get("/my").Body.String(); !strings.Contains(b, "no pool operators yet") || !strings.Contains(b, "bootstrapOperators: [jane-sub]") {
		t.Fatal("first install: the notice should say how to add yourself")
	}
	// An empty bootstrap list adds nobody; a later non-empty one still applies while there are none.
	if n, _ := e.svc.Store.SeedOperators(context.Background(), nil); n != 0 {
		t.Fatalf("seeded %d from an empty list", n)
	}
	if n, _ := e.svc.Store.SeedOperators(context.Background(), []string{"jane-sub"}); n != 1 {
		t.Fatalf("seeded %d after the upgrade", n)
	}
	if b := jane.get("/"); b.Code != 200 {
		t.Fatalf("jane should now be an operator: %d", b.Code)
	}
}

func TestFormGuards(t *testing.T) {
	e := newEnv(t)
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	e.signIn("jane-sub", "jane@uni.example", time.Minute)
	form := func() url.Values { return url.Values{"csrf": {op.csrf}, "site": {"site-b"}, "owner": {"jane-sub"}} }
	if w := e.do(op, "POST", "/invitations", url.Values{"site": {"site-b"}, "owner": {"jane-sub"}}, ""); w.Code != http.StatusForbidden {
		t.Errorf("missing CSRF: %d", w.Code)
	}
	if w := e.do(op, "POST", "/invitations", url.Values{"csrf": {"wrong"}, "site": {"site-b"}, "owner": {"jane-sub"}}, ""); w.Code != http.StatusForbidden {
		t.Errorf("wrong CSRF: %d", w.Code)
	}
	if w := e.do(op, "POST", "/invitations", form(), "https://evil.example"); w.Code != http.StatusForbidden {
		t.Errorf("cross-origin: %d", w.Code)
	}
	if w := e.do(op, "POST", "/invitations", form(), "null"); w.Code != http.StatusForbidden {
		t.Errorf("opaque origin: %d", w.Code)
	}
	if w := e.do(nil, "POST", "/invitations", form(), ""); w.Code != http.StatusUnauthorized {
		t.Errorf("no session: %d", w.Code)
	}
	if invs, _ := e.svc.ListInvitations(context.Background(), "", 10); len(invs) != 0 {
		t.Fatalf("a refused request created %d invitation(s)", len(invs))
	}
	stale := e.signIn("op-sub", "op@example.org", time.Hour)
	w := stale.post("/invitations", url.Values{"site": {"site-c"}, "owner": {"jane-sub"}, "return": {"/"}})
	loc := w.Header().Get("Location")
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/auth/login?fresh=1&return=") {
		t.Fatalf("stale login: %d %s", w.Code, loc)
	}
	// Back to the form afterwards, with a note that nothing was submitted.
	back, _ := url.QueryUnescape(strings.TrimPrefix(loc, "/auth/login?fresh=1&return="))
	if u, _ := url.Parse(back); u == nil || u.Path != "/" || !strings.Contains(u.Query().Get("flash"), "Nothing was changed yet") {
		t.Fatalf("return to: %s", back)
	}
}

func TestInviteConfirmApprove(t *testing.T) {
	e := newEnv(t)
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	jane := e.signIn("jane-sub", "jane@uni.example", time.Minute)
	mallory := e.signIn("mallory-sub", "mallory@else.example", time.Minute)

	w := op.post("/invitations", url.Values{"site": {"site-a"}, "owner": {"Jane@uni.example"}, "ttl": {"24h"}})
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "flash=") {
		t.Fatalf("invite: %d %s", w.Code, w.Body.String())
	}
	// Someone invited to host a site lands on My sites.
	if w := jane.get("/"); w.Header().Get("Location") != "/my" {
		t.Fatalf("invited jane's home: %s", w.Header().Get("Location"))
	}
	// The invitation waits in Jane's account, with the values to install.
	my := jane.get("/my").Body.String()
	for _, want := range []string{"site-a", "name: site-a", "hubURL: https://pool-agents.test", "recoveryKeyFingerprint: RECOVERY-FP", "issuers: [https://idp.test]", "https://pool.test/join"} {
		if !strings.Contains(my, want) {
			t.Errorf("/my is missing %q", want)
		}
	}
	if strings.Contains(mallory.get("/my").Body.String(), "site-a") {
		t.Fatal("mallory sees jane's invitation")
	}

	code := e.device("site-a")
	// Mallory can look the code up but has no invitation to confirm it with.
	if b := mallory.post("/join", url.Values{"code": {code}}).Body.String(); !strings.Contains(b, "don't have an unused invitation") || strings.Contains(b, "Yes, this is my cluster") {
		t.Fatal("mallory should not be offered a confirmation")
	}
	if w := jane.post("/join", url.Values{"code": {"BCDF-GHJK"}}); w.Code != http.StatusNotFound {
		t.Fatalf("unknown code: %d", w.Code)
	}
	w = jane.post("/join", url.Values{"code": {strings.ToLower(code)}})
	b := w.Body.String()
	if w.Code != 200 || !strings.Contains(b, "cluster-uid-42") || !strings.Contains(b, "203.0.113.9") || !strings.Contains(b, "Yes, this is my cluster") {
		t.Fatalf("confirm page: %d", w.Code)
	}
	inv := regexp.MustCompile(`name="invitation" value="([^"]+)"`).FindStringSubmatch(b)
	if inv == nil {
		t.Fatal("no invitation on the confirm page")
	}
	w = jane.post("/join/confirm", url.Values{"code": {code}, "invitation": {inv[1]}})
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/my?tab=requests&flash=") {
		t.Fatalf("confirm: %d %s", w.Code, w.Body.String())
	}

	// The operator sees who confirmed it, and approves without a fingerprint.
	dash := op.get("/?tab=requests").Body.String()
	rid := regexp.MustCompile(`href="/requests/([0-9a-f-]+)"`).FindStringSubmatch(dash)
	if rid == nil || !strings.Contains(dash, "jane@uni.example") || !strings.Contains(dash, `<span class="kind invited">Invited</span>`) {
		t.Fatal("pending request not on the dashboard")
	}
	page := op.get("/requests/" + rid[1]).Body.String()
	if !strings.Contains(page, "<strong>jane@uni.example</strong> signed in and confirmed") || !strings.Contains(page, "cluster-uid-42") {
		t.Fatal("request page doesn't say who confirmed it")
	}
	w = op.post("/requests/"+rid[1]+"/approve", url.Values{"note": {"ok"}})
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "flash=Approved") {
		t.Fatalf("approve: %d %s", w.Code, w.Header().Get("Location"))
	}
	// Jane's site is a tile under My sites, opening its page in tabs.
	if my := jane.get("/my").Body.String(); !strings.Contains(my, `<a class="tile" href="/sites/site-a">`) || !strings.Contains(my, `aria-label="CPU: 0`) {
		t.Fatal("jane's site isn't a tile under My sites")
	}
	site := jane.get("/sites/site-a").Body.String()
	if !strings.Contains(site, `<div class="gauges large">`) || strings.Contains(site, "Networks sessions at") || !strings.Contains(site, `href="/sites/site-a?tab=networks"`) {
		t.Fatal("the site page opens on Overview, with tabs")
	}
	for tab, want := range map[string]string{"apps": "Templates at site-a", "networks": "Networks sessions at site-a", "limits": "Limits at site-a", "access": "Who may use site-a"} {
		b := jane.get("/sites/site-a?tab=" + tab).Body.String()
		// (Networks has no form while the site lets the hub open no ranges.)
		if !strings.Contains(b, want) || (tab != "networks" && !strings.Contains(b, `name="return" value="/sites/site-a?tab=`+tab+`"`)) {
			t.Errorf("tab %s: missing %q or its return path", tab, want)
		}
	}
	// A form on a tab comes back to that tab.
	if w := jane.post("/sites/site-a/limits", url.Values{"scope": {"site"}, "sessions": {"3"}, "return": {"/sites/site-a?tab=limits"}}); !strings.HasPrefix(w.Header().Get("Location"), "/sites/site-a?tab=limits&flash=") {
		t.Fatalf("limits form: %s", w.Header().Get("Location"))
	}
	// The operator sees the site as a tile, with who to contact and its
	// gauges, and opens it for who approved it.
	pool := op.get("/").Body.String()
	if !strings.Contains(pool, `<a class="tile" href="/sites/site-a">`) || !strings.Contains(pool, "<strong>site-a</strong>") || !strings.Contains(pool, "jane@uni.example") {
		t.Fatal("approved site and its contact aren't a tile on the Pool tab")
	}
	for _, g := range []string{"CPU", "Memory", "GPUs", "Sessions"} {
		if !strings.Contains(pool, `aria-label="`+g+`: 0`) {
			t.Errorf("the site-a tile has no %s gauge", g)
		}
	}
	if site := op.get("/sites/site-a").Body.String(); !strings.Contains(site, "approved by op@example.org") || strings.Contains(site, "approved by op-sub") || !strings.Contains(site, `<div class="gauges large">`) {
		t.Fatal("the site page shows its gauges and its approver by email")
	}
	if reqs := op.get("/?tab=requests").Body.String(); !strings.Contains(reqs, "No active requests.") {
		t.Fatal("approved request should leave Requests")
	}
	// The approval is in the audit log, by email, and filters by site.
	audit := op.get("/?tab=audit&site=site-a").Body.String()
	if !strings.Contains(audit, "<code>site.approve</code>") || !strings.Contains(audit, `title="op-sub">op@example.org</td>`) {
		t.Fatal("audit log: site.approve by op@example.org for site-a")
	}
	if other := op.get("/?tab=audit&site=no-such-site").Body.String(); !strings.Contains(other, "Nothing recorded for this filter.") {
		t.Fatal("audit log site filter")
	}
}

func TestConfirmNeedsFreshLogin(t *testing.T) {
	e := newEnv(t)
	jane := e.signIn("jane-sub", "jane@uni.example", time.Hour)
	inv, err := e.svc.CreateInvitation(context.Background(), "op-sub", "site-a", "jane-sub", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	code := e.device("site-a")
	w := jane.post("/join/confirm", url.Values{"code": {code}, "invitation": {inv.ID}, "return": {"/join?code=" + code}})
	loc := w.Header().Get("Location")
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/auth/login?fresh=1&return=") {
		t.Fatalf("stale confirm: %d %s", w.Code, loc)
	}
	// Coming back lands on the confirm page with the code already looked up.
	back, _ := url.QueryUnescape(strings.TrimPrefix(loc, "/auth/login?fresh=1&return="))
	page := jane.get(back).Body.String()
	if !strings.Contains(page, "Yes, this is my cluster") || !strings.Contains(page, "Nothing was changed yet") {
		t.Fatalf("back at %s: confirm page with the code expected", back)
	}
	if reqs, _ := e.svc.ListRequests(context.Background(), 10); len(reqs) != 0 {
		t.Fatal("a stale sign-in confirmed a cluster")
	}
}

func TestCodeLookupsAreLimited(t *testing.T) {
	e := newEnv(t)
	jane := e.signIn("jane-sub", "jane@uni.example", time.Minute)
	last := 0
	for i := 0; i < 11; i++ {
		last = jane.post("/join", url.Values{"code": {"BCDF-GHJK"}}).Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("11th lookup: %d", last)
	}
	// Confirming draws on the same budget: guessing codes there is no
	// cheaper (ADR-0028 §6).
	bob := e.signIn("bob-sub", "bob@uni.example", time.Minute)
	for i := 0; i < 11; i++ {
		last = bob.post("/join/confirm", url.Values{"code": {"BCDF-GHJK"}, "invitation": {"00000000-0000-0000-0000-000000000000"}}).Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("11th confirm: %d", last)
	}
}

func TestHostingRequestFlow(t *testing.T) {
	e := newEnv(t)
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	jane := e.signIn("jane-sub", "jane@uni.example", time.Minute)
	w := jane.post("/my/hosting-requests", url.Values{"site": {"uni-gpu1"}, "organization": {"Uni"}, "note": {"4 GPUs"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("ask: %d %s", w.Code, w.Body.String())
	}
	dash := op.get("/?tab=requests").Body.String()
	id := regexp.MustCompile(`action="/hosting-requests/([0-9a-f-]+)/approve"`).FindStringSubmatch(dash)
	if id == nil || !strings.Contains(dash, "4 GPUs") || !strings.Contains(dash, `<span class="kind request">Request</span>`) || !strings.Contains(dash, `count attention">1<`) {
		t.Fatal("hosting request not on the dashboard")
	}
	if w := op.post("/hosting-requests/"+id[1]+"/approve", url.Values{"ttl": {"72h"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("approve hosting: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(jane.get("/my").Body.String(), "name: uni-gpu1") {
		t.Fatal("invitation not under My sites")
	}
}

func TestInvitedSignIn(t *testing.T) {
	e := newEnv(t)
	e.c.cfg.SignIn = "invited"
	ctx := context.Background()
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	stranger := e.signIn("stranger-sub", "stranger@else.example", time.Minute)

	// Someone with no reason to be here has no session.
	if w := stranger.get("/my"); w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/auth/login") {
		t.Fatalf("uninvited: %d %s", w.Code, w.Header().Get("Location"))
	}
	if ok, _ := e.svc.MaySignIn(ctx, "stranger-sub", "stranger@else.example", true); ok {
		t.Fatal("uninvited person may sign in")
	}
	// Invited by email: let in only when the identity provider verified that email.
	w := op.post("/invitations", url.Values{"site": {"site-a"}, "owner": {"New@Uni.example"}, "ttl": {"24h"}})
	loc := w.Header().Get("Location")
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/invitations/") {
		t.Fatalf("invite: %d %s", w.Code, loc)
	}
	if ok, _ := e.svc.MaySignIn(ctx, "new-sub", "new@uni.example", false); ok {
		t.Fatal("unverified email let in")
	}
	if ok, _ := e.svc.MaySignIn(ctx, "new-sub", "new@uni.example", true); !ok {
		t.Fatal("invited email not let in")
	}
	// The operator gets a message to send; the hub sends nothing.
	page := op.get(strings.SplitN(loc, "?", 2)[0]).Body.String()
	for _, want := range []string{"Let them know", "https://pool.test/my", "New@Uni.example", "site-a"} {
		if !strings.Contains(page, want) {
			t.Errorf("invitation page is missing %q", want)
		}
	}
	// Once signed in (claiming it), they're in; revoking it ends their session.
	newbie := e.signIn("new-sub", "new@uni.example", time.Minute)
	if w := newbie.get("/my"); w.Code != 200 || !strings.Contains(w.Body.String(), "name: site-a") {
		t.Fatalf("invited person: %d", w.Code)
	}
	invs, _ := e.svc.ListInvitations(ctx, "new-sub", 10)
	if err := e.svc.RevokeInvitation(ctx, "op-sub", invs[0].ID); err != nil {
		t.Fatal(err)
	}
	if w := newbie.get("/my"); w.Code != http.StatusFound {
		t.Fatalf("after revocation: %d", w.Code)
	}
	// Operators always; and anyone while there are no operators (first install).
	if w := op.get("/"); w.Code != 200 {
		t.Fatalf("operator: %d", w.Code)
	}
	e.svc.Store.Pool.Exec(ctx, "DELETE FROM engine.operators")
	if w := stranger.get("/my"); w.Code != 200 || !strings.Contains(w.Body.String(), "no pool operators yet") {
		t.Fatalf("first install: %d", w.Code)
	}
}

type fakeMail struct {
	sent []mail.Message
	fail error
}

func (f *fakeMail) Send(_ context.Context, m mail.Message) error {
	if f.fail != nil {
		return f.fail
	}
	f.sent = append(f.sent, m)
	return nil
}

func TestInvitationEmail(t *testing.T) {
	e := newEnv(t)
	fm := &fakeMail{}
	e.c.cfg.Mail = fm
	e.c.cfg.DisplayName = "Example Public Pool"
	op := e.signIn("op-sub", "op@example.org", time.Minute)

	w := op.post("/invitations", url.Values{"site": {"uni-hpc1"}, "owner": {"jane@uni.example"}, "ttl": {"24h"}})
	loc := w.Header().Get("Location")
	if w.Code != http.StatusSeeOther || !strings.Contains(loc, "Emailed+to+jane%40uni.example") {
		t.Fatalf("invite: %d %s", w.Code, loc)
	}
	if len(fm.sent) != 1 {
		t.Fatalf("sent %d emails", len(fm.sent))
	}
	m := fm.sent[0]
	if m.To != "jane@uni.example" || m.Subject != `You're invited to join Example Public Pool as site "uni-hpc1"` {
		t.Fatalf("email: %+v", m)
	}
	for _, want := range []string{"https://pool.test/my", "https://pool.test/join", "with jane@uni.example", "grep code", "good until"} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("email body is missing %q", want)
		}
	}
	page := op.get(strings.SplitN(loc, "?", 2)[0]).Body.String()
	if !strings.Contains(page, "This hub emails invitations") || !strings.Contains(page, `class="brand" href="/">Example Public Pool<span>`) {
		t.Fatal("invitation page should offer to send again and show the pool's name")
	}
	id := strings.TrimPrefix(strings.SplitN(loc, "?", 2)[0], "/invitations/")

	// Send again.
	if w := op.post("/invitations/"+id+"/send", nil); w.Code != http.StatusSeeOther || len(fm.sent) != 2 {
		t.Fatalf("resend: %d, %d sent", w.Code, len(fm.sent))
	}
	// A failure is reported, audited, and the copyable message stays.
	fm.fail = errors.New("connection refused")
	w = op.post("/invitations/"+id+"/send", nil)
	if !strings.Contains(w.Header().Get("Location"), "error=") {
		t.Fatalf("failure not reported: %s", w.Header().Get("Location"))
	}
	var n int
	e.svc.Store.Pool.QueryRow(context.Background(), "SELECT count(*) FROM engine.audit WHERE action = 'invitation.email-failed'").Scan(&n)
	if n != 1 {
		t.Fatalf("email-failed audited %d times", n)
	}
	// Revoked: nothing to send.
	e.svc.RevokeInvitation(context.Background(), "op-sub", id)
	fm.fail = nil
	if w := op.post("/invitations/"+id+"/send", nil); !strings.Contains(w.Header().Get("Location"), "error=") || len(fm.sent) != 2 {
		t.Fatal("sent a revoked invitation")
	}
	// Email off: the page says so and nothing is sent.
	e.c.cfg.Mail = nil
	w = op.post("/invitations", url.Values{"site": {"uni-hpc2"}, "owner": {"jane@uni.example"}})
	if strings.Contains(w.Header().Get("Location"), "Emailed") {
		t.Fatal("claimed to email with email off")
	}
	if p := op.get(strings.SplitN(w.Header().Get("Location"), "?", 2)[0]).Body.String(); !strings.Contains(p, "doesn&#39;t send email") && !strings.Contains(p, "doesn't send email") {
		t.Fatal("page should say email is off")
	}
}

func TestSignInTime(t *testing.T) {
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	window := 15 * time.Minute
	recent := now.Add(-2 * time.Minute).Unix()
	old := now.Add(-3 * time.Hour).Unix()
	for _, c := range []struct {
		name      string
		fresh     string
		authTime  int64
		wantAt    time.Time
		wantForce bool
	}{
		{"plain, no auth_time", "", 0, now, false},
		{"plain, old IdP login counts as old", "", old, time.Unix(old, 0), false},
		{"fresh, IdP re-authenticated recently", "1", recent, time.Unix(recent, 0), false},
		{"fresh, IdP ignored max_age", "1", old, time.Unix(old, 0), true},
		{"fresh, no auth_time reported", "1", 0, now, true},
		{"forced, trusted", "force", 0, now, false},
		{"auth_time in the future is ignored", "", now.Add(time.Hour).Unix(), now, false},
	} {
		at, force := signInTime(c.fresh, c.authTime, now, window)
		if !at.Equal(c.wantAt) || force != c.wantForce {
			t.Errorf("%s: got %v %v, want %v %v", c.name, at, force, c.wantAt, c.wantForce)
		}
	}
	for d, want := range map[time.Duration]string{15 * time.Minute: "15 minutes", time.Hour: "1 hour", 4 * time.Hour: "4 hours", time.Minute: "1 minute", 90 * time.Minute: "90 minutes"} {
		if got := freshWindow(d); got != want {
			t.Errorf("freshWindow(%v) = %q, want %q", d, got, want)
		}
	}
}

// The stylesheet is linked by content hash, so caches in front of the hub
// can't serve an old one after an upgrade; versioned URLs are cacheable for good.
func TestStaticCaching(t *testing.T) {
	e := newEnv(t)
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	m := regexp.MustCompile(`href="(/static/style\.css\?v=[0-9a-f]{12})"`).FindStringSubmatch(op.get("/").Body.String())
	if m == nil {
		t.Fatal("layout should link the stylesheet with a content hash")
	}
	w := e.do(nil, "GET", m[1], nil, "")
	if w.Code != 200 || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") || !strings.Contains(w.Body.String(), "@font-face") {
		t.Fatalf("versioned stylesheet: %d %q", w.Code, w.Header().Get("Cache-Control"))
	}
	w = e.do(nil, "GET", "/static/fonts/poppins-400.woff2", nil, "")
	if w.Code != 200 || w.Header().Get("Cache-Control") != "public, max-age=86400, no-transform" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("font: %d %q", w.Code, w.Header().Get("Cache-Control"))
	}
}

// The audit log filters by site and by alerts, and pages to older records.
func TestAuditLog(t *testing.T) {
	e := newEnv(t)
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	ctx := context.Background()
	if _, err := e.svc.Store.Pool.Exec(ctx, `INSERT INTO engine.audit (actor, action, target, alert, detail)
		SELECT 'op-sub', 'test.event', CASE WHEN g % 2 = 0 THEN 'site-even' ELSE 'site-odd' END, g = 7, jsonb_build_object('n', g)
		FROM generate_series(1, 120) g`); err != nil {
		t.Fatal(err)
	}
	// Only the audit table: alerts (record 7, site-odd) also show above the tabs.
	table := func(page string) string {
		if i := strings.Index(page, `<table class="audit">`); i >= 0 {
			return page[i:]
		}
		return ""
	}
	b := op.get("/?tab=audit&site=site-even").Body.String()
	if strings.Contains(table(b), ">site-odd<") || strings.Count(table(b), "<code>test.event</code>") != auditPageLen {
		t.Fatal("site filter: a full page of site-even only")
	}
	next := regexp.MustCompile(`href="/\?tab=audit&amp;site=site-even&amp;before=(\d+)"`).FindStringSubmatch(b)
	if next == nil {
		t.Fatal("no Older link on a full page")
	}
	b = op.get("/?tab=audit&site=site-even&before=" + next[1]).Body.String()
	if n := strings.Count(table(b), "<code>test.event</code>"); n != 10 || strings.Contains(b, "before=") {
		t.Fatalf("second page: %d records (want the last 10, no Older link)", n)
	}
	b = op.get("/?tab=audit&alerts=1").Body.String()
	if strings.Count(table(b), `class="alert-row"`) != 1 || !strings.Contains(table(b), "<b>n</b> 7") {
		t.Fatal("alerts only: the one alert, with its detail")
	}
	// Details that are a person's subject show their email (the subject on hover); empty ones are left out.
	if _, err := e.svc.Store.Pool.Exec(ctx, `INSERT INTO engine.audit (actor, action, target, detail)
		VALUES ('op-sub', 'test.people', 'site-x', '{"requester": "op-sub", "ownerSub": null, "ownerEmail": ""}')`); err != nil {
		t.Fatal(err)
	}
	b = table(op.get("/?tab=audit&site=site-x").Body.String())
	if !strings.Contains(b, `<span title="op-sub"><b>requester</b> op@example.org</span>`) || strings.Contains(b, "ownerSub") || strings.Contains(b, "ownerEmail") {
		t.Fatal("audit details: subject shown as email, empty values dropped")
	}
}

// Sessions open only for the owner's console login (ADR-0023 §1): the console
// gives a code to the owner, bound to their login and the proxy's state, and
// refuses everyone else.
func TestAuthorizeSession(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	orders := &workorders.Service{Store: e.svc.Store, Signer: keys.NewMemory()}
	hosts, _ := tunnel.ParseHosts("pool-sessions.test")
	e.c.cfg.Orders, e.c.cfg.SessionHosts = orders, hosts
	jane := e.signIn("jane-sub", "jane@uni.example", time.Minute)
	mallory := e.signIn("mallory-sub", "mallory@else.example", time.Minute)

	// site-a, with jane as its admin (who may launch there).
	inv, err := e.svc.CreateInvitation(ctx, "op-sub", "site-a", "jane-sub", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	q, err := e.svc.ConfirmDevice(ctx, "jane-sub", e.device("site-a"), inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Approve(ctx, "op-sub", q.ID, ""); err != nil {
		t.Fatal(err)
	}
	storetest.ReadyOffer(t, e.svc.Store, "site-a")
	o, err := orders.Create(ctx, "site-a", workorders.TypeSession, "jane-sub", json.RawMessage(`{}`), "")
	if err != nil {
		t.Fatal(err)
	}
	state := strings.Repeat("A", 43)
	path := "/sessions/authorize?" + url.Values{"route": {o.RouteID}, "state": {state}}.Encode()

	// Not signed in: off to sign in, then back here.
	if w := e.do(nil, "GET", path, nil, ""); w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/auth/login?return=") {
		t.Fatalf("anonymous: %d %s", w.Code, w.Header().Get("Location"))
	}
	// Someone else: refused, and it's in the audit log as an alert.
	if w := mallory.get(path); w.Code != http.StatusNotFound {
		t.Fatalf("mallory: %d", w.Code)
	}
	var alerts int
	_ = e.svc.Store.Pool.QueryRow(ctx, "SELECT count(*) FROM engine.audit WHERE action = 'sessions.open-denied' AND alert").Scan(&alerts)
	if alerts != 1 {
		t.Fatalf("open-denied alerts: %d", alerts)
	}
	// A bad state or route: refused.
	for _, bad := range []string{"/sessions/authorize?route=" + o.RouteID + "&state=short", "/sessions/authorize?route=nope&state=" + state} {
		if w := jane.get(bad); w.Code != http.StatusNotFound {
			t.Fatalf("%s: %d", bad, w.Code)
		}
	}
	// The owner: back to the session with a code that works with this state only.
	w := jane.get(path)
	loc, _ := url.Parse(w.Header().Get("Location"))
	if w.Code != http.StatusSeeOther || loc.Host != "pool-sessions.test" || loc.Path != "/s/"+o.RouteID+"/_rp/auth" || loc.Query().Get("state") != state {
		t.Fatalf("owner: %d %s", w.Code, w.Header().Get("Location"))
	}
	code := loc.Query().Get("code")
	if _, err := orders.ExchangeCode(ctx, o.RouteID, code, strings.Repeat("B", 43)); err == nil {
		t.Fatal("code worked with another state")
	}
	code = jane.get(path).Header().Get("Location")
	loc, _ = url.Parse(code)
	cookie, err := orders.ExchangeCode(ctx, o.RouteID, loc.Query().Get("code"), state)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := orders.CheckRouteSession(ctx, o.RouteID, cookie); !ok {
		t.Fatal("route session should be live")
	}
	// Signing out of the console ends it.
	jane.post("/auth/logout", nil)
	if ok, _ := orders.CheckRouteSession(ctx, o.RouteID, cookie); ok {
		t.Fatal("route session outlived the console login")
	}
}
