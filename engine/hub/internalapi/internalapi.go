// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package internalapi is the engine API for hub-internal callers (the product
// services, ADR-0006), on the internal listener only (ClusterIP, never routed
// by the Ingress). Every call carries a projected ServiceAccount token
// (audience public-pool-hub), checked with a TokenReview; only the
// configured ServiceAccounts are accepted (ADR-0016).
//
// Boundary: engine package; must never import product/... (ADR-0001).
package internalapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	authnv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/Gin-G/public-pool/engine/api"
	engineconfig "github.com/Gin-G/public-pool/engine/config"
	"github.com/Gin-G/public-pool/engine/hub/access"
	"github.com/Gin-G/public-pool/engine/hub/homestore"
	"github.com/Gin-G/public-pool/engine/hub/limits"
	"github.com/Gin-G/public-pool/engine/hub/maintenance"
	"github.com/Gin-G/public-pool/engine/hub/store"
	"github.com/Gin-G/public-pool/engine/hub/templates"
	"github.com/Gin-G/public-pool/engine/hub/tunnel"
	"github.com/Gin-G/public-pool/engine/hub/workorders"
)

// Audience of the projected tokens callers present.
const Audience = "public-pool-hub"

// Authenticator returns the caller's identity (e.g. a ServiceAccount username).
type Authenticator interface {
	Authenticate(ctx context.Context, token string) (string, error)
}

// TokenReviewer authenticates with the Kubernetes TokenReview API.
type TokenReviewer struct {
	Kube kubernetes.Interface
}

func (t TokenReviewer) Authenticate(ctx context.Context, token string) (string, error) {
	tr, err := t.Kube.AuthenticationV1().TokenReviews().Create(ctx, &authnv1.TokenReview{
		Spec: authnv1.TokenReviewSpec{Token: token, Audiences: []string{Audience}},
	}, metav1.CreateOptions{})
	if err != nil {
		return "", err
	}
	if !tr.Status.Authenticated || !slices.Contains(tr.Status.Audiences, Audience) {
		return "", errors.New("token not accepted")
	}
	return tr.Status.User.Username, nil
}

type API struct {
	Auth Authenticator
	// Callers are the identities allowed, e.g. system:serviceaccount:public-pool:pp-public-pool-services.
	Callers []string
	Store   *store.Store
	Access  *access.Service
	// Templates: what each site hosts and can launch (ADR-0034).
	Templates *templates.Service
	// Limits caps what people may use (ADR-0022); nil: no limits.
	Limits *limits.Service

	Orders *workorders.Service
	// Maintenance gives the launch pages the hub's maintenance notices
	// (ADR-0024); nil: none.
	Maintenance *maintenance.Service
	Tunnels     *tunnel.Registry
	Hosts       tunnel.Hosts
	// StyleURL is the console stylesheet's versioned URL, passed to the
	// product services so their pages use the same, cache-safe file.
	StyleURL string
	// IdleTimeout of console sessions (as the console enforces it).
	IdleTimeout time.Duration
	Log         *slog.Logger
}

func (a *API) Register(mux *http.ServeMux) {
	mux.Handle("POST /internal/v1/web-sessions:resolve", a.guard(a.resolve))
	mux.Handle("GET /internal/v1/offers", a.guard(a.offers))
	mux.Handle("POST /internal/v1/work-orders", a.guard(a.createOrder))
	mux.Handle("GET /internal/v1/work-orders", a.guard(a.listOrders))
	mux.Handle("GET /internal/v1/work-orders/{id}", a.guard(a.getOrder))
	mux.Handle("GET /internal/v1/usage", a.guard(a.usage))
	mux.Handle("GET /internal/v1/favorites", a.guard(a.listFavorites))
	mux.Handle("POST /internal/v1/favorites", a.guard(a.setFavorite))
}

func (a *API) guard(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || tok == "" {
			problem(w, http.StatusUnauthorized, "A ServiceAccount token is required")
			return
		}
		who, err := a.Auth.Authenticate(r.Context(), tok)
		if err != nil || !slices.Contains(a.Callers, who) {
			if a.Log != nil {
				a.Log.Warn("internal API caller refused", "who", who, "err", err)
			}
			problem(w, http.StatusForbidden, "Not an allowed caller")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
		h(w, r)
	})
}

