// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Gin-G/public-pool/engine/api"
	"github.com/Gin-G/public-pool/engine/hub/workorders"
)

// PathPrefix is where sessions live on the sessions host: /s/<route>/ (ADR-0018).
const PathPrefix = "/s/"

// routeCookiePrefix names each session's browser cookie, scoped to its path
// (__Secure-, not __Host-: a __Host- cookie must have Path=/).
const routeCookiePrefix = "__Secure-pp_s_"

// stateCookiePrefix names the short-lived state cookie set while a browser
// goes to the console to prove it is the owner's login (ADR-0023 §1).
const stateCookiePrefix = "__Secure-pp_st_"

// AuthorizePath is the console page that checks the signed-in person owns a
// session and sends them back with a one-time code.
const AuthorizePath = "/sessions/authorize"

// Hosts says where sessions are served, each under /s/<route>/ (ADR-0018),
// never on the hub's own hosts, so code running in a session can't act on
// the console. Two forms:
//
//   - one host per site (ADR-0029): "pool-sessions-{site}.example.org", with
//     {site} in the first label. A browser keeps each site's sessions in their
//     own origin, so a session at one site (a hostile site, or image) can't
//     read or drive the same person's sessions at another. Each site needs a
//     DNS record; no wildcard DNS.
//   - one host for every session: "pool-sessions.example.org" (before
//     ADR-0029): sessions at different sites share an origin.
type Hosts struct {
	Host string // the one host (shared form)
	// The per-site form: <labelPrefix><site><labelSuffix>.<domain>.
	labelPrefix, labelSuffix, domain string
}

// SitePlaceholder marks where the site's name goes in a per-site host.
const SitePlaceholder = "{site}"

// ParseHosts checks a sessions host name, or a per-site template.
func ParseHosts(host string) (Hosts, error) {
	h := strings.ToLower(strings.TrimSpace(host))
	bad := func(why string) (Hosts, error) {
		return Hosts{}, fmt.Errorf("sessions host %q: %s; want pool-sessions-{site}.example.org (or one host, pool-sessions.example.org)", host, why)
	}
	if !strings.Contains(h, SitePlaceholder) {
		if !validHost(h) {
			return bad("not a host name")
		}
		return Hosts{Host: h}, nil
	}
	label, domain, _ := strings.Cut(h, ".")
	if strings.Count(h, SitePlaceholder) != 1 || !strings.Contains(label, SitePlaceholder) {
		return bad("{site} must appear once, in the first label")
	}
	pre, suf, _ := strings.Cut(label, SitePlaceholder)
	hs := Hosts{labelPrefix: pre, labelSuffix: suf, domain: domain}
	if hs.MaxSiteName() < 1 || !validHost(hs.HostFor("a")) {
		return bad("not a host name")
	}
	return hs, nil
}

// validHost: dot-separated DNS labels, at least two.
func validHost(h string) bool {
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if !api.ValidSiteName(l) { // an RFC 1123 label
			return false
		}
	}
	return true
}

// Enabled: a sessions host is configured.
func (h Hosts) Enabled() bool { return h.Host != "" || h.domain != "" }

// PerSite: each site has its own sessions host.
func (h Hosts) PerSite() bool { return h.domain != "" }

// MaxSiteName is the longest site name whose sessions host is a valid DNS
// label (63 characters); 0 when there's one host for every site.
func (h Hosts) MaxSiteName() int {
	if !h.PerSite() {
		return 0
	}
	return 63 - len(h.labelPrefix) - len(h.labelSuffix)
}

// HostFor is the sessions host of a site.
func (h Hosts) HostFor(site string) string {
	if !h.PerSite() {
		return h.Host
	}
	return h.labelPrefix + site + h.labelSuffix + "." + h.domain
}

// Pattern describes the sessions host(s), for logs.
func (h Hosts) Pattern() string { return h.HostFor(SitePlaceholder) }

// URL is a session's address (with a trailing slash): its route on its
// site's sessions host.
func (h Hosts) URL(site, route string) string {
	return "https://" + h.HostFor(site) + PathPrefix + route + "/"
}

