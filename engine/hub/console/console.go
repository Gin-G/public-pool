// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package console is the hub's web console, served on the public listener.
// Server-rendered HTML, no JavaScript.
//
//   - Anyone who signs in gets "My sites": ask to host a site, see the
//     invitations addressed to them (with the values to install), confirm their
//     cluster's device code at /join, and see the sites they are a contact for.
//   - Pool operators (engine.operators) also get the operator console:
//     hosting requests, invitations, join requests, sites, and alerts.
//
// Sign-in is OIDC only (authorization code + PKCE) against the pool's identity
// provider (CILogon in production, Dex locally), ADR-0014. Operator actions and
// confirming a cluster need a sign-in from the last 15 minutes (ADR-0012
// "fresh login").
//
// Boundary: engine package; must never import product/... (ADR-0001).
package console

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"
	"golang.org/x/time/rate"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/hub/access"
	"github.com/Gin-G/public-pool-src/engine/hub/enrollment"
	"github.com/Gin-G/public-pool-src/engine/hub/limits"
	"github.com/Gin-G/public-pool-src/engine/hub/mail"
	"github.com/Gin-G/public-pool-src/engine/hub/maintenance"
	"github.com/Gin-G/public-pool-src/engine/hub/store"
	"github.com/Gin-G/public-pool-src/engine/hub/templates"
	"github.com/Gin-G/public-pool-src/engine/hub/tunnel"
	"github.com/Gin-G/public-pool-src/engine/hub/workorders"
)

//go:embed templates/*.html static/*
var assets embed.FS

const (
	sessionCookie = "__Host-rp_session"
	loginCookie   = "__Host-rp_login"
)

type Config struct {
	// PublicURL is engine.hub.publicURL, e.g. https://pool.example.org.
	PublicURL string
	// AgentURL is the agent listener URL, shown in the values a site admin installs with.
	AgentURL string
	// RecoveryKeyFingerprint is shown in those values so sites pin it (ADR-0012).
	RecoveryKeyFingerprint string

	// SignIn is engine.hub.signIn: "invited" (default) or "open".
	SignIn string
	// DisplayName is the pool's name in the console and in emails.
	DisplayName string
	// Mail sends invitation emails; nil means email is off.
	Mail mail.Sender
	// Access is people, roles and site access (ADR-0017); default: a Service on the console's store.
	Access *access.Service
	// Templates: what sites host, and bans (ADR-0034); default: a Service on the console's store.
	Templates *templates.Service
	// Limits caps what people may use (ADR-0022); default: a Service on the console's store.
	Limits *limits.Service
	// Maintenance is maintenance windows and a site's lifecycle (ADR-0024);
	// default: a Service on the console's store and Orders.
	Maintenance *maintenance.Service
	// Orders and SessionHosts let the console open sessions for their owners
	// (ADR-0023 §1); without them, sessions can't be opened.
	Orders       *workorders.Service
	SessionHosts tunnel.Hosts

	Issuer       string
	ClientID     string
	ClientSecret string
	// HTTPClient is used to reach the identity provider (custom CA bundles).
	HTTPClient *http.Client

	SessionLifetime time.Duration // absolute; default 8h
	IdleTimeout     time.Duration // default 1h
	FreshLogin      time.Duration // default 15m
}

// DefaultIdleTimeout ends a console login nobody has used for this long, and
// with it browser access to the sessions it opened (ADR-0023 §1).
const DefaultIdleTimeout = time.Hour

type Console struct {
	cfg    Config
	svc    *enrollment.Service
	access *access.Service
	store  *store.Store
	log    *slog.Logger
	tmpl   map[string]*template.Template

	mu       sync.Mutex
	provider *oidc.Provider
	// codeTries limits device-code lookups per person.
	codeTries map[string]*rate.Limiter
	styleURL  string
}

func New(cfg Config, svc *enrollment.Service, st *store.Store, log *slog.Logger) (*Console, error) {
	if cfg.SessionLifetime == 0 {
		cfg.SessionLifetime = 8 * time.Hour
	}
	if cfg.IdleTimeout == 0 {
		cfg.IdleTimeout = DefaultIdleTimeout
	}
	if cfg.FreshLogin == 0 {
		cfg.FreshLogin = 15 * time.Minute
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = http.DefaultClient
	}
	if cfg.SignIn == "" {
		cfg.SignIn = "invited"
	}
	if cfg.DisplayName == "" {
		cfg.DisplayName = "Public Pool"
	}
	cfg.PublicURL = strings.TrimSuffix(cfg.PublicURL, "/")
	if cfg.Access == nil {
		cfg.Access = &access.Service{Store: st}
	}
	if cfg.Templates == nil {
		cfg.Templates = &templates.Service{Store: st}
	}
	if cfg.Limits == nil {
		cfg.Limits = &limits.Service{Store: st}
	}
	if cfg.Maintenance == nil {
		cfg.Maintenance = &maintenance.Service{Store: st, Orders: cfg.Orders}
	}
	c := &Console{cfg: cfg, svc: svc, access: cfg.Access, store: st, log: log, tmpl: map[string]*template.Template{}}
	css, err := fs.ReadFile(assets, "static/style.css")
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(css)
	styleURL := "/static/style.css?v=" + hex.EncodeToString(sum[:])[:12]
	c.styleURL = styleURL
	funcs := template.FuncMap{"ago": ago, "until": until, "ts": ts, "join": strings.Join,
		"styleURL":  func() string { return styleURL },
		"hubName":   func() string { return c.cfg.DisplayName },
		"has":       func(list []string, s string) bool { return slices.Contains(list, s) },
		"hasPrefix": strings.HasPrefix,
		// Session timeouts (ADR-0033): a duration; one that may be unset.
		"timeout":    limits.Format,
		"timeoutPtr": limits.FormatPtr,
		"from":       from,
		// dict builds a map for a sub-template: dict "Key" value "Key2" value2.
		"dict": func(kv ...any) (map[string]any, error) {
			if len(kv)%2 != 0 {
				return nil, errors.New("dict: odd number of arguments")
			}
			m := make(map[string]any, len(kv)/2)
			for i := 0; i < len(kv); i += 2 {
				k, ok := kv[i].(string)
				if !ok {
					return nil, errors.New("dict: keys must be strings")
				}
				m[k] = kv[i+1]
			}
			return m, nil
		},
		// count shows an optional limit: "—" when there is none.
		"count": func(p *int) string {
			if p == nil {
				return "—"
			}
			return strconv.Itoa(*p)
		},
		"countval": func(p *int) string {
			if p == nil {
				return ""
			}
			return strconv.Itoa(*p)
		},
		// memory and cpu show a Kubernetes quantity for people ("251.5 GiB", "64").
		"memory": func(s string) string {
			if q, err := resource.ParseQuantity(s); err == nil {
				return memSize(q)
			}
			return s
		},
		"cpu": func(s string) string {
			if q, err := resource.ParseQuantity(s); err == nil {
				return cores(q)
			}
			return s
		},
		"freshWindow": func() string { return freshWindow(c.cfg.FreshLogin) }}
	for _, page := range []string{"dashboard", "request", "invitation", "my", "join", "confirm", "message", "site", "person"} {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(assets, "templates/layout.html", "templates/"+page+".html")
		if err != nil {
			return nil, err
		}
		c.tmpl[page] = t
	}
	return c, nil
}