// WebSession is a console session as the product services see it.
type WebSession struct {
	Sub      string    `json:"sub"`
	Email    string    `json:"email"`
	Name     string    `json:"name"`
	CSRF     string    `json:"csrf"`
	LoginAt  time.Time `json:"loginAt"`
	Operator bool      `json:"operator"`
	// ContactSites are the sites this person is a site admin of (the older
	// name, kept for compatibility); AdminSites is the same list.
	ContactSites []string `json:"contactSites"`
	AdminSites   []string `json:"adminSites"`
	// LaunchSites are where this person may launch sessions (ADR-0017).
	LaunchSites []string `json:"launchSites"`
	// LaunchApps is what they may launch at each of those (ADR-0037):
	// site -> template -> sizes, with "*" for every template or every size.
	// The pages use it to show only that; createOrder enforces it.
	LaunchApps map[string]map[string][]string `json:"launchApps"`
	StyleURL   string                         `json:"styleURL,omitempty"`
	// Notices: maintenance windows to show this person on every page:
	// pool-wide ones, and those at sites they may launch at or manage
	// (all sites for operators) (ADR-0024).
	Notices []Notice `json:"notices"`
}

// Notice is a maintenance window as the launch pages show it.
type Notice struct {
	Site     string     `json:"site,omitempty"` // empty: the whole pool
	Message  string     `json:"message"`
	Action   string     `json:"action"` // notice, cordon, drain
	StartsAt time.Time  `json:"startsAt"`
	EndsAt   *time.Time `json:"endsAt,omitempty"`
	InForce  bool       `json:"inForce"` // started (and not ended)
}

func notices(ws []maintenance.Window, now time.Time) []Notice {
	out := []Notice{}
	for _, w := range ws {
		out = append(out, Notice{Site: w.Site, Message: w.Message, Action: w.Action, StartsAt: w.StartsAt, EndsAt: w.EndsAt, InForce: w.InForce(now)})
	}
	return out
}

