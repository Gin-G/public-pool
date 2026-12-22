// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package workorders: site offers (heartbeats), intent-only work orders, and
// the routes and one-time tokens that let a work order's owner reach it
// through the hub tunnel (ADR-0016).
//
// Work orders carry intent, never pod specs: the site renders what runs from
// its own templates (threat model T-1). Payloads are opaque to the engine;
// product services define their types. Orders are signed with the hub's key
// in OpenBao when created (ADR-0023).
//
// Boundary: engine package; must never import product/... (ADR-0001).
package workorders

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Gin-G/public-pool/engine/api"
	engineconfig "github.com/Gin-G/public-pool/engine/config"
	"github.com/Gin-G/public-pool/engine/hub/store"
	"github.com/Gin-G/public-pool/engine/keys"
	"github.com/Gin-G/public-pool/engine/orderjws"
)

// Types of work orders.
const (
	TypeSession     = "session.v1"
	TypeSessionStop = "session-stop.v1"
)

// States.
const (
	StateQueued    = "queued"    // waiting for the site to pull it
	StateDelivered = "delivered" // the site has it
	StateRunning   = "running"
	StateStopped   = "stopped"
	StateFailed    = "failed"
)

// Health of a site, from its offer and heartbeat.
const (
	HealthReady       = "Ready"
	HealthDegraded    = "Degraded"
	HealthNotReady    = "NotReady"
	HealthUnreachable = "Unreachable" // no heartbeat for UnreachableAfter
	HealthUnknown     = "Unknown"     // never published an offer
)

// UnreachableAfter: three missed one-minute heartbeats.
const UnreachableAfter = 3 * time.Minute

// TokenTTL is how long a one-time session code is good for.
const TokenTTL = 60 * time.Second

// RouteSessionTTL is how long a browser stays signed in to one session host.
const RouteSessionTTL = 8 * time.Hour

var (
	// ErrNoSigner: the hub has no signing key (OpenBao) configured.
	ErrNoSigner  = errors.New("work orders can't be signed: no signing key")
	ErrNotFound  = errors.New("not found")
	ErrSiteState = errors.New("the site is not active")
	// ErrCordoned: a maintenance window has the site cordoned (ADR-0024).
	ErrCordoned = errors.New("the site isn't taking new sessions (maintenance)")
	// ErrNotReady: the site's latest preflight isn't Ready, so it runs no
	// sessions (its agent would refuse the order anyway).
	ErrNotReady   = errors.New("the site isn't taking sessions: its preflight checks are failing")
	ErrBadRequest = errors.New("bad request")
	// ErrEnded: the order's session has already ended (stopped or failed),
	// or a stop for it is already on its way. An ended session never comes
	// back: only a new launch starts one (ADR-0028 §4).
	ErrEnded = errors.New("the session has already ended")
	// ErrNotDelivered: a site reported on an order it was never handed.
	ErrNotDelivered = errors.New("the order hasn't been delivered to the site")
)

// Final reports whether an order's state can never change again.
func Final(state string) bool { return state == StateStopped || state == StateFailed }

// nextState reports whether a site may move an order from was to next:
// forward only (delivered → running → stopped/failed), never out of a final
// state, never for an order it wasn't handed. The database enforces the same
// (migration 0017).
func nextState(was, next string) error {
	switch {
	case Final(was):
		return ErrEnded
	case was == StateQueued:
		return ErrNotDelivered
	case was == StateRunning && next == StateRunning, was == StateDelivered:
		return nil
	case was == StateRunning && Final(next):
		return nil
	}
	return ErrBadRequest
}