// StyleURL is the console stylesheet's versioned URL, for other pages on the
// hub host (the product services' launch page) to link the same file.
func (c *Console) StyleURL() string { return c.styleURL }

// Register adds the console routes to mux (public listener).
func (c *Console) Register(mux *http.ServeMux) {
	mux.Handle("GET /static/", staticFiles(http.FileServerFS(assets)))
	mux.HandleFunc("GET /auth/login", c.login)
	mux.HandleFunc("GET /auth/callback", c.callback)
	mux.HandleFunc("POST /auth/logout", c.logout)
	mux.HandleFunc("GET /{$}", c.signedIn(c.home))
	mux.HandleFunc("GET "+sessionAuthorizePath, c.signedIn(c.authorizeSession))

	// Everyone who signs in.
	mux.HandleFunc("GET /my", c.signedIn(c.my))
	mux.HandleFunc("POST /my/hosting-requests", c.form(c.createHostingRequest))
	mux.HandleFunc("GET /join", c.signedIn(c.joinPage))
	mux.HandleFunc("POST /join", c.form(c.joinLookup))
	mux.HandleFunc("POST /join/confirm", c.fresh(c.form, c.joinConfirm))

	// Pool operators.
	mux.HandleFunc("POST /invitations", c.fresh(c.operatorForm, c.createInvitation))
	mux.HandleFunc("GET /invitations/{id}", c.operator(c.invitation))
	mux.HandleFunc("POST /invitations/{id}/revoke", c.fresh(c.operatorForm, c.revokeInvitation))
	mux.HandleFunc("POST /invitations/{id}/send", c.fresh(c.operatorForm, c.sendInvitation))
	mux.HandleFunc("POST /hosting-requests/{id}/approve", c.fresh(c.operatorForm, c.approveHosting))
	mux.HandleFunc("POST /hosting-requests/{id}/decline", c.fresh(c.operatorForm, c.declineHosting))
	mux.HandleFunc("GET /requests/{id}", c.operator(c.request))
	mux.HandleFunc("POST /requests/{id}/approve", c.fresh(c.operatorForm, c.approve))
	mux.HandleFunc("POST /requests/{id}/reject", c.fresh(c.operatorForm, c.reject))

	// People and site access (ADR-0017).
	c.registerPeople(mux)
	// What sites host, and the pool's bans (ADR-0034).
	c.registerTemplates(mux)
	// Limits on what people may use (ADR-0022).
	mux.HandleFunc("POST /limits", c.fresh(c.operatorForm, c.setLimits(limits.ScopePool)))
	mux.HandleFunc("POST /sites/{name}/limits", c.fresh(c.form, c.setLimits("")))
	mux.HandleFunc("POST /timeouts", c.fresh(c.operatorForm, c.setTimeouts(true)))
	mux.HandleFunc("POST /sites/{name}/timeouts", c.fresh(c.form, c.setTimeouts(false)))
	// Maintenance windows and leaving the pool (ADR-0024).
	c.registerMaintenance(mux)
}

// Session is a signed-in person. Roles (and Operator) are read on every request.
type Session struct {
	Sub, Email, Name, CSRF string
	// idHash identifies this console login (the stored hash of its cookie).
	idHash   []byte
	LoginAt  time.Time
	Operator bool
	Roles    access.Roles
}

// Hosts: an operator or a site admin, who get My sites and Enter a code in
// the nav. Members only launch.
func (s *Session) Hosts() bool { return s.Operator || len(s.Roles.AdminSites) > 0 }

func (s *Session) Display() string {
	if s.Email != "" {
		return s.Email
	}
	if s.Name != "" {
		return s.Name
	}
	return s.Sub
}

// --- OIDC login -------------------------------------------------------------

func (c *Console) oauth(ctx context.Context) (*oidc.Provider, *oauth2.Config, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.provider == nil {
		p, err := oidc.NewProvider(oidc.ClientContext(ctx, c.cfg.HTTPClient), c.cfg.Issuer)
		if err != nil {
			return nil, nil, fmt.Errorf("identity provider %s: %w", c.cfg.Issuer, err)
		}
		c.provider = p
	}
	return c.provider, &oauth2.Config{
		ClientID:     c.cfg.ClientID,
		ClientSecret: c.cfg.ClientSecret,
		Endpoint:     c.provider.Endpoint(),
		RedirectURL:  c.cfg.PublicURL + "/auth/callback",
		Scopes:       []string{oidc.ScopeOpenID, "email", "profile"},
	}, nil
}

type pendingLogin struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Return   string `json:"r"`
	// Fresh is "" (plain sign-in), "1" (an action needs a recent sign-in: ask
	// the identity provider to re-authenticate only if its own login is older
	// than FreshLogin), or "force" (re-authenticate now).
	Fresh string `json:"f,omitempty"`
}

// signInTime decides when a sign-in counts as having happened, from the ID
// token's auth_time (0 if absent). For a fresh sign-in ("1") whose auth_time
// is missing or too old (the identity provider ignored max_age), it returns
// force=true: retry with an explicit re-authentication.
func signInTime(fresh string, authTime int64, now time.Time, window time.Duration) (at time.Time, force bool) {
	at = now
	if authTime > 0 {
		t := time.Unix(authTime, 0)
		if t.Before(now.Add(time.Minute)) { // allow a little clock skew
			at = t
		}
	}
	if fresh == "1" && (authTime == 0 || now.Sub(at) > window) {
		return at, true
	}
	return at, false
}