// resolve turns a console session cookie into the signed-in person, so the
// product shares the console's sign-in.
func (a *API) resolve(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Cookie string `json:"cookie"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || in.Cookie == "" {
		problem(w, http.StatusBadRequest, "cookie is required")
		return
	}
	ctx := r.Context()
	now := time.Now().UTC()
	idle := a.IdleTimeout
	if idle == 0 {
		idle = time.Hour
	}
	h := sha256.Sum256([]byte(in.Cookie))
	var s WebSession
	err := a.Store.Pool.QueryRow(ctx, `UPDATE engine.web_sessions SET last_seen = $2
		WHERE id_hash = $1 AND expires_at > $2 AND last_seen > $3 RETURNING sub, email, name, csrf, login_at`,
		h[:], now, now.Add(-idle)).Scan(&s.Sub, &s.Email, &s.Name, &s.CSRF, &s.LoginAt)
	if errors.Is(err, pgx.ErrNoRows) {
		problem(w, http.StatusNotFound, "No such session")
		return
	}
	var roles access.Roles
	if err == nil {
		roles, err = a.Access.Roles(ctx, s.Sub)
	}
	if err != nil {
		a.fail(w, "resolve", err)
		return
	}
	if roles.Suspended {
		problem(w, http.StatusNotFound, "No such session")
		return
	}
	s.Operator = roles.Operator
	s.AdminSites = append([]string{}, roles.AdminSites...)
	s.ContactSites = s.AdminSites
	s.LaunchSites = roles.LaunchSites()
	s.LaunchApps = map[string]map[string][]string{}
	for _, site := range s.LaunchSites {
		apps := map[string][]string{}
		for _, p := range roles.Approved(site) {
			apps[p.Template] = append(apps[p.Template], p.Size)
		}
		s.LaunchApps[site] = apps
	}
	s.StyleURL = a.StyleURL
	s.Notices = []Notice{}
	if a.Maintenance != nil {
		ws, err := a.Maintenance.Notices(ctx, append(append([]string{}, s.LaunchSites...), s.AdminSites...), roles.Operator)
		if err != nil {
			a.fail(w, "resolve", err)
			return
		}
		s.Notices = notices(ws, now)
	}
	writeJSON(w, http.StatusOK, s)
}

type siteOffer struct {
	workorders.SiteOffer
	Connected bool `json:"connected"` // the site's tunnel is up
	// Templates the site can launch now: its own and its console ones,
	// minus what it turned off or can't run and what the pool banned, with
	// the sizes each may use (ADR-0034).
	Templates []templates.SiteTemplate `json:"templates"`
	// Sizes: the site's sizes, in full (CPU, memory, GPUs), for the launch page.
	Sizes []engineconfig.Flavor `json:"sizes"`
	// InUse: what everyone's live sessions use at the site, with the site's
	// limits for everyone together (ADR-0022): the launch page's site gauges,
	// against the capacity in the offer. Absent without limits.
	InUse *usageView `json:"inUse,omitempty"`
	// Maintenance: the site's windows that haven't ended, soonest first
	// (ADR-0024). The launch page warns before an upcoming one.
	Maintenance []Notice `json:"maintenance"`
}

func (a *API) offers(w http.ResponseWriter, r *http.Request) {
	list, err := a.Orders.Offers(r.Context())
	if err != nil {
		a.fail(w, "offers", err)
		return
	}
	var bySite map[string]limits.Usage
	if a.Limits != nil {
		if bySite, err = a.Limits.BySite(r.Context()); err != nil {
			a.fail(w, "offers", err)
			return
		}
	}
	var open []maintenance.Window
	if a.Maintenance != nil {
		if open, err = a.Maintenance.Notices(r.Context(), nil, true); err != nil {
			a.fail(w, "offers", err)
			return
		}
	}
	connected, err := a.Tunnels.Reachable(r.Context())
	if err != nil {
		a.fail(w, "offers", err)
		return
	}
	now := time.Now().UTC()
	out := make([]siteOffer, 0, len(list))
	for _, o := range list {
		caps := templates.ParseCaps(o.Offer)
		ts, err := a.Templates.Launchable(r.Context(), o.Site, caps)
		if err != nil {
			a.fail(w, "offers", err)
			return
		}
		sizes, _, err := a.Templates.SiteSizes(r.Context(), o.Site, caps)
		if err != nil {
			a.fail(w, "offers", err)
			return
		}
		if sizes == nil {
			sizes = []engineconfig.Flavor{}
		}
		so := siteOffer{SiteOffer: o, Connected: slices.Contains(connected, o.Site), Templates: ts, Sizes: sizes, Maintenance: []Notice{}}
		for _, w := range open {
			if w.Site == o.Site {
				so.Maintenance = append(so.Maintenance, notices([]maintenance.Window{w}, now)...)
			}
		}
		if a.Limits != nil {
			rows, err := a.Limits.List(r.Context(), limits.ScopeSiteTotal, o.Site)
			if err != nil {
				a.fail(w, "offers", err)
				return
			}
			var total limits.Limits
			if len(rows) > 0 {
				total = rows[0].Limits
			}
			v := view(bySite[o.Site], total)
			so.InUse = &v
		}
		out = append(out, so)
	}
	writeJSON(w, http.StatusOK, out)
}

type orderView struct {
	workorders.WorkOrder
	URL string `json:"url,omitempty"` // the session's address (session.v1)
}

func (a *API) view(o workorders.WorkOrder) orderView {
	// Never hand out the signed order: a launch's carries the owner's ID
	// token, which only the site may see (ADR-0027).
	o.Signed = ""
	v := orderView{WorkOrder: o}
	if o.RouteID != "" && a.Hosts.Enabled() {
		v.URL = a.Hosts.URL(o.Site, o.RouteID)
	}
	return v
}

// LoginMargin: an ID token must stay valid at least this long to go in a
// launch order (the site checks it when the order arrives).
const LoginMargin = 2 * time.Minute

// login is the console sign-in behind a browser cookie: who, and their ID token.
func (a *API) login(ctx context.Context, cookie string) (sub, idToken string, idExp time.Time, err error) {
	now := time.Now().UTC()
	idle := a.IdleTimeout
	if idle == 0 {
		idle = time.Hour
	}
	h := sha256.Sum256([]byte(cookie))
	var exp *time.Time
	err = a.Store.Pool.QueryRow(ctx, `SELECT sub, id_token, id_token_expires_at FROM engine.web_sessions
		WHERE id_hash = $1 AND expires_at > $2 AND last_seen > $3`, h[:], now, now.Add(-idle)).Scan(&sub, &idToken, &exp)
	if exp != nil {
		idExp = *exp
	}
	return sub, idToken, idExp, err
}

func (a *API) createOrder(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Site string `json:"site"`
		Type string `json:"type"`
		// Cookie is the browser's console sign-in: the order is for that
		// person, never for someone the caller names (ADR-0023 §3).
		Cookie string `json:"cookie"`
		// Owner, if given, must be the signed-in person.
		Owner   string          `json:"owner"`
		Payload json.RawMessage `json:"payload"`
		Stops   string          `json:"stops"`
		// session.v1: one of the site's templates and one of its sizes
		// (ADR-0034). The hub resolves the template and writes the payload.
		Template string `json:"template"`
		Flavor   string `json:"flavor"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		problem(w, http.StatusBadRequest, "malformed work order")
		return
	}
	if in.Cookie == "" {
		problem(w, http.StatusUnauthorized, "a signed-in person's session is required")
		return
	}
	sub, idToken, idExp, err := a.login(r.Context(), in.Cookie)
	if errors.Is(err, pgx.ErrNoRows) {
		problem(w, http.StatusUnauthorized, "not signed in")
		return
	}
	if err != nil {
		a.fail(w, "createWorkOrder", err)
		return
	}
	if in.Owner != "" && in.Owner != sub {
		problem(w, http.StatusForbidden, "orders are only for the signed-in person")
		return
	}
	in.Owner = sub
	var opts []workorders.Option
	if in.Type == workorders.TypeSession {
		if idToken == "" || time.Until(idExp) < LoginMargin {
			problem(w, http.StatusUnauthorized, "LoginExpired: sign in again to launch")
			return
		}
		opts = append(opts, workorders.WithIDToken(idToken))
	}
	// The hub decides who may launch, not the caller (ADR-0017): the services
	// check too, but a session order for someone without access is refused here.
	if in.Type == workorders.TypeSession {
		roles, err := a.Access.Roles(r.Context(), in.Owner)
		if err != nil {
			a.fail(w, "createWorkOrder", err)
			return
		}
		if !slices.Contains(roles.LaunchSites(), in.Site) {
			problem(w, http.StatusForbidden, "you don't have access to launch at this site")
			return
		}
		payload, admit, status, msg, err := a.sessionPayload(r.Context(), in.Site, in.Template, in.Flavor, in.Owner, roles)
		if err != nil {
			a.fail(w, "createWorkOrder", err)
			return
		}
		if status != 0 {
			problem(w, status, msg)
			return
		}
		in.Payload = payload
		opts = append(opts, workorders.WithAdmit(admit))
		// Their settings files, for the session's home (ADR-0039).
		files, err := (&homestore.Service{Store: a.Store}).List(r.Context(), in.Owner)
		if err != nil {
			a.fail(w, "createWorkOrder", err)
			return
		}
		if len(files) > 0 {
			opts = append(opts, workorders.WithOnce(map[string]any{"files": files}))
		}
	}
	o, err := a.Orders.Create(r.Context(), in.Site, in.Type, in.Owner, in.Payload, in.Stops, opts...)
	var ve limits.ValidationError
	switch {
	case errors.As(err, &ve):
		problem(w, http.StatusConflict, ve.Msg)
	case errors.Is(err, errNotApproved):
		problem(w, http.StatusForbidden, notApproved)
	case errors.Is(err, workorders.ErrBadRequest):
		problem(w, http.StatusBadRequest, "malformed work order")
	case errors.Is(err, workorders.ErrSiteState):
		problem(w, http.StatusConflict, "the site is not active")
	case errors.Is(err, workorders.ErrCordoned):
		problem(w, http.StatusConflict, "the site isn't taking new sessions right now (maintenance)")
	case errors.Is(err, workorders.ErrNotReady):
		problem(w, http.StatusConflict, "the site isn't taking sessions right now: its safety checks are failing, and its admins can see why on the site's page")
	case errors.Is(err, workorders.ErrNotFound):
		problem(w, http.StatusNotFound, "no such session to stop")
	case errors.Is(err, workorders.ErrEnded):
		problem(w, http.StatusConflict, "that session has already ended, or is already stopping")
	case err != nil:
		a.fail(w, "createWorkOrder", err)
	default:
		writeJSON(w, http.StatusCreated, a.view(o))
	}
}