type Service struct {
	Store *store.Store
	Now   func() time.Time
	// Signer signs every work order (ADR-0023 §3): the hub's key in OpenBao.
	// Required: without it no order can be created.
	Signer keys.Signer
	// Issuer names the hub in signed orders (engine.hub.publicURL).
	Issuer string
	// LoginIdleTimeout is the console's idle timeout: a session's browser
	// access ends when the console login behind it idles out (default 1h).
	LoginIdleTimeout time.Duration
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// CordonedSQL is an SQL condition, true while a cordon or drain maintenance
// window is in force at the site named by siteExpr, at the time in nowParam
// (ADR-0024). It doesn't wait for the hub's loop to mark the window started.
func CordonedSQL(siteExpr, nowParam string) string {
	return `EXISTS (SELECT 1 FROM engine.maintenance_windows mw WHERE mw.site_name = ` + siteExpr + `
		AND mw.action IN ('cordon', 'drain') AND mw.ended_at IS NULL AND mw.starts_at <= ` + nowParam + `
		AND (mw.ends_at IS NULL OR mw.ends_at > ` + nowParam + `))`
}

// --- offers -----------------------------------------------------------------

// offerPhase is the one field of an offer the engine reads: the site's
// preflight phase (Ready, Degraded, NotReady).
type offerPhase struct {
	Phase string `json:"phase"`
}

// PublishOffer records a site's offer and heartbeat.
func (s *Service) PublishOffer(ctx context.Context, site string, offer json.RawMessage) error {
	if len(offer) > 64<<10 || !ValidOffer(offer) {
		return ErrBadRequest
	}
	tag, err := s.Store.Pool.Exec(ctx, "UPDATE engine.sites SET offer = $2, last_seen = $3 WHERE name = $1 AND state = 'active'",
		site, offer, s.now())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrSiteState
	}
	return nil
}

// ValidOffer: an offer is a JSON object whose fields the hub and the portal
// read have the types they expect. A site can't publish one that breaks the
// launch page for everyone (ADR-0028 §6); fields nobody reads pass as they
// are.
func ValidOffer(raw json.RawMessage) bool {
	var o struct {
		Kinds      []string `json:"kinds"`
		Interfaces []struct {
			Name string `json:"name"`
		} `json:"interfaces"`
		Flavors           []engineconfig.Flavor   `json:"flavors"`
		Limits            engineconfig.SizeLimits `json:"limits"`
		AllowedRegistries []string                `json:"allowedRegistries"`
		RequireDigest     bool                    `json:"requireDigest"`
		ImagePins         []string                `json:"imagePins"`
		PinnedOnly        bool                    `json:"pinnedOnly"`
		TimeoutCaps       *struct {
			IdleSeconds        int64 `json:"idleSeconds"`
			MaxLifetimeSeconds int64 `json:"maxLifetimeSeconds"`
		} `json:"timeoutCaps"`
		MaxSessionsPerUser int `json:"maxSessionsPerUser"`
		Capacity           *struct {
			Nodes  int            `json:"nodes"`
			CPU    string         `json:"cpu"`
			Memory string         `json:"memory"`
			GPUs   map[string]int `json:"gpus"`
		} `json:"capacity"`
		HubAllowedWithin []string         `json:"hubAllowedWithin"`
		HubKeys          *api.HubKeyTrust `json:"hubKeys"`
		Phase            string           `json:"phase"`
		Problems         []struct {
			ID     string `json:"id"`
			Result string `json:"result"`
			Reason string `json:"reason"`
		} `json:"problems"`
	}
	b := bytes.TrimSpace(raw)
	return len(b) > 0 && b[0] == '{' && json.Unmarshal(b, &o) == nil
}

// SiteOffer is a site with its latest offer and health.
type SiteOffer struct {
	Site   string `json:"site"`
	State  string `json:"state"`
	Health string `json:"health"`
	// Cordoned: a maintenance window stops new sessions here (ADR-0024).
	Cordoned bool            `json:"cordoned"`
	LastSeen *time.Time      `json:"lastSeen,omitempty"`
	Offer    json.RawMessage `json:"offer,omitempty"`
}

// Offers lists active sites with their offers.
func (s *Service) Offers(ctx context.Context) ([]SiteOffer, error) {
	now := s.now()
	rows, err := s.Store.Pool.Query(ctx, "SELECT name, state, last_seen, offer, "+CordonedSQL("name", "$1")+
		" FROM engine.sites WHERE state NOT IN ('revoked', 'left') ORDER BY name", now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (SiteOffer, error) {
		var o SiteOffer
		var raw []byte
		if err := r.Scan(&o.Site, &o.State, &o.LastSeen, &raw, &o.Cordoned); err != nil {
			return o, err
		}
		if len(raw) > 0 {
			o.Offer = raw
		}
		o.Health = health(o.LastSeen, raw, now)
		return o, nil
	})
}