func (c *Console) login(w http.ResponseWriter, r *http.Request) {
	_, oc, err := c.oauth(r.Context())
	if err != nil {
		c.log.Error("login", "err", err)
		c.message(w, http.StatusServiceUnavailable, "Sign-in is unavailable", "The hub can't reach its identity provider right now. Try again in a minute.", nil)
		return
	}
	pl := pendingLogin{State: randomString(), Nonce: randomString(), Verifier: oauth2.GenerateVerifier(), Return: safeReturn(r.URL.Query().Get("return"))}
	switch f := r.URL.Query().Get("fresh"); f {
	case "1", "force":
		pl.Fresh = f
	}
	b, _ := json.Marshal(pl)
	http.SetCookie(w, &http.Cookie{Name: loginCookie, Value: base64.RawURLEncoding.EncodeToString(b), Path: "/",
		MaxAge: 600, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	opts := []oauth2.AuthCodeOption{oidc.Nonce(pl.Nonce), oauth2.S256ChallengeOption(pl.Verifier)}
	switch pl.Fresh {
	case "1":
		// Re-authenticate only if the identity provider's own login is older
		// than the window; usually an invisible redirect.
		opts = append(opts, oauth2.SetAuthURLParam("max_age", strconv.Itoa(int(c.cfg.FreshLogin.Seconds()))))
	case "force":
		opts = append(opts, oauth2.SetAuthURLParam("prompt", "login"), oauth2.SetAuthURLParam("max_age", "0"))
	}
	http.Redirect(w, r, oc.AuthCodeURL(pl.State, opts...), http.StatusFound)
}

func (c *Console) callback(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, msg string, err error) {
		if err != nil {
			c.log.Warn("login callback", "err", err)
		}
		c.message(w, status, "Sign-in failed", msg, nil)
	}
	ck, err := r.Cookie(loginCookie)
	if err != nil {
		fail(http.StatusBadRequest, "The sign-in took too long or cookies are blocked. Start again from the hub's home page.", nil)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: loginCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: true})
	var pl pendingLogin
	raw, err := base64.RawURLEncoding.DecodeString(ck.Value)
	if err != nil || json.Unmarshal(raw, &pl) != nil || pl.State == "" {
		fail(http.StatusBadRequest, "The sign-in state was damaged. Start again.", nil)
		return
	}
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		fail(http.StatusUnauthorized, "The identity provider refused the sign-in ("+e+").", nil)
		return
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(pl.State)) != 1 {
		fail(http.StatusBadRequest, "The sign-in state did not match. Start again.", nil)
		return
	}
	provider, oc, err := c.oauth(r.Context())
	if err != nil {
		fail(http.StatusServiceUnavailable, "The identity provider is unreachable.", err)
		return
	}
	ctx := oidc.ClientContext(r.Context(), c.cfg.HTTPClient)
	tok, err := oc.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(pl.Verifier))
	if err != nil {
		fail(http.StatusUnauthorized, "The sign-in code could not be redeemed. Start again.", err)
		return
	}
	rawID, _ := tok.Extra("id_token").(string)
	idt, err := provider.Verifier(&oidc.Config{ClientID: c.cfg.ClientID}).Verify(ctx, rawID)
	if err != nil {
		fail(http.StatusUnauthorized, "The identity token was not valid.", err)
		return
	}
	if subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(pl.Nonce)) != 1 {
		fail(http.StatusUnauthorized, "The identity token was not issued for this sign-in.", nil)
		return
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Name          string `json:"name"`
		AuthTime      int64  `json:"auth_time"`
	}
	_ = idt.Claims(&claims)
	loginAt, force := signInTime(pl.Fresh, claims.AuthTime, time.Now().UTC(), c.cfg.FreshLogin)
	if force {
		// The identity provider didn't re-authenticate (or doesn't say when it
		// did): ask it to, explicitly.
		http.Redirect(w, r, "/auth/login?fresh=force&return="+url.QueryEscape(pl.Return), http.StatusFound)
		return
	}
	if suspended, err := c.svc.Suspended(r.Context(), idt.Subject); err != nil {
		fail(http.StatusInternalServerError, "Internal error.", err)
		return
	} else if suspended {
		_ = store.Audit(r.Context(), c.store.Pool, idt.Subject, "console.login-denied", "", true, map[string]any{"reason": "suspended"})
		c.message(w, http.StatusForbidden, "Account suspended", "A pool operator suspended your access to this hub. Ask them if you think this is a mistake.", nil)
		return
	}
	if c.cfg.SignIn != "open" {
		ok, err := c.svc.MaySignIn(r.Context(), idt.Subject, claims.Email, claims.EmailVerified)
		if err != nil {
			fail(http.StatusInternalServerError, "Internal error.", err)
			return
		}
		if !ok {
			_ = store.Audit(r.Context(), c.store.Pool, idt.Subject, "console.login-denied", "", false,
				map[string]any{"email": claims.Email, "emailVerified": claims.EmailVerified})
			fields := map[string]string{"Subject": idt.Subject}
			if claims.Email != "" {
				fields["Email"] = claims.Email
			}
			c.message(w, http.StatusForbidden, "Not invited to this hub",
				"You signed in, but this hub only lets in people it has given access. Ask a pool operator (or the admin of the site you want to use) to add you; give them the email below (or the subject, if your identity provider shares no email), then sign in again.",
				fields)
			return
		}
	}
	if err := c.svc.SignedIn(r.Context(), enrollment.Person{Sub: idt.Subject, Email: claims.Email, EmailVerified: claims.EmailVerified, Name: claims.Name}); err != nil {
		fail(http.StatusInternalServerError, "Internal error.", err)
		return
	}
	if err := c.access.Claim(r.Context(), idt.Subject, claims.Email, claims.EmailVerified); err != nil {
		fail(http.StatusInternalServerError, "Internal error.", err)
		return
	}
	id := randomString()
	now := time.Now().UTC()
	sess := Session{Sub: idt.Subject, Email: claims.Email, Name: claims.Name, CSRF: randomString(), LoginAt: loginAt}
	// The raw ID token stays with this login: launch orders carry it so each
	// site can check with the identity provider that this person signed in
	// (ADR-0023 §3). It goes when the login does.
	if _, err := c.store.Pool.Exec(r.Context(), `INSERT INTO engine.web_sessions (id_hash, sub, email, name, csrf, login_at, last_seen, expires_at, id_token, id_token_expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`, hash(id), sess.Sub, sess.Email, sess.Name, sess.CSRF, sess.LoginAt, now, now.Add(c.cfg.SessionLifetime),
		rawID, idt.Expiry.UTC()); err != nil {
		fail(http.StatusInternalServerError, "Internal error.", err)
		return
	}
	_ = store.Audit(r.Context(), c.store.Pool, sess.Sub, "console.login", "", false, map[string]any{"email": sess.Email})
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: id, Path: "/", HttpOnly: true, Secure: true,
		SameSite: http.SameSiteLaxMode, MaxAge: int(c.cfg.SessionLifetime.Seconds())})
	http.Redirect(w, r, pl.Return, http.StatusSeeOther)
}

func (c *Console) logout(w http.ResponseWriter, r *http.Request) {
	if s, err := c.session(r); err == nil && s != nil && c.csrfOK(r, s) {
		ck, _ := r.Cookie(sessionCookie)
		_, _ = c.store.Pool.Exec(r.Context(), "DELETE FROM engine.web_sessions WHERE id_hash = $1", hash(ck.Value))
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: true})
	c.message(w, http.StatusOK, "Signed out", "You are signed out of the hub console.", nil)
}

// --- sessions and guards ----------------------------------------------------