const notApproved = "a site admin hasn't approved you for that app at that size; ask for it on My sites"

var errNotApproved = errors.New("not approved")

// sessionPayload resolves a template at a site into a session.v1 payload,
// refusing anything not launchable there, or that the site's admins haven't
// approved the owner for (ADR-0037; status and msg set).
//
// The payload also carries the owner's email, and nothing else about them:
// the site names their account and namespace after it and has a contact if
// a session misbehaves (project lead, 2026-11-19).
//
// admit checks the approval again, and the launch limits; Create runs it under the pool-wide launch
// lock, in the transaction that inserts the order (workorders.WithAdmit).
func (a *API) sessionPayload(ctx context.Context, site, name, flavor, owner string, roles access.Roles) (payload json.RawMessage, admit func(context.Context) error, status int, msg string, err error) {
	var email string
	if err := a.Store.Pool.QueryRow(ctx, "SELECT coalesce((SELECT email FROM engine.people WHERE sub = $1), '')", owner).Scan(&email); err != nil {
		return nil, nil, 0, "", err
	}
	offers, err := a.Orders.Offers(ctx)
	if err != nil {
		return nil, nil, 0, "", err
	}
	var caps templates.Caps
	found := false
	for _, o := range offers {
		if o.Site == site {
			caps, found = templates.ParseCaps(o.Offer), true
		}
	}
	if !found {
		return nil, nil, http.StatusConflict, "the site is not active", nil
	}
	ts, err := a.Templates.Launchable(ctx, site, caps)
	if err != nil {
		return nil, nil, 0, "", err
	}
	for _, t := range ts {
		if t.Name != name {
			continue
		}
		if flavor == "" && len(t.Sizes) > 0 {
			// The first size they're approved for, else the refusal below.
			flavor = t.Sizes[0]
			for _, z := range t.Sizes {
				if roles.MayLaunch(site, name, z) {
					flavor = z
					break
				}
			}
		}
		if !slices.Contains(t.Sizes, flavor) {
			return nil, nil, http.StatusBadRequest, "that size isn't available for this template at this site", nil
		}
		if !roles.MayLaunch(site, name, flavor) {
			return nil, nil, http.StatusForbidden, notApproved, nil
		}
		// The site runs its own definition of its chart templates; a console
		// template travels in full, for the agent to check (ADR-0034).
		tpl := map[string]any{"name": t.Name, "kind": t.Kind, "image": t.Image, "title": t.Title}
		if t.Kind == "web" {
			tpl["port"] = t.Port
			if t.StripPrefix != nil {
				tpl["stripPrefix"] = *t.StripPrefix
			}
		}
		payload := map[string]any{
			"template": tpl,
			"flavor":   flavor,
			"owner":    map[string]string{"email": email},
		}
		// Sizes the site's admins set in the hub travel in full; the agent
		// checks them against its limits (ADR-0021). Every order records the
		// resources it uses, for limits and usage (ADR-0022).
		sizes, custom, err := a.Templates.SiteSizes(ctx, site, caps)
		if err != nil {
			return nil, nil, 0, "", err
		}
		var res limits.Resources
		if t.Size != nil { // a machine: its site fixed what it uses (ADR-0041)
			sizes, custom = []engineconfig.Flavor{*t.Size}, false
		}
		for _, f := range sizes {
			if f.Name == flavor {
				if custom {
					payload["size"] = f
				}
				res = limits.Resources{CPU: f.CPU, Memory: f.Memory, GPUs: f.GPU.Count}
			}
		}
		payload["resources"] = res
		// How long it may sit idle and run in all (ADR-0033); the agent
		// enforces these, or its own chart's caps if stricter.
		if a.Limits != nil {
			t, err := a.Limits.EffectiveTimeouts(ctx, site, caps.IdleCap, caps.MaxLifetimeCap)
			if err != nil {
				return nil, nil, 0, "", err
			}
			payload["timeouts"] = map[string]int64{"idleSeconds": int64(t.Idle / time.Second), "maxLifetimeSeconds": int64(t.MaxLifetime / time.Second)}
		}
		// Networks the site's admins opened in the hub, still inside what the
		// site allows; the agent re-checks them (ADR-0023).
		nets, err := a.Templates.LaunchNetworks(ctx, site, caps)
		if err != nil {
			return nil, nil, 0, "", err
		}
		if len(nets) > 0 {
			payload["networks"] = nets
		}
		admit := func(ctx context.Context) error {
			// Again, under the launch lock: an approval withdrawn since is
			// either seen here, or its stop sees this order.
			now, err := a.Access.Roles(ctx, owner)
			if err != nil {
				return err
			}
			if !now.MayLaunch(site, name, flavor) {
				return errNotApproved
			}
			if a.Limits == nil {
				return nil
			}
			return a.Limits.Admit(ctx, owner, site, caps.MaxSessionsPerUser, res)
		}
		b, err := json.Marshal(payload)
		return b, admit, 0, "", err
	}
	return nil, nil, http.StatusBadRequest, "that template isn't available at this site", nil
}