func health(lastSeen *time.Time, offer []byte, now time.Time) string {
	if lastSeen == nil || len(offer) == 0 {
		return HealthUnknown
	}
	if now.Sub(*lastSeen) > UnreachableAfter {
		return HealthUnreachable
	}
	var p offerPhase
	_ = json.Unmarshal(offer, &p)
	switch p.Phase {
	case HealthReady, HealthDegraded, HealthNotReady:
		return p.Phase
	}
	return HealthUnknown
}

// --- work orders ------------------------------------------------------------

// WorkOrder as the engine stores it.
type WorkOrder struct {
	ID          string          `json:"id"`
	Site        string          `json:"site"`
	Type        string          `json:"type"`
	Owner       string          `json:"owner"`
	Payload     json.RawMessage `json:"payload"`
	RouteID     string          `json:"routeId,omitempty"`
	Stops       string          `json:"stops,omitempty"`
	State       string          `json:"state"`
	Status      json.RawMessage `json:"status"`
	CreatedAt   time.Time       `json:"createdAt"`
	UpdatedAt   time.Time       `json:"updatedAt"`
	DeliveredAt *time.Time      `json:"deliveredAt,omitempty"`
	// Signed is the compact JWS the site verifies and acts on (ADR-0023).
	Signed string `json:"signed,omitempty"`
}

const orderCols = `id, site_name, type, owner_sub, payload, coalesce(route_id, ''), coalesce(stops::text, ''), state, status,
	created_at, updated_at, delivered_at, signed`

func scanOrder(r pgx.Row) (WorkOrder, error) {
	var o WorkOrder
	var payload, status []byte
	err := r.Scan(&o.ID, &o.Site, &o.Type, &o.Owner, &payload, &o.RouteID, &o.Stops, &o.State, &status,
		&o.CreatedAt, &o.UpdatedAt, &o.DeliveredAt, &o.Signed)
	o.Payload, o.Status = payload, status
	return o, err
}

// Option adds to a work order being created.
type Option func(*createOpts)

type createOpts struct {
	idToken string
	once    map[string]any
	admit   func(context.Context) error
}

// WithAdmit runs admit (the launch limits check) while holding the pool-wide
// launch lock, in the transaction that inserts the order: no other launch,
// from this hub process or another replica, is checked or inserted between
// the check and this order, so concurrent launches can't overrun a limit.
// An error from admit is returned as is and nothing is created.
func WithAdmit(admit func(context.Context) error) Option {
	return func(o *createOpts) { o.admit = admit }
}

// launchLock is the Postgres advisory lock key that serializes launches'
// limit checks (WithAdmit).
const launchLock = 0x7070_6c61_756e_6368 // "pplaunch"

// WithIDToken attaches the owner's ID token from their sign-in (launch
// orders): the site verifies it with the identity provider (ADR-0023 §3).
func WithIDToken(tok string) Option { return func(o *createOpts) { o.idToken = tok } }

// WithOnce adds fields to the payload the site gets, and to nothing else: they
// are only in the signed order, which is wiped once the site has it, never
// in the stored payload or an API answer.
func WithOnce(fields map[string]any) Option { return func(o *createOpts) { o.once = fields } }