// session returns the current session, or nil if there is none.
func (c *Console) session(r *http.Request) (*Session, error) {
	ck, err := r.Cookie(sessionCookie)
	if err != nil || ck.Value == "" {
		return nil, nil
	}
	now := time.Now().UTC()
	s := Session{idHash: hash(ck.Value)}
	err = c.store.Pool.QueryRow(r.Context(), `UPDATE engine.web_sessions SET last_seen = $2
		WHERE id_hash = $1 AND expires_at > $2 AND last_seen > $3
		RETURNING sub, email, name, csrf, login_at`, hash(ck.Value), now, now.Add(-c.cfg.IdleTimeout)).
		Scan(&s.Sub, &s.Email, &s.Name, &s.CSRF, &s.LoginAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Roles are read on every request: removing someone's operator role or
	// site access, or suspending them, takes effect at once.
	if s.Roles, err = c.access.Roles(r.Context(), s.Sub); err != nil {
		return nil, err
	}
	if s.Roles.Suspended {
		_, _ = c.store.Pool.Exec(r.Context(), "DELETE FROM engine.web_sessions WHERE sub = $1", s.Sub)
		return nil, nil
	}
	s.Operator = s.Roles.Operator
	// Likewise, under "invited", losing every reason to be here (invitation
	// revoked or expired, no site, not an operator) ends the session.
	if !s.Operator && c.cfg.SignIn != "open" {
		ok, err := c.svc.MaySignIn(r.Context(), s.Sub, "", false)
		if err != nil || !ok {
			return nil, err
		}
	}
	return &s, nil
}

type handler func(w http.ResponseWriter, r *http.Request, s *Session)

// signedIn requires a session; otherwise it sends the browser to sign in.
func (c *Console) signedIn(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c.headers(w)
		s, err := c.session(r)
		if err != nil {
			c.log.Error("session", "err", err)
			c.message(w, http.StatusInternalServerError, "Internal error", "", nil)
			return
		}
		if s == nil {
			if r.Method != http.MethodGet {
				c.messageLink(w, http.StatusUnauthorized, "Signed out", "Your session ended. Nothing was changed.", "/auth/login", "Sign in")
				return
			}
			http.Redirect(w, r, "/auth/login?return="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
			return
		}
		h(w, r, s)
	}
}

// operator requires a pool operator's session.
func (c *Console) operator(h handler) http.HandlerFunc {
	return c.signedIn(func(w http.ResponseWriter, r *http.Request, s *Session) {
		if !s.Operator {
			c.messageLink(w, http.StatusForbidden, "Pool operators only",
				"This page is for the pool's operators. Your own sites and invitations are under My sites.", "/my", "My sites")
			return
		}
		h(w, r, s)
	})
}

// form is signedIn plus CSRF and same-origin checks, for POSTs that change state.
func (c *Console) form(h handler) http.HandlerFunc {
	return c.signedIn(func(w http.ResponseWriter, r *http.Request, s *Session) {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if !c.csrfOK(r, s) {
			c.message(w, http.StatusForbidden, "Request refused", "The form was stale or came from another site. Reload the page and try again.", nil)
			return
		}
		h(w, r, s)
	})
}

// operatorForm is form for operators.
func (c *Console) operatorForm(h handler) http.HandlerFunc {
	return c.form(func(w http.ResponseWriter, r *http.Request, s *Session) {
		if !s.Operator {
			c.message(w, http.StatusForbidden, "Pool operators only", "Only the pool's operators can do this. Nothing was changed.", nil)
			return
		}
		h(w, r, s)
	})
}

// fresh wraps guard(h) with the fresh-login requirement, checked after guard.
func (c *Console) fresh(guard func(handler) http.HandlerFunc, h handler) http.HandlerFunc {
	return guard(func(w http.ResponseWriter, r *http.Request, s *Session) {
		if time.Since(s.LoginAt) > c.cfg.FreshLogin {
			// Straight to a fresh sign-in (usually invisible), then back to the
			// form with a note: nothing was submitted.
			back := withFlash(safeReturn(r.FormValue("return")),
				"You were signed in again, since this needs a recent sign-in. Nothing was changed yet: please submit once more.")
			http.Redirect(w, r, "/auth/login?fresh=1&return="+url.QueryEscape(back), http.StatusSeeOther)
			return
		}
		h(w, r, s)
	})
}

func (c *Console) csrfOK(r *http.Request, s *Session) bool {
	if o := r.Header.Get("Origin"); o != "" && o != c.cfg.PublicURL {
		return false
	}
	tok := r.FormValue("csrf")
	return tok != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(s.CSRF)) == 1
}

func (c *Console) headers(w http.ResponseWriter) {
	h := w.Header()
	formAction := "'self'"
	if u, err := url.Parse(c.cfg.Issuer); err == nil && u.Host != "" {
		formAction += " " + u.Scheme + "://" + u.Host // the fresh-login redirect goes to the IdP
	}
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self'; font-src 'self'; form-action "+formAction+"; frame-ancestors 'none'; base-uri 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	// Not "no-referrer": under that policy browsers send "Origin: null" on
	// same-origin form POSTs, which csrfOK (rightly) refuses.
	h.Set("Referrer-Policy", "same-origin")
	// no-transform: proxies in front of the hub must not rewrite pages.
	// Cloudflare's email obfuscation replaces every address with
	// "[email protected]" plus a script to decode it, which the CSP blocks, so
	// operators would see no contacts at all.
	h.Set("Cache-Control", "no-store, no-transform")
	h.Set("Strict-Transport-Security", "max-age=31536000")
}

// staticFiles sets caching for /static/. The layout links the stylesheet as
// style.css?v=<content hash>, so a versioned URL never changes and can be
// cached for good; anything else (fonts) is kept for a day. Without this,
// caches in front of the hub (Cloudflare's default is 4h) keep serving an old
// stylesheet to new pages after an upgrade.
func staticFiles(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		if r.URL.Query().Has("v") {
			h.Set("Cache-Control", "public, max-age=31536000, immutable, no-transform")
		} else {
			h.Set("Cache-Control", "public, max-age=86400, no-transform")
		}
		next.ServeHTTP(w, r)
	})
}

// --- pages ------------------------------------------------------------------

type page struct {
	Session *Session
	Title   string
	Flash   string
	Error   string
	Fresh   bool // login is fresh enough for actions
	Data    any
	Page    string // template name, set by render; the nav marks the current page
	// Notices: maintenance windows shown at the top of every page (ADR-0024),
	// set by render for signed-in people; Now is when the page was made.
	Notices []maintenance.Window
	Now     time.Time
}