// Site reports whether a Host header is a sessions host, and for the
// per-site form, whose ("" for the shared one).
func (h Hosts) Site(host string) (string, bool) {
	if i := strings.LastIndexByte(host, ':'); i >= 0 && !strings.Contains(host[i:], "]") {
		host = host[:i]
	}
	host = strings.ToLower(host)
	if !h.PerSite() {
		return "", h.Host != "" && host == h.Host
	}
	label, ok := strings.CutSuffix(host, "."+h.domain)
	if !ok || strings.Contains(label, ".") {
		return "", false
	}
	site, ok := strings.CutPrefix(label, h.labelPrefix)
	if !ok {
		return "", false
	}
	if site, ok = strings.CutSuffix(site, h.labelSuffix); !ok || !api.ValidSiteName(site) {
		return "", false
	}
	return site, true
}

// Matches reports whether a Host header is a sessions host.
func (h Hosts) Matches(host string) bool {
	_, ok := h.Site(host)
	return ok
}

// Route splits /s/<route>/rest into the route ID and the rest ("" if the
// path isn't a session's).
func Route(path string) (route, rest string) {
	p, ok := strings.CutPrefix(path, PathPrefix)
	if !ok {
		return "", ""
	}
	route, rest, _ = strings.Cut(p, "/")
	if !workorders.ValidRouteID(route) {
		return "", ""
	}
	return route, "/" + rest
}

// SessionHandler serves the sessions host on the public listener. A browser
// without a session cookie is sent to the console (HubURL), which checks that
// the signed-in person owns the session and sends back a one-time code bound
// to this browser's state cookie (ADR-0023 §1). Then it proxies everything,
// WebSockets included, through the site's tunnel.
type SessionHandler struct {
	Hosts Hosts
	// sites maps a route to its site (fixed for the route's life), for the
	// shared transport's dialer; transport is built once.
	sites     sync.Map
	transport *http.Transport
	once      sync.Once
	// HubURL is the console's public URL, e.g. https://pool.example.org.
	HubURL string
	Reg    *Registry
	Svc    *workorders.Service
	Log    *slog.Logger
}

// Wrap sends every request for the sessions host here (nothing else is
// served there: not the console, not the product) and the rest to next.
func (h *SessionHandler) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hostSite, ok := h.Hosts.Site(r.Host)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		if !canonicalPath(r.URL) {
			proxied.WithLabelValues("bad_path").Inc()
			h.page(w, http.StatusBadRequest, "Bad address", "This address isn't one a session serves.")
			return
		}
		route, rest := Route(r.URL.Path)
		if route == "" {
			proxied.WithLabelValues("not_found").Inc()
			h.page(w, http.StatusNotFound, "No such session", "Sessions are opened from the hub.")
			return
		}
		if rest == "/" && !strings.HasSuffix(r.URL.Path, "/") {
			// /s/<route> → /s/<route>/ so relative links resolve inside the session.
			http.Redirect(w, r, PathPrefix+route+"/", http.StatusMovedPermanently)
			return
		}
		h.serve(w, r, hostSite, route, rest)
	})
}