// Create queues a signed work order for an active site. A session.v1 order
// gets a fresh route ID; a session-stop.v1 order must name the owner's
// running session.v1 order on the same site.
func (s *Service) Create(ctx context.Context, site, typ, owner string, payload json.RawMessage, stops string, opts ...Option) (WorkOrder, error) {
	var co createOpts
	for _, o := range opts {
		o(&co)
	}
	if owner == "" || !json.Valid(payload) || len(payload) > 16<<10 || len(co.idToken) > 16<<10 {
		return WorkOrder{}, ErrBadRequest
	}
	if s.Signer == nil {
		return WorkOrder{}, ErrNoSigner
	}
	var route, stopsArg any
	switch typ {
	case TypeSession:
		id, err := newRouteID()
		if err != nil {
			return WorkOrder{}, err
		}
		route = id
	case TypeSessionStop:
		target, err := s.Get(ctx, stops)
		if err != nil || target.Type != TypeSession || target.Site != site || target.Owner != owner {
			return WorkOrder{}, ErrNotFound
		}
		// Nothing to stop once it has ended, and one stop at a time: each
		// stop is a new signed order, so repeats would only fill the queue.
		if Final(target.State) {
			return WorkOrder{}, ErrEnded
		}
		var pending bool
		if err := s.Store.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM engine.work_orders
			WHERE stops = $1 AND state IN ('queued', 'delivered'))`, stops).Scan(&pending); err != nil {
			return WorkOrder{}, err
		}
		if pending {
			return WorkOrder{}, ErrEnded
		}
		stopsArg = stops
		// The hub signs nothing the caller wrote: a stop's payload names the
		// route of the session it stops, taken from that session's order
		// (as the hub's own stops do), never from the caller.
		if target.RouteID == "" {
			return WorkOrder{}, ErrNotFound
		}
		b, err := json.Marshal(map[string]string{"routeId": target.RouteID})
		if err != nil {
			return WorkOrder{}, err
		}
		payload = b
	default:
		return WorkOrder{}, ErrBadRequest
	}
	now := s.now()
	var state string
	var cordoned bool
	var offer []byte
	if err := s.Store.Pool.QueryRow(ctx, "SELECT state, offer, "+CordonedSQL("name", "$2")+" FROM engine.sites WHERE name = $1", site, now).
		Scan(&state, &offer, &cordoned); err != nil || state != "active" {
		return WorkOrder{}, ErrSiteState
	}
	// Stop orders still go to a cordoned site; new sessions don't.
	if cordoned && typ == TypeSession {
		return WorkOrder{}, ErrCordoned
	}
	// New sessions only at a site whose latest preflight is Ready.
	if typ == TypeSession {
		var p offerPhase
		if len(offer) == 0 || json.Unmarshal(offer, &p) != nil || p.Phase != HealthReady {
			return WorkOrder{}, ErrNotReady
		}
	}
	var id string
	insert := func(tx pgx.Tx) error {
		if co.admit != nil {
			// Held until this transaction ends, so the next launch's check
			// sees this order.
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(launchLock)); err != nil {
				return err
			}
			if err := co.admit(ctx); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO engine.work_orders (site_name, type, owner_sub, payload, route_id, stops, state, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, 'queued', $7, $7) RETURNING id`, site, typ, owner, payload, route, stopsArg, now).Scan(&id); err != nil {
			return err
		}
		if err := s.sign(ctx, tx, id, co.idToken, co.once, now); err != nil {
			return err
		}
		return store.Audit(ctx, tx, owner, "workorder.create", site, false, map[string]any{"workOrder": id, "type": typ})
	}
	create := func() error { return s.Store.InTx(ctx, insert) }
	var err error
	if co.admit != nil {
		err = s.Store.Launching(ctx, create)
	} else {
		err = create()
	}
	if err != nil {
		return WorkOrder{}, err
	}
	created.WithLabelValues(site, typ).Inc()
	return s.Get(ctx, id)
}