func (c *Console) render(w http.ResponseWriter, status int, name string, p page) {
	c.headers(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	p.Page = name
	p.Now = time.Now().UTC()
	p.Notices = c.notices(p.Session)
	if err := c.tmpl[name].Execute(w, p); err != nil {
		c.log.Error("render", "page", name, "err", err)
	}
}

func (c *Console) message(w http.ResponseWriter, status int, title, text string, fields map[string]string) {
	c.render(w, status, "message", page{Title: title, Data: map[string]any{"Text": text, "Fields": fields}})
}

func (c *Console) messageLink(w http.ResponseWriter, status int, title, text, href, label string) {
	c.render(w, status, "message", page{Title: title, Data: map[string]any{"Text": text, "Href": href, "Label": label}})
}

// dashboardData is the operator console, in three tabs: Pool (the sites),
// Requests & invitations (what's waiting on an operator, the invite form, and
// open invitations), and Audit log.
type dashboardData struct {
	Tab         string          // "pool", "requests", "people", "templates", "limits", "maintenance", or "audit"
	Requests    []requestRow    // join and hosting requests waiting for a decision, oldest first
	Invitations []invitationRow // unused invitations
	Sites       []enrollment.Site
	Alerts      []store.AuditRecord
	Audit       auditView // Audit log tab only
	People      peopleData
	Templates   templatesData
	Limits      []limits.Row // pool-wide limits (Limits tab)
	Timeouts    timeoutsView // the pool's default session timeouts (Limits tab)
	// Pool tab: each site as a tile, with what its sessions use against
	// what its nodes hold.
	Tiles []siteTile
	// Windows: every maintenance window, open ones first (Maintenance tab).
	Windows []maintenance.Window
	// AccessWaiting counts access requests waiting (the People tab's badge).
	AccessWaiting int
	DefaultTTL    string
}

// requestRow is one request in a Requests list. For operators: a cluster
// confirmed with an invitation (or the hub's own cluster) waiting for
// approval, or someone asking to host a site. For a site admin: the same two
// kinds, as they asked them. Exactly one of Join and Hosting is set.
type requestRow struct {
	Kind    string // "invited", "local", or "request"
	At      time.Time
	Join    *enrollment.Request
	Hosting *enrollment.HostingRequest
}

// auditView is one page of the audit log.
type auditView struct {
	Records    []auditRow
	Site       string // filter: target
	AlertsOnly bool
	Next       int64 // id for the next (older) page; 0 when this is the last
}

// auditRow is an audit record with its details ready to show: empty values
// dropped, and values that are a known person's subject shown as their email.
type auditRow struct {
	store.AuditRecord
	Details []auditDetail
}

type auditDetail struct {
	Key, Value string
	Raw        string // the recorded value, when Value is a person's email instead
}

const auditPageLen = 50

type invitationRow struct {
	enrollment.Invitation
	State  string
	Values string // what the invited person installs with (My sites only)
}

// home is the operator console for operators and My sites for everyone else.
func (c *Console) home(w http.ResponseWriter, r *http.Request, s *Session) {
	if !s.Operator {
		// Site admins, and anyone invited to host a site, get My sites;
		// everyone else (members) just launches.
		to := "/app/"
		if s.Hosts() {
			to = "/my"
		} else if invs, err := c.svc.ListInvitations(r.Context(), s.Sub, 5); err == nil {
			now := time.Now()
			for _, i := range invs {
				if i.State(now) == "unused" {
					to = "/my"
				}
			}
		}
		http.Redirect(w, r, to, http.StatusFound)
		return
	}
	ctx := r.Context()
	qs := r.URL.Query()
	d := dashboardData{Tab: "pool"}
	switch qs.Get("tab") {
	case "requests", "audit", "people", "templates", "limits", "maintenance":
		d.Tab = qs.Get("tab")
	}
	reqs, err := c.svc.ListRequests(ctx, 100)
	var hosting []enrollment.HostingRequest
	if err == nil {
		hosting, err = c.svc.ListHostingRequests(ctx, "", 100)
	}
	var invs []enrollment.Invitation
	if err == nil {
		invs, err = c.svc.ListInvitations(ctx, "", 100)
	}
	if err == nil {
		d.Sites, err = c.svc.ListSites(ctx, "")
	}
	if err == nil {
		d.Alerts, err = c.store.RecentAudit(ctx, 10, true)
	}
	if err == nil && d.Tab == "audit" {
		d.Audit, err = c.auditPage(ctx, qs)
	}
	if err == nil && d.Tab == "people" {
		d.People, err = c.loadPeople(ctx)
	}
	if err == nil && d.Tab == "templates" {
		d.Templates, err = c.loadTemplates(ctx)
	}
	if err == nil && d.Tab == "pool" {
		d.Tiles, err = c.siteTiles(ctx, d.Sites)
	}
	if err == nil && d.Tab == "maintenance" {
		d.Windows, err = c.cfg.Maintenance.List(ctx, "", 100)
	}
	if err == nil && d.Tab == "limits" {
		d.Limits, err = c.cfg.Limits.List(ctx, limits.ScopePool, "")
		if err == nil {
			d.Timeouts.Default = c.cfg.Limits.TimeoutDefaults
			d.Timeouts.Set, err = c.cfg.Limits.GetTimeouts(ctx, "")
		}
	}
	if err == nil {
		var waiting []access.Request
		waiting, err = c.access.ListRequests(ctx, access.RequestFilter{Pending: true})
		d.AccessWaiting = len(waiting)
	}
	if err != nil {
		c.internal(w, "dashboard", err)
		return
	}
	for i := range reqs {
		if q := &reqs[i]; q.State == api.StatePending {
			kind := "invited"
			if q.Local {
				kind = "local"
			}
			d.Requests = append(d.Requests, requestRow{Kind: kind, At: q.RequestedAt, Join: q})
		}
	}
	for i := range hosting {
		if h := &hosting[i]; h.State == "pending" {
			d.Requests = append(d.Requests, requestRow{Kind: "request", At: h.RequestedAt, Hosting: h})
		}
	}
	sort.Slice(d.Requests, func(a, b int) bool { return d.Requests[a].At.Before(d.Requests[b].At) })
	now := time.Now()
	for _, i := range invs {
		if st := i.State(now); st == "unused" {
			d.Invitations = append(d.Invitations, invitationRow{Invitation: i, State: st})
		}
	}
	d.DefaultTTL = c.svc.DefaultTTL.String()
	c.render(w, http.StatusOK, "dashboard", page{Session: s, Title: "Pool operator console", Flash: qs.Get("flash"), Error: qs.Get("error"),
		Fresh: time.Since(s.LoginAt) <= c.cfg.FreshLogin, Data: d})
}

// auditPage reads one page of the audit log: ?site= filters by target,
// ?alerts=1 to alerts, ?before= pages to older records.
func (c *Console) auditPage(ctx context.Context, qs url.Values) (auditView, error) {
	v := auditView{Site: strings.TrimSpace(qs.Get("site")), AlertsOnly: qs.Get("alerts") == "1"}
	before, _ := strconv.ParseInt(qs.Get("before"), 10, 64)
	recs, err := c.store.AuditPage(ctx, store.AuditQuery{Limit: auditPageLen + 1, Before: before, Target: v.Site, AlertsOnly: v.AlertsOnly})
	if err != nil {
		return v, err
	}
	if len(recs) > auditPageLen {
		recs = recs[:auditPageLen]
		v.Next = recs[len(recs)-1].ID
	}
	var vals []string
	for _, a := range recs {
		for _, x := range a.Detail {
			if s, ok := x.(string); ok && s != "" {
				vals = append(vals, s)
			}
		}
	}
	names, err := c.store.PeopleNames(ctx, vals)
	if err != nil {
		return v, err
	}
	for _, a := range recs {
		row := auditRow{AuditRecord: a}
		keys := make([]string, 0, len(a.Detail))
		for k := range a.Detail {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			x := a.Detail[k]
			if x == nil || x == "" {
				continue
			}
			d := auditDetail{Key: k, Value: fmt.Sprint(x)}
			if n, ok := names[d.Value]; ok && n != d.Value {
				d.Raw, d.Value = d.Value, n
			}
			row.Details = append(row.Details, d)
		}
		v.Records = append(v.Records, row)
	}
	return v, nil
}

// myData is My sites, in two tabs like the operator console: the sites this
// person looks after, and their invitations and requests.
type myData struct {
	Tab         string // "sites" or "requests"
	Sites       []enrollment.Site
	Invitations []invitationRow // unused invitations, with the values to install
	Requests    []requestRow    // waiting for an operator
	Past        []requestRow    // decided or expired, newest first
	JoinURL     string
	// NoOperators: the hub has no pool operators yet (first install).
	NoOperators bool

	// ADR-0017: where this person may launch, the sites they could ask to
	// use, their own access requests, and requests waiting on them as a site admin.
	LaunchSites []string
	AdminSites  []string
	// Tiles: the sites they look after, as on the Pool tab.
	Tiles          []siteTile
	OtherSites     []string
	AccessRequests []access.Request // their own, newest first
	AdminWaiting   []access.Request // pending, at sites they're an admin of
	Suspended      bool
}

// Waiting is what the Requests & invitations tab counts.
func (d myData) Waiting() int { return len(d.Invitations) + len(d.Requests) + len(d.AdminWaiting) }

// my is "My sites": everything a site admin needs, for their own sites only.
func (c *Console) my(w http.ResponseWriter, r *http.Request, s *Session) {
	ctx := r.Context()
	d := myData{JoinURL: c.cfg.PublicURL + "/join"}
	hosting, err := c.svc.ListHostingRequests(ctx, s.Sub, 25)
	var invs []enrollment.Invitation
	if err == nil {
		invs, err = c.svc.ListInvitations(ctx, s.Sub, 25)
	}
	var reqs []enrollment.Request
	if err == nil {
		reqs, err = c.svc.ListMyRequests(ctx, s.Sub, 25)
	}
	if err == nil {
		d.Sites, err = c.svc.ListSites(ctx, s.Sub)
	}
	if err == nil {
		d.Tiles, err = c.siteTiles(ctx, d.Sites)
	}
	if err == nil {
		var n int
		n, err = c.store.OperatorCount(ctx)
		d.NoOperators = n == 0
	}
	d.LaunchSites, d.AdminSites = s.Roles.LaunchSites(), s.Roles.AdminSites
	var active []string
	if err == nil {
		active, err = c.access.ActiveSites(ctx)
	}
	if err == nil {
		d.AccessRequests, err = c.access.ListRequests(ctx, access.RequestFilter{Sub: s.Sub, Limit: 25})
	}
	if err == nil && len(d.AdminSites) > 0 {
		d.AdminWaiting, err = c.access.ListRequests(ctx, access.RequestFilter{Sites: d.AdminSites, Pending: true})
	}
	if err != nil {
		c.internal(w, "my", err)
		return
	}
	asked := map[string]bool{}
	for _, q := range d.AccessRequests {
		if q.State == "pending" {
			asked[q.Site] = true
		}
	}
	for _, name := range active {
		if !slices.Contains(d.LaunchSites, name) && !asked[name] {
			d.OtherSites = append(d.OtherSites, name)
		}
	}
	now := time.Now()
	for _, i := range invs {
		if st := i.State(now); st == "unused" {
			d.Invitations = append(d.Invitations, invitationRow{Invitation: i, State: st, Values: c.siteValues(i.SiteName)})
		}
	}
	for i := range reqs {
		q := &reqs[i]
		row := requestRow{Kind: "invited", At: q.RequestedAt, Join: q}
		if q.State == api.StatePending {
			d.Requests = append(d.Requests, row)
		} else {
			d.Past = append(d.Past, row)
		}
	}
	for i := range hosting {
		h := &hosting[i]
		row := requestRow{Kind: "request", At: h.RequestedAt, Hosting: h}
		if h.State == "pending" {
			d.Requests = append(d.Requests, row)
		} else {
			d.Past = append(d.Past, row)
		}
	}
	sort.Slice(d.Requests, func(a, b int) bool { return d.Requests[a].At.Before(d.Requests[b].At) })
	sort.Slice(d.Past, func(a, b int) bool { return d.Past[a].At.After(d.Past[b].At) })
	// Open on the tab with something in it: someone just invited has no sites yet.
	switch r.URL.Query().Get("tab") {
	case "requests":
		d.Tab = "requests"
	case "sites":
		d.Tab = "sites"
	default:
		d.Tab = "sites"
		if len(d.Sites) == 0 && len(d.LaunchSites) == 0 && (d.Waiting() > 0 || len(d.Past) > 0) {
			d.Tab = "requests"
		}
	}
	c.render(w, http.StatusOK, "my", page{Session: s, Title: "My sites", Flash: r.URL.Query().Get("flash"), Error: r.URL.Query().Get("error"), Data: d})
}

// siteValues is the part of the chart values that ties a site to this hub.
func (c *Console) siteValues(site string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "engine:\n  site:\n    name: %s\n    hubURL: %s\n", site, c.cfg.AgentURL)
	// The site checks every launch's sign-in itself (ADR-0023): with this
	// pool's identity provider, for this hub's client.
	fmt.Fprintf(&b, "    trust:\n      oidc:\n        issuers: [%s]\n        audiences: [%s]\n", c.cfg.Issuer, c.cfg.ClientID)
	if c.cfg.RecoveryKeyFingerprint != "" {
		fmt.Fprintf(&b, "    hubTrust:\n      recoveryKeyFingerprint: %s\n", c.cfg.RecoveryKeyFingerprint)
	}
	return b.String()
}