// SessionHeader carries the browser's console cookie on reads: the hub
// answers for the person signed in with it, never for someone the caller
// names (ADR-0027 §2).
const SessionHeader = "X-PP-Session"

// caller is the person signed in with the request's SessionHeader cookie,
// or "" after writing a 401.
func (a *API) caller(w http.ResponseWriter, r *http.Request) string {
	cookie := r.Header.Get(SessionHeader)
	if cookie == "" {
		problem(w, http.StatusUnauthorized, "a signed-in person's session is required ("+SessionHeader+")")
		return ""
	}
	sub, _, _, err := a.login(r.Context(), cookie)
	if err != nil || sub == "" {
		problem(w, http.StatusUnauthorized, "not signed in")
		return ""
	}
	return sub
}

func (a *API) listOrders(w http.ResponseWriter, r *http.Request) {
	owner := a.caller(w, r)
	if owner == "" {
		return
	}
	list, err := a.Orders.ListSessions(r.Context(), owner, 50)
	if err != nil {
		a.fail(w, "listWorkOrders", err)
		return
	}
	out := make([]orderView, 0, len(list))
	for _, o := range list {
		out = append(out, a.view(o))
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) getOrder(w http.ResponseWriter, r *http.Request) {
	owner := a.caller(w, r)
	if owner == "" {
		return
	}
	o, err := a.Orders.Get(r.Context(), r.PathValue("id"))
	if err == nil && o.Owner != owner {
		err = workorders.ErrNotFound // someone else's: as if it didn't exist
	}
	if errors.Is(err, workorders.ErrNotFound) {
		problem(w, http.StatusNotFound, "no such work order")
		return
	}
	if err != nil {
		a.fail(w, "getWorkOrder", err)
		return
	}
	writeJSON(w, http.StatusOK, a.view(o))
}

// usageView is one person's use and limits at one site (or across the pool).
type usageView struct {
	Sessions int           `json:"sessions"`
	CPU      string        `json:"cpu"`
	Memory   string        `json:"memory"`
	GPUs     int           `json:"gpus"`
	Limits   limits.Limits `json:"limits"`
}

func view(u limits.Usage, l limits.Limits) usageView {
	return usageView{Sessions: u.Sessions, CPU: u.CPUString(), Memory: u.MemoryString(), GPUs: u.GPUs, Limits: l}
}

// usage is one person's use against their limits, for the launch page: at
// every active site, and across the pool (ADR-0022).
func (a *API) usage(w http.ResponseWriter, r *http.Request) {
	owner := a.caller(w, r)
	if owner == "" {
		return
	}
	if a.Limits == nil {
		problem(w, http.StatusServiceUnavailable, "limits are not configured")
		return
	}
	ctx := r.Context()
	mine, err := a.Limits.Mine(ctx, owner)
	if err != nil {
		a.fail(w, "usage", err)
		return
	}
	offers, err := a.Orders.Offers(ctx)
	if err != nil {
		a.fail(w, "usage", err)
		return
	}
	out := struct {
		Pool  usageView            `json:"pool"`
		Sites map[string]usageView `json:"sites"`
	}{Pool: view(mine.Pool, mine.PoolLimit), Sites: map[string]usageView{}}
	for _, o := range offers {
		if o.State != "active" {
			continue
		}
		e, err := a.Limits.For(ctx, owner, o.Site, templates.ParseCaps(o.Offer).MaxSessionsPerUser)
		if err != nil {
			a.fail(w, "usage", err)
			return
		}
		out.Sites[o.Site] = view(mine.Sites[o.Site], e.Site)
	}
	writeJSON(w, http.StatusOK, out)
}

// favorite is one starred launch: a site's template, at a size.
type favorite struct {
	Site     string `json:"site"`
	Template string `json:"template"`
	Flavor   string `json:"flavor"`
}

// MaxFavorites caps how many launches one person may star.
const MaxFavorites = 24

// listFavorites is one person's starred launches, oldest first. The caller
// checks each is still launchable before offering it.
func (a *API) listFavorites(w http.ResponseWriter, r *http.Request) {
	owner := a.caller(w, r)
	if owner == "" {
		return
	}
	rows, err := a.Store.Pool.Query(r.Context(), `SELECT site_name, template, flavor FROM engine.favorites
		WHERE sub = $1 ORDER BY created_at, site_name, template, flavor`, owner)
	var out []favorite
	if err == nil {
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (favorite, error) {
			var f favorite
			return f, r.Scan(&f.Site, &f.Template, &f.Flavor)
		})
	}
	if err != nil {
		a.fail(w, "listFavorites", err)
		return
	}
	if out == nil {
		out = []favorite{}
	}
	writeJSON(w, http.StatusOK, out)
}