func (s *Service) Get(ctx context.Context, id string) (WorkOrder, error) {
	o, err := scanOrder(s.Store.Pool.QueryRow(ctx, "SELECT "+orderCols+" FROM engine.work_orders WHERE id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) || isBadUUID(err) {
		return o, ErrNotFound
	}
	return o, err
}

// ListSessions returns the owner's session.v1 orders, newest first. An empty
// owner is refused: there is no "everyone's" list (ADR-0027 §2).
func (s *Service) ListSessions(ctx context.Context, owner string, limit int) ([]WorkOrder, error) {
	if owner == "" {
		return nil, ErrBadRequest
	}
	rows, err := s.Store.Pool.Query(ctx, "SELECT "+orderCols+` FROM engine.work_orders
		WHERE type = 'session.v1' AND owner_sub = $1 ORDER BY created_at DESC LIMIT $2`, owner, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (WorkOrder, error) { return scanOrder(r) })
}

// maxPull bounds the orders in one answer to a site, in bytes.
const maxPull = 512 << 10

// Pull hands a site its queued orders (oldest first) and marks them
// delivered. Orders whose signature has expired (the site was away longer
// than orderjws.Lifetime) are failed instead: the site would refuse them.
func (s *Service) Pull(ctx context.Context, site string, max int) ([]WorkOrder, error) {
	var out []WorkOrder
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		now := s.now()
		if err := s.expireQueued(ctx, tx, now); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT "+orderCols+` FROM engine.work_orders
			WHERE site_name = $1 AND state = 'queued' ORDER BY created_at LIMIT $2 FOR UPDATE SKIP LOCKED`, site, max)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (WorkOrder, error) { return scanOrder(r) })
		if err != nil {
			return err
		}
		// Agents read answers up to 1 MiB: what doesn't fit waits for the next
		// pull, a few seconds later.
		size := 0
		for i := range out {
			if size += len(out[i].Signed) + len(out[i].Payload); i > 0 && size > maxPull {
				out = out[:i]
				break
			}
		}
		for i := range out {
			if _, err := tx.Exec(ctx, "UPDATE engine.work_orders SET state = 'delivered', delivered_at = $2, updated_at = $2 WHERE id = $1", out[i].ID, now); err != nil {
				return err
			}
			out[i].State, out[i].DeliveredAt = StateDelivered, &now
		}
		return nil
	})
	return out, err
}

// Status is what a site reports about one of its orders.
type Status struct {
	State   string          `json:"state"` // running, stopped, failed
	Reason  string          `json:"reason,omitempty"`
	Message string          `json:"message,omitempty"`
	Detail  json.RawMessage `json:"detail,omitempty"`
	// StripPrefix: see api.WorkOrderStatus (ADR-0018).
	StripPrefix bool `json:"stripPrefix,omitempty"`
}

// Report records a status from the site the order is addressed to. A stop
// order that completes also marks the session it stopped as stopped.
func (s *Service) Report(ctx context.Context, site, id string, st Status) error {
	switch st.State {
	case StateRunning, StateStopped, StateFailed:
	default:
		return ErrBadRequest
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	now := s.now()
	var typ, was string
	var createdAt time.Time
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var stops *string
		err := tx.QueryRow(ctx, `SELECT type, stops::text, state, created_at FROM engine.work_orders
			WHERE id = $1 AND site_name = $2 FOR UPDATE`, id, site).Scan(&typ, &stops, &was, &createdAt)
		if errors.Is(err, pgx.ErrNoRows) || isBadUUID(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := nextState(was, st.State); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE engine.work_orders SET state = $2, status = $3, updated_at = $4 WHERE id = $1`,
			id, st.State, b, now); err != nil {
			return err
		}
		if typ == TypeSessionStop && stops != nil && st.State == StateStopped {
			_, err = tx.Exec(ctx, `UPDATE engine.work_orders SET state = 'stopped', status = $2, updated_at = $3
				WHERE id = $1 AND state IN ('queued', 'delivered', 'running')`, *stops, b, now)
		}
		return err
	})
	if err != nil {
		return err
	}
	reports.WithLabelValues(site, typ, st.State).Inc()
	if typ == TypeSession && st.State == StateRunning && was != StateRunning {
		sessionStart.WithLabelValues(site).Observe(now.Sub(createdAt).Seconds())
	}
	return nil
}

// StopAll ends owner's live sessions at site (every site if site is ""),
// because their access went away (ADR-0017): sessions the site hasn't picked
// up yet are marked stopped, the others get a stop order, and browser
// sessions and unspent tokens for them are dropped at once, so the proxy
// refuses them before the site has even stopped the pod. Returns how many
// sessions it ended. actor is who caused it (audit).
func (s *Service) StopAll(ctx context.Context, actor, owner, site, reason string) (int, error) {
	if owner == "" {
		return 0, ErrBadRequest
	}
	return s.stop(ctx, actor, owner, site, "AccessRevoked", reason, nil)
}

// StopUnapproved ends owner's live sessions at site whose template and size
// allowed refuses (their approvals there were narrowed, ADR-0037), the same
// way StopAll does.
func (s *Service) StopUnapproved(ctx context.Context, actor, owner, site, reason string, allowed func(template, size string) bool) (int, error) {
	if owner == "" || site == "" || allowed == nil {
		return 0, ErrBadRequest
	}
	return s.stop(ctx, actor, owner, site, "AccessRevoked", reason, allowed)
}

// StopSite ends everyone's live sessions at site, the same way StopAll does
// (a maintenance window that drains the site, ADR-0024). code is the reason
// sessions show (e.g. "Maintenance").
func (s *Service) StopSite(ctx context.Context, actor, site, code, reason string) (int, error) {
	if site == "" {
		return 0, ErrBadRequest
	}
	return s.stop(ctx, actor, "", site, code, reason, nil)
}