func (c *Console) createHostingRequest(w http.ResponseWriter, r *http.Request, s *Session) {
	h, err := c.svc.CreateHostingRequest(r.Context(), s.Sub, r.FormValue("site"), r.FormValue("organization"), r.FormValue("note"))
	var ve enrollment.ValidationError
	if errors.As(err, &ve) {
		c.messageLink(w, http.StatusBadRequest, "Request not sent", ve.Msg, "/my", "Back to My sites")
		return
	}
	if err != nil {
		c.internal(w, "createHostingRequest", err)
		return
	}
	http.Redirect(w, r, "/my?tab=requests&flash="+url.QueryEscape("Request to host "+h.SiteName+" sent. A pool operator will review it; the invitation will appear here."), http.StatusSeeOther)
}

// --- /join: confirm a cluster's code ----------------------------------------

func (c *Console) joinPage(w http.ResponseWriter, r *http.Request, s *Session) {
	// /join?code=... (e.g. coming back from a fresh sign-in) looks it up directly.
	if r.URL.Query().Get("code") != "" {
		c.joinLookup(w, r, s)
		return
	}
	c.render(w, http.StatusOK, "join", page{Session: s, Title: "Confirm a cluster", Data: map[string]any{"Code": ""}})
}

type confirmData struct {
	Code        string
	Device      enrollment.Device
	Invitations []enrollment.Invitation
}

func (c *Console) joinLookup(w http.ResponseWriter, r *http.Request, s *Session) {
	code := r.FormValue("code")
	if !c.allowCode(s.Sub) {
		c.render(w, http.StatusTooManyRequests, "join", page{Session: s, Title: "Confirm a cluster",
			Error: "Too many codes tried. Wait a few minutes, then try again.", Data: map[string]any{"Code": code}})
		return
	}
	dev, invs, err := c.svc.LookupDevice(r.Context(), s.Sub, code)
	if errors.Is(err, enrollment.ErrNotFound) {
		c.render(w, http.StatusNotFound, "join", page{Session: s, Title: "Confirm a cluster",
			Error: "No cluster is waiting with that code. Codes last 10 minutes; the agent's log shows a new one when it expires.", Data: map[string]any{"Code": code}})
		return
	}
	if err != nil {
		c.internal(w, "joinLookup", err)
		return
	}
	norm, _ := enrollment.NormalizeCode(code)
	c.render(w, http.StatusOK, "confirm", page{Session: s, Title: "Confirm " + dev.SiteName, Fresh: time.Since(s.LoginAt) <= c.cfg.FreshLogin,
		Flash: r.URL.Query().Get("flash"),
		Data:  confirmData{Code: enrollment.FormatCode(norm), Device: dev, Invitations: invs}})
}