func (h *SessionHandler) serve(w http.ResponseWriter, r *http.Request, hostSite, route, rest string) {
	ctx := r.Context()
	rt, err := h.Svc.RouteByID(ctx, route)
	// A session is served only on its own site's host (ADR-0029): never
	// in another site's origin.
	if err == nil && h.Hosts.PerSite() && rt.Site != hostSite {
		err = workorders.ErrNotFound
	}
	if errors.Is(err, workorders.ErrNotFound) {
		proxied.WithLabelValues("not_found").Inc()
		h.page(w, http.StatusNotFound, "No such session", "This session doesn't exist.")
		return
	}
	if err != nil {
		h.Log.Error("route", "err", err)
		proxied.WithLabelValues("error").Inc()
		h.page(w, http.StatusInternalServerError, "Internal error", "")
		return
	}
	switch rt.State {
	case workorders.StateStopped, workorders.StateFailed:
		proxied.WithLabelValues("ended").Inc()
		h.page(w, http.StatusGone, "Session ended", "This session has stopped.")
		return
	}

	// A page on another origin (any other site, or a sibling subdomain that
	// shares this one's cookies as "same-site") may not open a session's
	// WebSocket or change anything in it (ADR-0026 §2).
	if !h.sameOrigin(r) && (isUpgrade(r) || !safeMethod(r.Method)) {
		proxied.WithLabelValues("cross_origin").Inc()
		h.page(w, http.StatusForbidden, "Not allowed", "Sessions only accept changes from their own pages.")
		return
	}

	base := PathPrefix + route + "/"
	cookie := routeCookiePrefix + route

	// A service worker's script must come from inside its own session's
	// path, so the browser caps its scope there (ADR-0028 §3).
	if r.Header.Get("Service-Worker") != "" && !strings.HasPrefix(r.URL.EscapedPath(), base) {
		proxied.WithLabelValues("bad_path").Inc()
		h.page(w, http.StatusForbidden, "Not allowed", "A session's service worker must live inside the session.")
		return
	}

	stateCookie := stateCookiePrefix + route

	// Back from the console: /s/<route>/_pp/auth?code=…&state=…. The state
	// must be the one this browser was given, so a link someone else forwards
	// (with their code) is useless here.
	if rest == "/_pp/auth" {
		q := r.URL.Query()
		st, err := r.Cookie(stateCookie)
		id := ""
		if err == nil && st.Value != "" && subtle.ConstantTimeCompare([]byte(st.Value), []byte(q.Get("state"))) == 1 {
			id, err = h.Svc.ExchangeCode(ctx, route, q.Get("code"), st.Value)
		} else {
			err = workorders.ErrNotFound
		}
		http.SetCookie(w, &http.Cookie{Name: stateCookie, Value: "", Path: base, MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
		if err != nil {
			proxied.WithLabelValues("link_expired").Inc()
			h.page(w, http.StatusForbidden, "Open this session from the hub",
				"This sign-in link only works once, for a minute, in the browser that asked for it. Open the session again from the hub.")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: cookie, Value: id, Path: base, HttpOnly: true, Secure: true,
			SameSite: http.SameSiteLaxMode, MaxAge: int(workorders.RouteSessionTTL.Seconds())})
		proxied.WithLabelValues("signed_in").Inc()
		http.Redirect(w, r, base, http.StatusSeeOther)
		return
	}
	ck, err := r.Cookie(cookie)
	ok := false
	if err == nil {
		ok, err = h.Svc.CheckRouteSession(ctx, route, ck.Value)
		if err != nil {
			h.Log.Error("route session", "err", err)
		}
	}
	if !ok {
		// A page load: go prove at the console that this is the owner's login.
		// Anything else (an API call, a WebSocket) is refused outright.
		if r.Method == http.MethodGet && r.Header.Get("Upgrade") == "" && h.HubURL != "" {
			state, err := randomState()
			if err != nil {
				h.Log.Error("state", "err", err)
				h.page(w, http.StatusInternalServerError, "Internal error", "")
				return
			}
			http.SetCookie(w, &http.Cookie{Name: stateCookie, Value: state, Path: base, HttpOnly: true, Secure: true,
				SameSite: http.SameSiteLaxMode, MaxAge: 600})
			proxied.WithLabelValues("authorize").Inc()
			http.Redirect(w, r, strings.TrimSuffix(h.HubURL, "/")+AuthorizePath+"?"+url.Values{"route": {route}, "state": {state}}.Encode(), http.StatusSeeOther)
			return
		}
		proxied.WithLabelValues("not_signed_in").Inc()
		h.page(w, http.StatusForbidden, "Open this session from the hub",
			"Only the person who launched this session can use it, while signed in to the hub. Open it from the hub's session list.")
		return
	}
	// An open connection (a WebSocket, a stream) stays authorized only while
	// its owner's console login does: checked again every RecheckEvery, and
	// closed once it isn't (Go's proxy closes an upgraded connection when
	// its request's context ends).
	var act activity
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r = r.WithContext(ctx)
	w = &activityWriter{ResponseWriter: w, act: &act}
	go h.recheck(ctx, cancel, route, ck.Value, &act)
	// Never pass the hub's session cookies on to the session.
	stripCookies(r, routeCookiePrefix)
	stripCookies(r, stateCookiePrefix)
	h.sites.Store(route, rt.Site)
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			// The transport pools connections per host: one "host" per route.
			pr.Out.URL.Host = route + sessionHostSuffix
			if rt.StripPrefix {
				pr.Out.URL.Path = rest
				pr.Out.URL.RawPath = ""
				pr.Out.Header.Set("X-Forwarded-Prefix", strings.TrimSuffix(base, "/"))
			}
			pr.Out.Host = pr.In.Host // the session sees the public host
			pr.SetXForwarded()
		},
		ModifyResponse: func(resp *http.Response) error {
			proxied.WithLabelValues("proxied").Inc()
			// A session that has its prefix stripped serves at its own root:
			// put the prefix back on its redirects (relative to the root, or
			// absolute on this host, as RStudio sends), as Open OnDemand's
			// /rnode/ proxy does.
			if rt.StripPrefix {
				if loc := prefixLocation(resp.Header.Get("Location"), base, resp.Request.Host); loc != "" {
					resp.Header.Set("Location", loc)
				}
			}
			confineResponse(resp.Header, base, rt.StripPrefix)
			return nil
		},
		Transport:     h.transportFor(),
		FlushInterval: -1, // stream (terminals, notebooks)
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, ErrNoTunnel) {
				proxied.WithLabelValues("no_tunnel").Inc()
				h.page(w, http.StatusBadGateway, "Site not connected",
					"The site running this session isn't connected to the hub right now. Try again in a minute.")
				return
			}
			h.Log.Info("session proxy", "route", route, "err", err)
			proxied.WithLabelValues("unreachable").Inc()
			h.page(w, http.StatusBadGateway, "Session not reachable",
				"The session isn't answering yet. If it just started, give it a few seconds and reload.")
		},
	}
	proxy.ServeHTTP(w, r)
}