// LiveAt counts the sessions at site that haven't ended (queued, delivered or running).
func (s *Service) LiveAt(ctx context.Context, site string) (int, error) {
	var n int
	err := s.Store.Pool.QueryRow(ctx, `SELECT count(*) FROM engine.work_orders
		WHERE type = 'session.v1' AND site_name = $1 AND state IN ('queued', 'delivered', 'running')`, site).Scan(&n)
	return n, err
}

// stop ends live sessions of owner ("" = everyone) at site ("" = every
// site), except those keep (if any) accepts.
//
// It takes the launch lock, so a launch checked before access went away is
// either seen here or refused by its own check under the lock.
func (s *Service) stop(ctx context.Context, actor, owner, site, code, reason string, keep func(template, size string) bool) (n int, err error) {
	err = s.Store.Launching(ctx, func() error {
		n, err = s.stopLocked(ctx, actor, owner, site, code, reason, keep)
		return err
	})
	return n, err
}

func (s *Service) stopLocked(ctx context.Context, actor, owner, site, code, reason string, keep func(template, size string) bool) (int, error) {
	now := s.now()
	status, _ := json.Marshal(Status{State: StateStopped, Reason: code, Message: reason})
	n := 0
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(launchLock)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, site_name, owner_sub, state, route_id,
			coalesce(payload->'template'->>'name', ''), coalesce(payload->>'flavor', '') FROM engine.work_orders
			WHERE type = 'session.v1' AND ($1 = '' OR owner_sub = $1) AND ($2 = '' OR site_name = $2)
			  AND state IN ('queued', 'delivered', 'running') FOR UPDATE`, owner, site)
		if err != nil {
			return err
		}
		type live struct{ id, site, owner, state, route, template, size string }
		all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (live, error) {
			var l live
			return l, r.Scan(&l.id, &l.site, &l.owner, &l.state, &l.route, &l.template, &l.size)
		})
		if err != nil {
			return err
		}
		for _, l := range all {
			if keep != nil && keep(l.template, l.size) {
				continue
			}
			if l.state == StateQueued {
				if _, err := tx.Exec(ctx, `UPDATE engine.work_orders SET state = 'stopped', status = $2, updated_at = $3 WHERE id = $1`, l.id, status, now); err != nil {
					return err
				}
			} else {
				var stopID string
				err := tx.QueryRow(ctx, `INSERT INTO engine.work_orders (site_name, type, owner_sub, payload, stops, state, created_at, updated_at)
				SELECT $1, 'session-stop.v1', $2, jsonb_build_object('routeId', $3::text), $4, 'queued', $5, $5
				WHERE NOT EXISTS (SELECT 1 FROM engine.work_orders WHERE stops = $4 AND state <> 'failed') RETURNING id`,
					l.site, l.owner, l.route, l.id, now).Scan(&stopID)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				if stopID != "" {
					if s.Signer == nil {
						return ErrNoSigner
					}
					if err := s.sign(ctx, tx, stopID, "", nil, now); err != nil {
						return err
					}
				}
			}
			if _, err := tx.Exec(ctx, "DELETE FROM engine.route_sessions WHERE route_id = $1", l.route); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "DELETE FROM engine.session_tokens WHERE route_id = $1", l.route); err != nil {
				return err
			}
			n++
		}
		if n == 0 {
			return nil
		}
		return store.Audit(ctx, tx, actor, "sessions.stop-all", site, false, map[string]any{"owner": owner, "count": n, "reason": reason, "code": code})
	})
	return n, err
}

// sign signs order id (as stored, in tx, plus the once fields) and stores the
// JWS with it.
func (s *Service) sign(ctx context.Context, tx pgx.Tx, id, idToken string, once map[string]any, now time.Time) error {
	o, err := scanOrder(tx.QueryRow(ctx, "SELECT "+orderCols+" FROM engine.work_orders WHERE id = $1", id))
	if err != nil {
		return err
	}
	k, err := s.signingKey(ctx, tx, o.Site)
	if err != nil {
		return err
	}
	if len(once) > 0 {
		p := map[string]any{}
		if err := json.Unmarshal(o.Payload, &p); err != nil {
			return err
		}
		maps.Copy(p, once)
		if o.Payload, err = json.Marshal(p); err != nil {
			return err
		}
	}
	jws, err := orderjws.SignWith(ctx, s.Signer, k, orderjws.Claims{
		Issuer: s.Issuer, Audience: o.Site, ID: o.ID, Type: o.Type, Owner: o.Owner,
		RouteID: o.RouteID, Stops: o.Stops, Payload: o.Payload, IDToken: idToken,
	}, now)
	if err != nil {
		return fmt.Errorf("signing work order: %w", err)
	}
	_, err = tx.Exec(ctx, "UPDATE engine.work_orders SET signed = $2 WHERE id = $1", id, jws)
	return err
}

// signingKey is the key version to sign site's orders with: the newest one
// the site reports trusting (ADR-0031). A new version waits out its
// announcement window at each site, measured from when that site first saw
// it, so the hub keeps signing with the version before until the site
// accepts the new one; a site that was offline for a while catches up on its
// own schedule. A site that doesn't report its trust (an older agent) gets
// the current version.
func (s *Service) signingKey(ctx context.Context, tx pgx.Tx, site string) (keys.Key, error) {
	ks, err := s.Signer.Keys(ctx)
	if err != nil {
		return keys.Key{}, err
	}
	if len(ks) == 0 {
		return keys.Key{}, ErrNoSigner
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "SELECT offer FROM engine.sites WHERE name = $1", site).Scan(&raw); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return keys.Key{}, err
	}
	var o struct {
		HubKeys *api.HubKeyTrust `json:"hubKeys"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &o) != nil || o.HubKeys == nil {
		return ks[len(ks)-1], nil
	}
	for i := len(ks) - 1; i >= 0; i-- {
		if slices.Contains(o.HubKeys.Trusted, ks[i].Kid) {
			return ks[i], nil
		}
	}
	// It trusts none of them: sign with the current one; the site refuses
	// it and its admins see why (it must join again).
	return ks[len(ks)-1], nil
}