func (c *Console) joinConfirm(w http.ResponseWriter, r *http.Request, s *Session) {
	// The same budget as looking a code up: guessing codes here is no
	// cheaper (ADR-0028 §6).
	if !c.allowCode(s.Sub) {
		c.messageLink(w, http.StatusTooManyRequests, "Too many tries", "Wait a minute, then enter the code again.", "/join", "Enter a code")
		return
	}
	q, err := c.svc.ConfirmDevice(r.Context(), s.Sub, r.FormValue("code"), r.FormValue("invitation"))
	var ve enrollment.ValidationError
	switch {
	case errors.As(err, &ve):
		c.messageLink(w, http.StatusConflict, "Not confirmed", ve.Msg, "/join", "Try again")
	case errors.Is(err, enrollment.ErrNotFound):
		c.messageLink(w, http.StatusNotFound, "Not confirmed", "No cluster is waiting with that code for that invitation. Codes last 10 minutes: enter the newest code from the agent's log, with the invitation for that site.", "/join", "Enter a code")
	case err != nil:
		c.internal(w, "joinConfirm", err)
	default:
		c.log.Info("cluster confirmed", "site", q.SiteName, "by", s.Sub, "enrollment", q.ID)
		http.Redirect(w, r, "/my?tab=requests&flash="+url.QueryEscape("Confirmed. "+q.SiteName+" is waiting for a pool operator to approve it; its agent finishes joining on its own."), http.StatusSeeOther)
	}
}

// allowCode limits code lookups per person: 10, then one a minute.
func (c *Console) allowCode(sub string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.codeTries == nil {
		c.codeTries = map[string]*rate.Limiter{}
	}
	l, ok := c.codeTries[sub]
	if !ok && len(c.codeTries) >= 10000 {
		// Full: forget people whose budget has refilled (idle); never reset
		// everyone, which would give a guesser a fresh budget.
		for k, v := range c.codeTries {
			if v.Tokens() >= 10 {
				delete(c.codeTries, k)
			}
		}
		if len(c.codeTries) >= 10000 {
			return false
		}
	}
	if !ok {
		l = rate.NewLimiter(rate.Every(time.Minute), 10)
		c.codeTries[sub] = l
	}
	return l.Allow()
}

// --- operator actions -------------------------------------------------------

func (c *Console) createInvitation(w http.ResponseWriter, r *http.Request, s *Session) {
	ttl, err := time.ParseDuration(r.FormValue("ttl"))
	if err != nil {
		ttl = 0
	}
	inv, err := c.svc.CreateInvitation(r.Context(), s.Sub, r.FormValue("site"), r.FormValue("owner"), ttl, strings.TrimSpace(r.FormValue("note")))
	var ve enrollment.ValidationError
	if errors.As(err, &ve) {
		c.messageLink(w, http.StatusBadRequest, "Invitation not created", ve.Msg, "/", "Back")
		return
	}
	if err != nil {
		c.internal(w, "createInvitation", err)
		return
	}
	c.afterInvite(w, r, s, inv)
}

// inviteEmail is where the invitation can be sent: the invited email, or the
// email of the person it belongs to. Empty if unknown.
func inviteEmail(inv enrollment.Invitation) string {
	if inv.OwnerEmail != "" {
		return inv.OwnerEmail
	}
	if strings.Contains(inv.Owner, "@") {
		return inv.Owner
	}
	return ""
}

// inviteText is the invitation message: shown to the operator to send, and
// emailed when email is on. It holds nothing secret; signing in is what
// proves who you are.
func (c *Console) inviteText(inv enrollment.Invitation) (subject, body string) {
	who := "the account you used to sign in before"
	if e := inviteEmail(inv); e != "" {
		who = e
	}
	subject = fmt.Sprintf("You're invited to join %s as site %q", c.cfg.DisplayName, inv.SiteName)
	body = fmt.Sprintf(`Hello,

You've been invited to add a Kubernetes cluster to %[1]s as site "%[2]s".

1. Sign in at %[3]s/my with %[4]s.
2. Under My sites you'll find your invitation and the chart values to
   install Public Pool with (role: site).
3. Once installed, the agent checks your cluster and prints a short code
   in its log:
     kubectl -n <namespace> logs deploy/<release>-public-pool-agent | grep code
4. Enter the code at %[3]s/join and confirm it's your cluster.
   A pool operator then approves it, and your cluster joins on its own.

This invitation is good until %[5]s.
Nothing in this message is secret: signing in is what lets you join.

--
%[1]s, %[3]s
If you didn't expect this, you can ignore it.
`, c.cfg.DisplayName, inv.SiteName, c.cfg.PublicURL, who, ts(inv.ExpiresAt))
	return subject, body
}

// emailInvite sends the invitation and records the outcome in the audit log.
func (c *Console) emailInvite(ctx context.Context, actor string, inv enrollment.Invitation) error {
	to := inviteEmail(inv)
	if to == "" {
		return errors.New("no email address is known for this person")
	}
	subject, body := c.inviteText(inv)
	err := c.cfg.Mail.Send(ctx, mail.Message{To: to, Subject: subject, Body: body})
	detail := map[string]any{"invitation": inv.ID, "to": to}
	if err != nil {
		detail["error"] = err.Error()
		c.log.Warn("invitation email not sent", "invitation", inv.ID, "err", err)
		_ = store.Audit(ctx, c.store.Pool, actor, "invitation.email-failed", inv.SiteName, false, detail)
		return err
	}
	_ = store.Audit(ctx, c.store.Pool, actor, "invitation.email-sent", inv.SiteName, false, detail)
	return nil
}

// afterInvite emails a new invitation (when email is on) and shows its page.
func (c *Console) afterInvite(w http.ResponseWriter, r *http.Request, s *Session, inv enrollment.Invitation) {
	q := url.Values{"flash": {"Invited " + inv.Owner + " to join as " + inv.SiteName + "."}}
	if c.cfg.Mail != nil && inviteEmail(inv) != "" {
		if err := c.emailInvite(r.Context(), s.Sub, inv); err != nil {
			q.Set("error", "The invitation email was not sent: "+err.Error()+". Send the message below yourself, or try again.")
		} else {
			q.Set("flash", q.Get("flash")+" Emailed to "+inviteEmail(inv)+".")
		}
	}
	http.Redirect(w, r, "/invitations/"+url.PathEscape(inv.ID)+"?"+q.Encode(), http.StatusSeeOther)
}