// RecheckEvery is how often an open session connection is authorized again.
var RecheckEvery = 10 * time.Second

// recheck closes the connection (cancel) once its owner's console login no
// longer opens the route. A database error leaves it open until the next
// check.
func (h *SessionHandler) recheck(ctx context.Context, cancel context.CancelFunc, route, cookie string, act *activity) {
	t := time.NewTicker(RecheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		ok, err := h.Svc.RecheckRouteSession(ctx, route, cookie, act.since())
		if err != nil {
			if ctx.Err() == nil {
				h.Log.Warn("rechecking a session connection", "route", route, "err", err)
			}
			continue
		}
		if !ok {
			proxied.WithLabelValues("closed").Inc()
			cancel()
			return
		}
	}
}

// activity records whether the browser sent anything over a connection
// since it was last asked.
type activity struct{ n atomic.Int64 }

func (a *activity) mark() { a.n.Add(1) }

// since reports activity since the last call.
func (a *activity) since() bool { return a.n.Swap(0) > 0 }

// activityWriter marks activity on what the browser sends over an
// upgraded connection (a WebSocket): typing in a terminal, running a cell.
// What the session sends back doesn't count (a computation printing output
// in a tab nobody looks at isn't someone using their login), nor does the
// handshake; ordinary requests are checked, and count, on their own.
type activityWriter struct {
	http.ResponseWriter
	act *activity
}

func (w *activityWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *activityWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *activityWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	ac := &activityConn{Conn: c, act: w.act}
	// The proxy reads the browser's side from the connection itself; what
	// the server already buffered stays in rw.Reader, as it was.
	return ac, bufio.NewReadWriter(rw.Reader, bufio.NewWriter(ac)), nil
}

type activityConn struct {
	net.Conn
	act *activity
}