// --- routes and session access ----------------------------------------------

// Route is what the hub needs to serve a session host.
type Route struct {
	ID, Site, Owner, OrderID, State string
	// StripPrefix: the session wants requests without /s/<route> (ADR-0018).
	StripPrefix bool
}

// RouteByID finds the session.v1 order behind a route.
func (s *Service) RouteByID(ctx context.Context, routeID string) (Route, error) {
	var r Route
	err := s.Store.Pool.QueryRow(ctx, `SELECT route_id, site_name, owner_sub, id, state, coalesce((status->>'stripPrefix')::boolean, false)
		FROM engine.work_orders WHERE route_id = $1`, routeID).
		Scan(&r.ID, &r.Site, &r.Owner, &r.OrderID, &r.State, &r.StripPrefix)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// IssueCode gives the route's owner a one-time code for its session host
// (ADR-0023 §1). The console calls it for the signed-in person only:
// webSession is the hash of their console login, stateHash the hash of the
// state the session proxy set in their browser. The code is good once, for
// TokenTTL, and only together with that state.
func (s *Service) IssueCode(ctx context.Context, routeID, owner string, webSession, stateHash []byte) (string, error) {
	r, err := s.RouteByID(ctx, routeID)
	if err != nil {
		return "", err
	}
	if r.Owner != owner || len(webSession) == 0 || len(stateHash) == 0 {
		return "", ErrNotFound
	}
	tok, err := randomToken()
	if err != nil {
		return "", err
	}
	_, err = s.Store.Pool.Exec(ctx, `INSERT INTO engine.session_tokens (token_hash, route_id, owner_sub, expires_at, state_hash, web_session)
		VALUES ($1, $2, $3, $4, $5, $6)`, hash(tok), routeID, owner, s.now().Add(TokenTTL), stateHash, webSession)
	return tok, err
}

// ExchangeCode spends a code for routeID, presented with the state from the
// same browser, and returns a browser session ID for the route (the cookie
// value). The browser session lasts as long as the console login it came
// from, and RouteSessionTTL at most.
func (s *Service) ExchangeCode(ctx context.Context, routeID, code, state string) (string, error) {
	if code == "" || state == "" {
		return "", ErrNotFound
	}
	id, err := randomToken()
	if err != nil {
		return "", err
	}
	now := s.now()
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var owner string
		var web []byte
		err := tx.QueryRow(ctx, `UPDATE engine.session_tokens SET used_at = $3
			WHERE token_hash = $1 AND route_id = $2 AND used_at IS NULL AND expires_at > $3 AND state_hash = $4
			RETURNING owner_sub, web_session`,
			hash(code), routeID, now, hash(state)).Scan(&owner, &web)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO engine.route_sessions (id_hash, route_id, owner_sub, expires_at, web_session) VALUES ($1, $2, $3, $4, $5)",
			hash(id), routeID, owner, now.Add(RouteSessionTTL), web)
		return err
	})
	return id, err
}