func (c *Console) sendInvitation(w http.ResponseWriter, r *http.Request, s *Session) {
	id := r.PathValue("id")
	inv, err := c.svc.GetInvitation(r.Context(), id)
	if errors.Is(err, enrollment.ErrNotFound) {
		c.message(w, http.StatusNotFound, "No such invitation", "", nil)
		return
	}
	if err != nil {
		c.internal(w, "sendInvitation", err)
		return
	}
	back := "/invitations/" + url.PathEscape(id)
	switch {
	case c.cfg.Mail == nil:
		http.Redirect(w, r, back+"?error="+url.QueryEscape("Email is off on this hub (engine.hub.email)."), http.StatusSeeOther)
	case inv.State(time.Now()) != "unused":
		http.Redirect(w, r, back+"?error="+url.QueryEscape("Only an unused invitation can be sent."), http.StatusSeeOther)
	default:
		if err := c.emailInvite(r.Context(), s.Sub, inv); err != nil {
			http.Redirect(w, r, back+"?error="+url.QueryEscape("Not sent: "+err.Error()), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, back+"?flash="+url.QueryEscape("Emailed to "+inviteEmail(inv)+"."), http.StatusSeeOther)
	}
}

// invitation shows one invitation and its message.
func (c *Console) invitation(w http.ResponseWriter, r *http.Request, s *Session) {
	inv, err := c.svc.GetInvitation(r.Context(), r.PathValue("id"))
	if errors.Is(err, enrollment.ErrNotFound) {
		c.message(w, http.StatusNotFound, "No such invitation", "", nil)
		return
	}
	if err != nil {
		c.internal(w, "invitation", err)
		return
	}
	subject, body := c.inviteText(inv)
	c.render(w, http.StatusOK, "invitation", page{Session: s, Title: "Invitation for " + inv.SiteName,
		Flash: r.URL.Query().Get("flash"), Error: r.URL.Query().Get("error"), Fresh: time.Since(s.LoginAt) <= c.cfg.FreshLogin,
		Data: map[string]any{"Invitation": inv, "State": inv.State(time.Now()), "Subject": subject, "Message": body,
			"Open": c.cfg.SignIn == "open", "MailOn": c.cfg.Mail != nil, "Email": inviteEmail(inv)}})
}

func (c *Console) revokeInvitation(w http.ResponseWriter, r *http.Request, s *Session) {
	err := c.svc.RevokeInvitation(r.Context(), s.Sub, r.PathValue("id"))
	var ve enrollment.ValidationError
	if errors.As(err, &ve) {
		c.messageLink(w, http.StatusConflict, "Not revoked", ve.Msg, "/", "Back")
		return
	}
	if err != nil {
		c.internal(w, "revokeInvitation", err)
		return
	}
	http.Redirect(w, r, "/?tab=requests&flash="+url.QueryEscape("Invitation revoked."), http.StatusSeeOther)
}

func (c *Console) approveHosting(w http.ResponseWriter, r *http.Request, s *Session) {
	ttl, err := time.ParseDuration(r.FormValue("ttl"))
	if err != nil {
		ttl = 0
	}
	inv, err := c.svc.DecideHostingRequest(r.Context(), s.Sub, r.PathValue("id"), true, ttl, r.FormValue("note"))
	if c.hostingError(w, err) {
		return
	}
	c.afterInvite(w, r, s, *inv)
}

func (c *Console) declineHosting(w http.ResponseWriter, r *http.Request, s *Session) {
	_, err := c.svc.DecideHostingRequest(r.Context(), s.Sub, r.PathValue("id"), false, 0, r.FormValue("note"))
	if c.hostingError(w, err) {
		return
	}
	http.Redirect(w, r, "/?tab=requests&flash="+url.QueryEscape("Hosting request declined."), http.StatusSeeOther)
}

func (c *Console) hostingError(w http.ResponseWriter, err error) bool {
	var ve enrollment.ValidationError
	switch {
	case err == nil:
		return false
	case errors.As(err, &ve):
		c.messageLink(w, http.StatusBadRequest, "Not done", ve.Msg, "/", "Back")
	case errors.Is(err, enrollment.ErrNotPending):
		c.messageLink(w, http.StatusConflict, "Not done", "That request was already decided.", "/", "Back")
	case errors.Is(err, enrollment.ErrNotFound):
		c.message(w, http.StatusNotFound, "No such hosting request", "", nil)
	default:
		c.internal(w, "hosting decision", err)
	}
	return true
}

func (c *Console) request(w http.ResponseWriter, r *http.Request, s *Session) {
	q, err := c.svc.GetRequest(r.Context(), r.PathValue("id"))
	if errors.Is(err, enrollment.ErrNotFound) {
		c.message(w, http.StatusNotFound, "No such join request", "", nil)
		return
	}
	if err != nil {
		c.internal(w, "request", err)
		return
	}
	c.render(w, http.StatusOK, "request", page{Session: s, Title: "Join request from " + q.SiteName, Error: r.URL.Query().Get("error"),
		Fresh: time.Since(s.LoginAt) <= c.cfg.FreshLogin, Data: q})
}

func (c *Console) approve(w http.ResponseWriter, r *http.Request, s *Session) {
	id := r.PathValue("id")
	q, err := c.svc.Approve(r.Context(), s.Sub, id, r.FormValue("note"))
	switch {
	case err == nil:
		c.log.Info("site approved", "site", q.SiteName, "by", s.Sub)
		http.Redirect(w, r, "/?flash="+url.QueryEscape("Approved "+q.SiteName+". Its agent picks this up on its next poll."), http.StatusSeeOther)
	case errors.Is(err, enrollment.ErrNotPending), errors.Is(err, enrollment.ErrExpired), errors.Is(err, enrollment.ErrSiteExists):
		http.Redirect(w, r, "/requests/"+url.PathEscape(id)+"?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
	case errors.Is(err, enrollment.ErrNotFound):
		c.message(w, http.StatusNotFound, "No such join request", "", nil)
	default:
		c.internal(w, "approve", err)
	}
}

func (c *Console) reject(w http.ResponseWriter, r *http.Request, s *Session) {
	id := r.PathValue("id")
	err := c.svc.Reject(r.Context(), s.Sub, id, r.FormValue("note"))
	switch {
	case err == nil:
		http.Redirect(w, r, "/?tab=requests&flash="+url.QueryEscape("Join request rejected. The invitation stays used; issue a new one if needed."), http.StatusSeeOther)
	case errors.Is(err, enrollment.ErrNotPending):
		http.Redirect(w, r, "/requests/"+url.PathEscape(id)+"?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
	default:
		c.internal(w, "reject", err)
	}
}

func (c *Console) internal(w http.ResponseWriter, where string, err error) {
	c.log.Error(where, "err", err)
	c.message(w, http.StatusInternalServerError, "Internal error", "", nil)
}

// --- helpers ----------------------------------------------------------------

func randomString() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func hash(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}

// withFlash adds a flash message to a local path.
func withFlash(path, msg string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "flash=" + url.QueryEscape(msg)
}

// freshWindow says how recent a sign-in must be, for people ("15 minutes").
func freshWindow(d time.Duration) string {
	switch {
	case d == time.Hour:
		return "1 hour"
	case d > time.Hour && d%time.Hour == 0:
		return fmt.Sprintf("%d hours", d/time.Hour)
	case d == time.Minute:
		return "1 minute"
	}
	return fmt.Sprintf("%d minutes", int(d.Minutes()))
}

// safeReturn allows only local absolute paths, so the login can't be used as an open redirect.
func safeReturn(p string) string {
	if p == "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.HasPrefix(p, "/\\") || strings.ContainsAny(p, "\r\n") {
		return "/"
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	return p
}

func ago(t time.Time) string { return human(time.Since(t)) + " ago" }

func until(t time.Time) string {
	d := time.Until(t)
	if d < 0 {
		return "expired " + human(-d) + " ago"
	}
	return "in " + human(d)
}

func ts(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

func human(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