func (c *activityConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.act.mark()
	}
	return n, err
}

// stripCookies drops every cookie whose name starts with prefix.
func stripCookies(r *http.Request, prefix string) {
	cs := r.Cookies()
	r.Header.Del("Cookie")
	for _, c := range cs {
		if !strings.HasPrefix(c.Name, prefix) {
			r.AddCookie(c)
		}
	}
}

func randomState() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (h *SessionHandler) page(w http.ResponseWriter, status int, title, text string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>%s</title>
<body style="font:16px/1.6 'Trebuchet MS',sans-serif;margin:0;background:#eefbff;color:#17404f">
<div style="height:72px;background:#22b8dc;border-bottom:8px solid #ffd12e"></div>
<div style="max-width:40em;margin:3em auto;padding:0 1em"><h1 style="font-size:1.6rem;line-height:1.2;color:#0b3b4e">%s</h1><p>%s</p></div></body></html>`, html.EscapeString(title), html.EscapeString(title), html.EscapeString(text))
}

// prefixLocation puts a stripped session's prefix (base, "/s/<route>/") on a
// redirect to its own root: a path ("/x") or an absolute URL on the public
// host ("https://host/x"). It returns "" to leave loc as it is.
func prefixLocation(loc, base, host string) string {
	prefix := strings.TrimSuffix(base, "/")
	if strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//") {
		if strings.HasPrefix(loc, base) || loc == prefix {
			return ""
		}
		return prefix + loc
	}
	u, err := url.Parse(loc)
	if err != nil || !u.IsAbs() || !strings.EqualFold(u.Host, host) {
		return ""
	}
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	if strings.HasPrefix(p, base) || p == prefix {
		return ""
	}
	u.Path, u.RawPath = "", ""
	out := prefix + p
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		out += "#" + u.EscapedFragment()
	}
	return out
}

// confineResponse keeps what a session sends inside its own path on the
// shared sessions host (ADR-0026 §2):
//
//   - no Service-Worker-Allowed: without it a browser caps a service
//     worker's scope at its script's directory, always inside /s/<route>/,
//     so a session's worker (code-server's webviews use one) only ever sees
//     that session; with it, a worker scoped to / would see every session
//     the person opens later, at any site, and outlive this one;
//   - no Clear-Site-Data (it would wipe the person's other sessions' cookies);
//   - every cookie scoped to /s/<route>/ (see scopeCookie), with none named
//     like the hub's own.
func confineResponse(hdr http.Header, base string, strip bool) {
	hdr.Del("Service-Worker-Allowed")
	hdr.Del("Clear-Site-Data")
	cs := hdr.Values("Set-Cookie")
	if len(cs) == 0 {
		return
	}
	hdr.Del("Set-Cookie")
	for _, c := range cs {
		if v, ok := scopeCookie(c, base, strip); ok {
			hdr.Add("Set-Cookie", v)
		}
	}
}

// scopeCookie confines one Set-Cookie value to the session's path (base,
// "/s/<route>/"). It drops any Domain attribute, so the cookie stays on the
// sessions host and never reaches sibling hosts. A Path outside base becomes
// base plus that path for a session whose prefix is stripped (it serves at
// its own root), else base itself. Cookies named like the hub's (__Secure-pp_,
// which would shadow the route and state cookies) or __Host- (which must have
// Path=/) are dropped: ok is false.
func scopeCookie(setCookie, base string, strip bool) (string, bool) {
	prefix := strings.TrimSuffix(base, "/")
	parts := strings.Split(setCookie, ";")
	name, _, _ := strings.Cut(strings.TrimSpace(parts[0]), "=")
	name = strings.TrimSpace(name)
	if hasPrefixFold(name, "__Secure-pp_") || hasPrefixFold(name, "__Host-") {
		return "", false
	}
	out := []string{parts[0]}
	found := false
	for _, p := range parts[1:] {
		k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
		k = strings.TrimSpace(k) // "Domain =x" is still a Domain to a browser
		switch {
		case strings.EqualFold(k, "domain"):
			continue
		case strings.EqualFold(k, "path"):
			if found {
				continue
			}
			found = true
			v = strings.TrimSpace(v)
			if !strings.HasPrefix(v, "/") {
				v = "/"
			}
			if !strings.HasPrefix(v, base) && v != prefix {
				if strip {
					v = prefix + v
				} else {
					v = base
				}
			}
			out = append(out, " Path="+v)
		default:
			out = append(out, p)
		}
	}
	if !found {
		out = append(out, " Path="+base)
	}
	return strings.Join(out, ";"), true
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// sameOrigin: the request has no Origin (not a browser's cross-origin
// request), or it comes from a page on this very sessions host over https
// (with one host per site, not another site's).
func (h *SessionHandler) sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && u.Scheme == "https" && u.Path == "" && strings.EqualFold(stripPort(u.Host), stripPort(r.Host)) && h.Hosts.Matches(u.Host)
}

func stripPort(host string) string {
	if i := strings.LastIndexByte(host, ':'); i >= 0 && !strings.Contains(host[i:], "]") {
		return host[:i]
	}
	return host
}

func isUpgrade(r *http.Request) bool { return r.Header.Get("Upgrade") != "" }

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// HTTPSOnly keeps browsers on HTTPS (ADR-0027 §3). TLS ends at the ingress,
// which says how the browser connected in X-Forwarded-Proto: a page load to
// a known host that came over plain HTTP is redirected to https (308);
// anything else over plain HTTP is refused. Every response carries
// Strict-Transport-Security so the browser doesn't try plain HTTP again. A
// request without the header (from inside the cluster, e.g. a probe) passes.
func HTTPSOnly(next http.Handler, known func(host string) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]))
		if proto == "http" {
			if h := strings.ToLower(stripPort(r.Host)); known(h) && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
				http.Redirect(w, r, "https://"+h+r.URL.RequestURI(), http.StatusPermanentRedirect)
				return
			}
			http.Error(w, "HTTPS only", http.StatusForbidden)
			return
		}
		w.Header().Set("Strict-Transport-Security", "max-age=63072000")
		next.ServeHTTP(w, r)
	})
}

// sessionHostSuffix makes the upstream "host" of a route's requests
// <route>.session, so the shared transport keeps each route's connections
// in their own pool.
const sessionHostSuffix = ".session"

// transportFor returns the one transport every proxied request shares: a
// transport per request leaked its idle connections (and their tunnel
// streams) until the session closed them (ADR-0028 §6). Idle connections
// close after a minute, and one route may hold at most 64 at once.
func (h *SessionHandler) transportFor() *http.Transport {
	h.once.Do(func() {
		h.transport = &http.Transport{
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				host, _, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				route, ok := strings.CutSuffix(host, sessionHostSuffix)
				site, known := h.sites.Load(route)
				if !ok || !known {
					return nil, fmt.Errorf("unknown session route %q", host)
				}
				return h.Reg.Dial(ctx, site.(string), route)
			},
			ForceAttemptHTTP2:   false,
			MaxIdleConns:        256,
			MaxIdleConnsPerHost: 8,
			MaxConnsPerHost:     64,
			IdleConnTimeout:     time.Minute,
		}
	})
	return h.transport
}

// canonicalPath: the path means the same to the browser as to the proxy.
// Go decodes %2F to "/" before routing, but a browser treats "%2F" as part of
// a name: /s/<route>%2Fsw.js would reach a session while the browser saw a
// script in /s/, whose service worker could then cover every session on the
// host (ADR-0028 §3). So the sessions host refuses escaped slashes,
// backslashes and dots, and any path with "." or ".." segments, "//" or a
// backslash.
func canonicalPath(u *url.URL) bool {
	raw := strings.ToLower(u.EscapedPath())
	for _, bad := range []string{"%2f", "%5c", "%2e", "\\", "//"} {
		if strings.Contains(raw, bad) {
			return false
		}
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." || strings.ContainsRune(seg, '\\') {
			return false
		}
	}
	return true
}