// HashState is how session-proxy states are stored and compared.
func HashState(state string) []byte { return hash(state) }

// CheckRouteSession reports whether cookie is a live browser session for
// routeID, held by the route's current owner, whose console login is still
// live (not signed out, expired, or idle). Using a session counts as activity
// on that login.
func (s *Service) CheckRouteSession(ctx context.Context, routeID, cookie string) (bool, error) {
	return s.RecheckRouteSession(ctx, routeID, cookie, true)
}

// RecheckRouteSession is CheckRouteSession for a connection that is already
// open (a WebSocket, a stream): the hub asks again every few seconds, and
// closes it once the answer is no (signed out, the login idled out or
// expired, the person suspended, the session stopped). active says whether
// the browser sent anything over it since the last check: only then does it
// count as using the console login, so an open tab nobody touches lets the
// login idle out as it would without it.
func (s *Service) RecheckRouteSession(ctx context.Context, routeID, cookie string, active bool) (bool, error) {
	now := s.now()
	idle := s.LoginIdleTimeout
	if idle == 0 {
		idle = time.Hour
	}
	var web []byte
	var lastSeen time.Time
	err := s.Store.Pool.QueryRow(ctx, `SELECT ws.id_hash, ws.last_seen FROM engine.route_sessions rs
		JOIN engine.work_orders w ON w.route_id = rs.route_id AND w.owner_sub = rs.owner_sub
		JOIN engine.web_sessions ws ON ws.id_hash = rs.web_session AND ws.sub = rs.owner_sub
		WHERE rs.id_hash = $1 AND rs.route_id = $2 AND rs.expires_at > $3 AND ws.expires_at > $3 AND ws.last_seen > $4`,
		hash(cookie), routeID, now, now.Add(-idle)).Scan(&web, &lastSeen)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if active && now.Sub(lastSeen) > time.Minute {
		_, _ = s.Store.Pool.Exec(ctx, "UPDATE engine.web_sessions SET last_seen = $2 WHERE id_hash = $1 AND last_seen < $2", web, now)
	}
	return true, nil
}

// Sweep deletes spent and expired tokens and browser sessions, and fails
// orders no site picked up in time at any site (so their signed copy, with
// the owner's ID token, is wiped; ADR-0027).
func (s *Service) Sweep(ctx context.Context) error {
	now := s.now()
	if err := s.expireQueued(ctx, s.Store.Pool, now); err != nil {
		return err
	}
	if _, err := s.Store.Pool.Exec(ctx, "DELETE FROM engine.session_tokens WHERE expires_at < $1", now.Add(-time.Hour)); err != nil {
		return err
	}
	_, err := s.Store.Pool.Exec(ctx, "DELETE FROM engine.route_sessions WHERE expires_at < $1", now)
	return err
}

// --- helpers ----------------------------------------------------------------

// expireQueued fails every order still queued after its signature expired.
// Leaving 'queued' wipes its signed copy (migration 0015).
func (s *Service) expireQueued(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, now time.Time) error {
	expired, _ := json.Marshal(Status{State: StateFailed, Reason: "Expired", Message: "the site didn't pick it up in time; launch again"})
	_, err := db.Exec(ctx, `UPDATE engine.work_orders SET state = 'failed', status = $2, updated_at = $1
		WHERE state = 'queued' AND created_at < $3`, now, expired, now.Add(-orderjws.Lifetime))
	return err
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// newRouteID: 16 lowercase base32 characters (80 bits), a valid DNS label part.
func newRouteID() (string, error) {
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return strings.ToLower(b32.EncodeToString(b)), nil
}

// ValidRouteID reports whether s could be a route ID.
func ValidRouteID(s string) bool {
	if len(s) != 16 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '2' && c <= '7') {
			return false
		}
	}
	return true
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return strings.ToLower(b32.EncodeToString(b)), nil
}

func hash(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}

func isBadUUID(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "22P02"
}