// setFavorite stars (on) or unstars a launch for the person signed in with
// the given console cookie: never for someone the caller names.
func (a *API) setFavorite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Cookie string `json:"cookie"`
		favorite
		On bool `json:"on"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || in.Cookie == "" {
		problem(w, http.StatusBadRequest, "malformed favorite")
		return
	}
	for _, v := range []string{in.Site, in.Template, in.Flavor} {
		if v == "" || len(v) > 63 {
			problem(w, http.StatusBadRequest, "site, template and flavor are required")
			return
		}
	}
	ctx := r.Context()
	sub, _, _, err := a.login(ctx, in.Cookie)
	if errors.Is(err, pgx.ErrNoRows) {
		problem(w, http.StatusUnauthorized, "not signed in")
		return
	}
	if err != nil {
		a.fail(w, "setFavorite", err)
		return
	}
	if !in.On {
		_, err = a.Store.Pool.Exec(ctx, "DELETE FROM engine.favorites WHERE sub = $1 AND site_name = $2 AND template = $3 AND flavor = $4",
			sub, in.Site, in.Template, in.Flavor)
	} else {
		var n int
		if err = a.Store.Pool.QueryRow(ctx, "SELECT count(*) FROM engine.favorites WHERE sub = $1", sub).Scan(&n); err == nil {
			if n >= MaxFavorites {
				problem(w, http.StatusConflict, fmt.Sprintf("You can star at most %d launches. Unstar one first.", MaxFavorites))
				return
			}
			_, err = a.Store.Pool.Exec(ctx, `INSERT INTO engine.favorites (sub, site_name, template, flavor, created_at)
				VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`, sub, in.Site, in.Template, in.Flavor, time.Now().UTC())
		}
	}
	if err != nil {
		a.fail(w, "setFavorite", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) fail(w http.ResponseWriter, op string, err error) {
	if a.Log != nil {
		a.Log.Error(op, "err", err)
	}
	problem(w, http.StatusInternalServerError, "Internal error")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func problem(w http.ResponseWriter, status int, title string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(api.Problem{Title: title, Status: status})
}
