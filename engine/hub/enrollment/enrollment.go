// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package enrollment: hosting requests, person-bound invitations, device
// codes, join requests, and explicit operator approval (ADR-0014, ADR-0002,
// install/docs/site-enrollment.md).
//
// Invariants this package enforces:
//   - A join request exists only when a signed-in person confirms a cluster's
//     device code against an unused, unexpired, unrevoked invitation that
//     belongs to them, for that exact site name.
//   - Every join request is pending until an operator approves it. There is
//     no code path that approves anything else, and no setting that turns
//     approval off. Approving a hosting request only issues an invitation.
//   - A device code is not a credential: it only lets the invited person
//     bind one public key to their invitation. Only a hash is stored.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package enrollment

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/hub/store"
	"github.com/Gin-G/public-pool-src/engine/proof"
)

const (
	// MaxInvitationTTL is the hard cap from ADR-0012; values can only shorten it.
	MaxInvitationTTL = 7 * 24 * time.Hour
	// DeviceCodeTTL is how long a cluster's code can be confirmed (ADR-0014).
	DeviceCodeTTL = 10 * time.Minute
	// DevicePollInterval is the polling interval given to agents, in seconds.
	DevicePollInterval = 5
	// Per person (ADR-0027 §4): a site admin typically connects one cluster.
	// MaxPendingHostingRequests and MaxPendingJoins waiting for an operator
	// at once, and MaxRequestsPerDay of each kind in any 24 hours.
	MaxPendingHostingRequests = 2
	MaxPendingJoins           = 2
	MaxRequestsPerDay         = 5
	// CredentialPickup: how long after its first pickup an approved join
	// still hands the site credential to its key (a retry after a crash).
	CredentialPickup = time.Hour
	// MaxLiveCodesPerNet caps unconfirmed codes per source network (an IPv4
	// address or an IPv6 /56), so one network can't fill the hub-wide cap.
	MaxLiveCodesPerNet = 3
	// maxLiveDeviceCodes caps unconfirmed codes hub-wide, so anonymous
	// callers can't fill the table.
	maxLiveDeviceCodes = 10000
)

var (
	// ErrNotFound is the only answer a caller without a valid proof or code
	// gets, whatever the reason (ADR-0012 public surface rule 2).
	ErrNotFound   = errors.New("not found")
	ErrNotPending = errors.New("this request is no longer pending")
	ErrExpired    = errors.New("this join request expired with its invitation; issue a new invitation")
	ErrSiteExists = errors.New("a site with this name is already enrolled; revoke it first")
	ErrBusy       = errors.New("too many clusters are waiting for codes right now; try again later")
	// ErrBusyHere: this source network already has MaxLiveCodesPerNet open codes.
	ErrBusyHere    = errors.New("too many clusters from this network are waiting for codes; use the newest code, or wait for the others to expire")
	ErrBadRequest  = errors.New("bad request")
	codeAlphabet   = []byte("BCDFGHJKLMNPQRSTVWXZ") // RFC 8628 §6.1: no vowels, no look-alikes
	codeLength     = 8
	errNoSuchOwner = ValidationError{"no one has signed in with that subject; invite by email instead, or ask them to sign in to the hub once"}
)

// ValidationError is a bad input, safe to show to the person who made it.
type ValidationError struct{ Msg string }

func (e ValidationError) Error() string { return e.Msg }

type Service struct {
	Store *store.Store
	// MaxSiteName: with one sessions host per site (ADR-0029), the longest
	// name whose host is still a DNS label. 0: no limit beyond a label.
	MaxSiteName int
	// DefaultTTL is engine.hub.enrollment.invitationTTL.
	DefaultTTL time.Duration
	// VerificationURI is the console page where people enter device codes.
	VerificationURI string
	// RecoveryKeyFingerprint is handed to agents with their code (ADR-0012).
	RecoveryKeyFingerprint string
	// LocalSite is set for role hub+site: the hub's own cluster (ADR-0015).
	LocalSite *LocalSite
	Now       func() time.Time
	// HubKeys are the hub's work-order signing keys, handed to a site with
	// its credential so it can pin them (ADR-0023 §3).
	HubKeys func(ctx context.Context) ([]jose.JSONWebKey, error)
}

// KeyOverlap is how long a site's previous key keeps working after a rotation.
const KeyOverlap = 10 * time.Minute

// RotateSiteKey replaces site's key with next. The caller has verified the
// request was signed by the site's current key (oldThumb) and by next.
func (s *Service) RotateSiteKey(ctx context.Context, site, oldThumb string, next jose.JSONWebKey) error {
	nextThumb, err := proof.Thumbprint(next)
	if err != nil {
		return ErrBadRequest
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	now := s.now()
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE engine.sites SET thumbprint = $3, public_jwk = $4, previous_thumbprint = $2, previous_until = $5
			WHERE name = $1 AND state = 'active' AND thumbprint = $2`, site, oldThumb, nextThumb, raw, now.Add(KeyOverlap))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return store.Audit(ctx, tx, "site:"+site, "site.key-rotate", site, false, map[string]any{"from": oldThumb, "to": nextThumb})
	})
}

// LocalSite is how the hub recognizes its own cluster's agent: the agent
// writes its key fingerprint and site name to a Secret that the hub mounts
// read-only at Dir (files "thumbprint" and "site").
type LocalSite struct {
	Name string
	Dir  string
}

// ErrLocalNotReady: the local-site Secret isn't visible to the hub yet (the
// kubelet syncs Secret volumes within about a minute). The agent retries.
var ErrLocalNotReady = errors.New("the hub can't see this cluster's local-site Secret yet; retry shortly")

func (l *LocalSite) read() (site, thumbprint string, err error) {
	t, err := os.ReadFile(filepath.Join(l.Dir, "thumbprint"))
	if err != nil {
		return "", "", err
	}
	n, err := os.ReadFile(filepath.Join(l.Dir, "site"))
	if err != nil {
		return "", "", err
	}
	return strings.TrimSpace(string(n)), strings.TrimSpace(string(t)), nil
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// --- people -----------------------------------------------------------------

// Person is someone who signed in to the console.
type Person struct {
	Sub, Email, Name string
	EmailVerified    bool
}

// Display is what the console shows for a person.
// whoSQL resolves a column holding a person's OIDC subject (decided_by,
// created_by, approved_by) to their email, else their name, else the subject:
// the same order as display. Operators see who acted, not an opaque subject.
func whoSQL(col string) string {
	return `coalesce((SELECT coalesce(nullif(w.email, ''), nullif(w.name, '')) FROM engine.people w WHERE w.sub = ` + col + `), ` + col + `)`
}

func display(sub string, email, name *string) string {
	switch {
	case email != nil && *email != "":
		return *email
	case name != nil && *name != "":
		return *name
	}
	return sub
}

// SignedIn records a sign-in. With a verified email, it also claims
// invitations an operator addressed to that email before the person had
// ever signed in.
func (s *Service) SignedIn(ctx context.Context, p Person) error {
	now := s.now()
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO engine.people (sub, email, email_verified, name, first_seen, last_seen)
			VALUES ($1, $2, $3, $4, $5, $5)
			ON CONFLICT (sub) DO UPDATE SET email = $2, email_verified = $3, name = $4, last_seen = $5`,
			p.Sub, truncate(p.Email, 320), p.EmailVerified, truncate(p.Name, 200), now); err != nil {
			return err
		}
		if !p.EmailVerified || p.Email == "" {
			return nil
		}
		rows, err := tx.Query(ctx, `UPDATE engine.invitations SET owner_sub = $1
			WHERE owner_sub IS NULL AND owner_email <> '' AND lower(owner_email) = lower($2)
			  AND used_at IS NULL AND revoked_at IS NULL AND expires_at > $3
			RETURNING id, site_name`, p.Sub, p.Email, now)
		if err != nil {
			return err
		}
		type claim struct{ id, site string }
		claims, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (claim, error) {
			var c claim
			return c, r.Scan(&c.id, &c.site)
		})
		if err != nil {
			return err
		}
		for _, c := range claims {
			if err := store.Audit(ctx, tx, p.Sub, "invitation.claim", c.site, false, map[string]any{"invitation": c.id, "email": p.Email}); err != nil {
				return err
			}
		}
		return nil
	})
}

// MaySignIn is the console's "invited" sign-in rule: pool operators; anyone
// while the hub has no operators yet (so the first can read their subject);
// members, site admins and site users (ADR-0017); access or an open
// invitation waiting for them, by subject or (when the identity provider
// verified it) by email; and people whose confirmed cluster is waiting for
// approval. Suspended people never may (Suspended, under "open" too).
func (s *Service) MaySignIn(ctx context.Context, sub, email string, emailVerified bool) (bool, error) {
	var ok bool
	err := s.Store.Pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM engine.people WHERE sub = $1 AND suspended_at IS NOT NULL) AND (
		EXISTS (SELECT 1 FROM engine.operators WHERE sub = $1)
		OR NOT EXISTS (SELECT 1 FROM engine.operators)
		OR EXISTS (SELECT 1 FROM engine.members WHERE sub = $1)
		OR EXISTS (SELECT 1 FROM engine.site_contacts WHERE sub = $1)
		OR EXISTS (SELECT 1 FROM engine.site_users WHERE sub = $1)
		OR EXISTS (SELECT 1 FROM engine.invitations
			WHERE used_at IS NULL AND revoked_at IS NULL AND expires_at > $4
			  AND (owner_sub = $1 OR ($3 AND $2 <> '' AND owner_sub IS NULL AND lower(owner_email) = lower($2))))
		OR ($3 AND $2 <> '' AND EXISTS (SELECT 1 FROM engine.pending_access WHERE expires_at > $4 AND lower(email) = lower($2)))
		OR EXISTS (SELECT 1 FROM engine.enrollments WHERE confirmed_by = $1 AND state = 'pending'))`,
		sub, email, emailVerified, s.now()).Scan(&ok)
	return ok, err
}

// Suspended reports whether an operator suspended this person (ADR-0017).
func (s *Service) Suspended(ctx context.Context, sub string) (bool, error) {
	var ok bool
	err := s.Store.Pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM engine.people WHERE sub = $1 AND suspended_at IS NOT NULL)", sub).Scan(&ok)
	return ok, err
}

// RecordSites lists the sites whose sessions host should be in DNS
// (ADR-0029 §6): active and suspended ones; a site that left or was revoked
// loses its record.
func (s *Service) RecordSites(ctx context.Context) ([]string, error) {
	rows, err := s.Store.Pool.Query(ctx, "SELECT name FROM engine.sites WHERE state IN ('active', 'suspended') ORDER BY name")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// GetInvitation returns one invitation (operators).
func (s *Service) GetInvitation(ctx context.Context, id string) (Invitation, error) {
	inv, err := scanInvitation(s.Store.Pool.QueryRow(ctx, `SELECT `+invitationCols+invitationFrom+`WHERE i.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) || isBadUUID(err) {
		return inv, ErrNotFound
	}
	return inv, err
}

// --- hosting requests -------------------------------------------------------

type HostingRequest struct {
	ID, Sub, Requester, SiteName, Organization, Note, State string
	RequestedAt                                             time.Time
	DecidedAt                                               *time.Time
	DecidedBy                                               *string
	DecisionNote                                            string
}

var hostingCols = `h.id, h.sub, h.site_name, h.organization, h.note, h.state, h.requested_at, h.decided_at, ` + whoSQL("h.decided_by") + `, h.decision_note, p.email, p.name`

func scanHosting(r pgx.Row) (HostingRequest, error) {
	var h HostingRequest
	var email, name *string
	err := r.Scan(&h.ID, &h.Sub, &h.SiteName, &h.Organization, &h.Note, &h.State, &h.RequestedAt, &h.DecidedAt, &h.DecidedBy, &h.DecisionNote, &email, &name)
	h.Requester = display(h.Sub, email, name)
	return h, err
}

// CreateHostingRequest: any signed-in person asks to host a site. It does
// nothing until an operator approves it, and approval only issues an invitation.
func (s *Service) CreateHostingRequest(ctx context.Context, sub, site, org, note string) (HostingRequest, error) {
	site = strings.TrimSpace(site)
	if err := s.checkSiteName(site); err != nil {
		return HostingRequest{}, err
	}
	if len(org) > 200 || len(note) > 1000 {
		return HostingRequest{}, ValidationError{"organization is limited to 200 characters and the note to 1000"}
	}
	var id string
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var n, today int
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state = 'pending'), count(*) FILTER (WHERE requested_at > $2)
			FROM engine.hosting_requests WHERE sub = $1`, sub, s.now().Add(-24*time.Hour)).Scan(&n, &today); err != nil {
			return err
		}
		if n >= MaxPendingHostingRequests {
			return ValidationError{fmt.Sprintf("you already have %d requests waiting for the pool operator", n)}
		}
		if today >= MaxRequestsPerDay {
			return ValidationError{fmt.Sprintf("you've asked to host %d sites in the last day; ask the pool operator if you need more", today)}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO engine.hosting_requests (sub, site_name, organization, note, state, requested_at)
			VALUES ($1, $2, $3, $4, 'pending', $5) RETURNING id`, sub, site, strings.TrimSpace(org), strings.TrimSpace(note), s.now()).Scan(&id); err != nil {
			return err
		}
		return store.Audit(ctx, tx, sub, "hosting.request", site, false, map[string]any{"hostingRequest": id})
	})
	if err != nil {
		return HostingRequest{}, err
	}
	return scanHosting(s.Store.Pool.QueryRow(ctx, `SELECT `+hostingCols+` FROM engine.hosting_requests h
		LEFT JOIN engine.people p ON p.sub = h.sub WHERE h.id = $1`, id))
}

// ListHostingRequests for operators (sub == "") or for one person.
func (s *Service) ListHostingRequests(ctx context.Context, sub string, limit int) ([]HostingRequest, error) {
	rows, err := s.Store.Pool.Query(ctx, `SELECT `+hostingCols+` FROM engine.hosting_requests h
		LEFT JOIN engine.people p ON p.sub = h.sub WHERE $1 = '' OR h.sub = $1
		ORDER BY (h.state = 'pending') DESC, h.requested_at DESC LIMIT $2`, sub, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (HostingRequest, error) { return scanHosting(r) })
}

// DecideHostingRequest approves (issuing an invitation to the requester) or
// declines a hosting request.
func (s *Service) DecideHostingRequest(ctx context.Context, actor, id string, approve bool, ttl time.Duration, note string) (*Invitation, error) {
	var inv *Invitation
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var sub, site, state string
		err := tx.QueryRow(ctx, "SELECT sub, site_name, state FROM engine.hosting_requests WHERE id = $1 FOR UPDATE", id).Scan(&sub, &site, &state)
		if errors.Is(err, pgx.ErrNoRows) || isBadUUID(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if state != "pending" {
			return ErrNotPending
		}
		newState := "declined"
		if approve {
			newState = "approved"
			i, err := s.insertInvitation(ctx, tx, actor, site, sub, "", ttl, note, id)
			if err != nil {
				return err
			}
			inv = &i
		}
		if _, err := tx.Exec(ctx, `UPDATE engine.hosting_requests SET state = $2, decided_at = $3, decided_by = $4, decision_note = $5 WHERE id = $1`,
			id, newState, s.now(), actor, truncate(note, 500)); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "hosting."+newState, site, false, map[string]any{"hostingRequest": id, "requester": sub})
	})
	return inv, err
}

// --- invitations ------------------------------------------------------------

// Invitation as operators and its owner see it.
type Invitation struct {
	ID           string
	SiteName     string
	Note         string
	CreatedBy    string
	CreatedAt    time.Time
	ExpiresAt    time.Time
	UsedAt       *time.Time
	RevokedAt    *time.Time
	EnrollmentID *string
	OwnerSub     *string
	OwnerEmail   string
	// Owner is the owner's email or name, or the invited email until claimed.
	Owner string
}

// State is unused, used, expired, or revoked (openapi Invitation.state).
func (i Invitation) State(now time.Time) string {
	switch {
	case i.RevokedAt != nil:
		return "revoked"
	case i.UsedAt != nil:
		return "used"
	case now.After(i.ExpiresAt):
		return "expired"
	}
	return "unused"
}

// Claimed reports whether the invited person has signed in.
func (i Invitation) Claimed() bool { return i.OwnerSub != nil }

var invitationCols = `i.id, i.site_name, i.note, ` + whoSQL("i.created_by") + `, i.created_at, i.expires_at, i.used_at, i.revoked_at, e.id::text,
	i.owner_sub, i.owner_email, p.email, p.name`

const invitationFrom = ` FROM engine.invitations i LEFT JOIN engine.enrollments e ON e.invitation_id = i.id
	LEFT JOIN engine.people p ON p.sub = i.owner_sub `

func scanInvitation(r pgx.Row) (Invitation, error) {
	var i Invitation
	var email, name *string
	err := r.Scan(&i.ID, &i.SiteName, &i.Note, &i.CreatedBy, &i.CreatedAt, &i.ExpiresAt, &i.UsedAt, &i.RevokedAt, &i.EnrollmentID,
		&i.OwnerSub, &i.OwnerEmail, &email, &name)
	if i.OwnerSub != nil {
		i.Owner = display(*i.OwnerSub, email, name)
	} else {
		i.Owner = i.OwnerEmail
	}
	return i, err
}

var siteNameError = ValidationError{"site name must be a DNS label: lowercase letters, digits and '-', 1-63 characters, starting and ending with a letter or digit"}

// CreateInvitation invites one person to join one site. owner is an email
// address (claimed when that person signs in with it verified, or matched to
// someone who already has) or the subject of someone who has signed in.
func (s *Service) CreateInvitation(ctx context.Context, actor, site, owner string, ttl time.Duration, note string) (Invitation, error) {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return Invitation{}, ValidationError{"say who the invitation is for: their email address, or their subject if they have signed in"}
	}
	var inv Invitation
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var sub, email string
		if strings.Contains(owner, "@") {
			if len(owner) > 320 {
				return ValidationError{"email address is too long"}
			}
			email = owner
			err := tx.QueryRow(ctx, "SELECT sub FROM engine.people WHERE email_verified AND lower(email) = lower($1) ORDER BY last_seen DESC LIMIT 1", owner).Scan(&sub)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		} else {
			err := tx.QueryRow(ctx, "SELECT sub FROM engine.people WHERE sub = $1", owner).Scan(&sub)
			if errors.Is(err, pgx.ErrNoRows) {
				return errNoSuchOwner
			}
			if err != nil {
				return err
			}
		}
		var err error
		inv, err = s.insertInvitation(ctx, tx, actor, site, sub, email, ttl, note, "")
		return err
	})
	return inv, err
}

func (s *Service) insertInvitation(ctx context.Context, tx pgx.Tx, actor, site, ownerSub, ownerEmail string, ttl time.Duration, note, hostingID string) (Invitation, error) {
	site = strings.TrimSpace(site)
	if err := s.checkSiteName(site); err != nil {
		return Invitation{}, err
	}
	if ttl == 0 {
		ttl = s.DefaultTTL
	}
	if ttl < time.Minute || ttl > MaxInvitationTTL {
		return Invitation{}, ValidationError{fmt.Sprintf("lifetime must be between 1m and %s", MaxInvitationTTL)}
	}
	if len(note) > 500 {
		return Invitation{}, ValidationError{"note is limited to 500 characters"}
	}
	now := s.now()
	var subArg, hostingArg any
	if ownerSub != "" {
		subArg = ownerSub
	}
	if hostingID != "" {
		hostingArg = hostingID
	}
	var id string
	if err := tx.QueryRow(ctx, `INSERT INTO engine.invitations (site_name, note, created_by, created_at, expires_at, owner_sub, owner_email, hosting_request_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id`, site, note, actor, now, now.Add(ttl), subArg, ownerEmail, hostingArg).Scan(&id); err != nil {
		return Invitation{}, err
	}
	if err := store.Audit(ctx, tx, actor, "invitation.create", site, false, map[string]any{
		"invitation": id, "expiresAt": now.Add(ttl), "ownerSub": ownerSub, "ownerEmail": ownerEmail,
	}); err != nil {
		return Invitation{}, err
	}
	return scanInvitation(tx.QueryRow(ctx, `SELECT `+invitationCols+invitationFrom+`WHERE i.id = $1`, id))
}

func (s *Service) RevokeInvitation(ctx context.Context, actor, id string) error {
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var site string
		err := tx.QueryRow(ctx, `UPDATE engine.invitations SET revoked_at = $2, revoked_by = $3
			WHERE id = $1 AND revoked_at IS NULL AND used_at IS NULL RETURNING site_name`, id, s.now(), actor).Scan(&site)
		if errors.Is(err, pgx.ErrNoRows) || isBadUUID(err) {
			return ValidationError{"only an unused invitation can be revoked"}
		}
		if err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "invitation.revoke", site, false, map[string]any{"invitation": id})
	})
}

// ListInvitations for operators (ownerSub == "") or one person's own.
func (s *Service) ListInvitations(ctx context.Context, ownerSub string, limit int) ([]Invitation, error) {
	rows, err := s.Store.Pool.Query(ctx, `SELECT `+invitationCols+invitationFrom+`
		WHERE $1 = '' OR i.owner_sub = $1 ORDER BY i.created_at DESC LIMIT $2`, ownerSub, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Invitation, error) { return scanInvitation(r) })
}

// --- device codes (agent side) ----------------------------------------------

// SourceNet is the network a request came from, for per-source limits: the
// IPv4 address itself, or the IPv6 /56 (what one site, or one home or
// cloud customer, usually holds). "" for an unparseable source.
func SourceNet(ip string) string {
	a, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		if ap, err2 := netip.ParseAddrPort(strings.TrimSpace(ip)); err2 == nil {
			a = ap.Addr()
		} else {
			return ""
		}
	}
	a = a.Unmap()
	if a.Is4() {
		return a.String() + "/32"
	}
	p, _ := a.Prefix(56)
	return p.String()
}

// StartDevice issues a code for a cluster. The caller has verified a proof
// signed by req.PublicKey, whose fingerprint is thumbprint. Any earlier code
// still open for the same key is closed, so each key has at most one.
func (s *Service) StartDevice(ctx context.Context, req api.DeviceEnrollmentRequest, thumbprint, source string) (api.DeviceEnrollment, error) {
	if !api.ValidSiteName(req.SiteName) {
		return api.DeviceEnrollment{}, ValidationError{"siteName must be a DNS label"}
	}
	pub, err := json.Marshal(req.PublicKey)
	if err != nil {
		return api.DeviceEnrollment{}, ValidationError{"publicKey is not a valid JWK"}
	}
	var pf []byte
	if req.PreflightSummary != nil {
		if pf, err = json.Marshal(req.PreflightSummary); err != nil {
			return api.DeviceEnrollment{}, err
		}
	}
	now := s.now()
	net := SourceNet(source)
	out := api.DeviceEnrollment{State: api.DeviceWaiting, VerificationURI: s.VerificationURI, ExpiresAt: now.Add(DeviceCodeTTL),
		Interval: DevicePollInterval, RecoveryKeyFingerprint: s.RecoveryKeyFingerprint}
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var live, mine int
		if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE source_net = $2 AND thumbprint <> $3)
			FROM engine.device_enrollments WHERE confirmed_at IS NULL AND expires_at > $1`, now, net, thumbprint).Scan(&live, &mine); err != nil {
			return err
		}
		if mine >= MaxLiveCodesPerNet {
			return ErrBusyHere
		}
		// A join is one-shot (ADR-0027 §5): a key that is a site's, or whose
		// join is waiting or done, can't start another. A restarted agent
		// resumes its own join by ID; to join again, reinstall (a new key).
		var used bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM engine.sites WHERE state NOT IN ('revoked', 'left')
				AND (thumbprint = $1 OR previous_thumbprint = $1))
			OR EXISTS (SELECT 1 FROM engine.enrollments WHERE thumbprint = $1 AND state IN ('pending', 'approved'))`, thumbprint).Scan(&used); err != nil {
			return err
		}
		if used {
			return ValidationError{"this cluster's key has already joined or is waiting for approval; it can't start another join (reinstall the agent to join again)"}
		}
		if live >= maxLiveDeviceCodes {
			return ErrBusy
		}
		if _, err := tx.Exec(ctx, `UPDATE engine.device_enrollments SET expires_at = $2
			WHERE thumbprint = $1 AND confirmed_at IS NULL AND expires_at > $2`, thumbprint, now); err != nil {
			return err
		}
		for attempt := 0; ; attempt++ {
			code, err := newUserCode()
			if err != nil {
				return err
			}
			// A savepoint, so a (very unlikely) code collision can be retried.
			err = pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
				return sp.QueryRow(ctx, `INSERT INTO engine.device_enrollments (code_hash, site_name, public_jwk, thumbprint, agent_version,
					kubernetes_version, cluster_id, preflight, source, created_at, expires_at, source_net)
					VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING id`,
					hashCode(code), req.SiteName, pub, thumbprint, truncate(req.AgentVersion, 64), truncate(req.KubernetesVersion, 64),
					truncate(req.ClusterID, 64), pf, source, now, out.ExpiresAt, net).Scan(&out.ID)
			})
			if err == nil {
				out.UserCode = FormatCode(code)
				return nil
			}
			var pg *pgconn.PgError
			if attempt > 3 || !errors.As(err, &pg) || pg.Code != "23505" {
				return err
			}
		}
	})
	return out, err
}

// DeviceStatus is getDeviceEnrollment for the agent that holds the key.
// Anyone else gets ErrNotFound.
func (s *Service) DeviceStatus(ctx context.Context, id, thumbprint string) (api.DeviceEnrollment, error) {
	var thumb string
	var expires time.Time
	var enrollmentID *string
	err := s.Store.Pool.QueryRow(ctx, "SELECT thumbprint, expires_at, enrollment_id::text FROM engine.device_enrollments WHERE id = $1", id).
		Scan(&thumb, &expires, &enrollmentID)
	if errors.Is(err, pgx.ErrNoRows) || isBadUUID(err) {
		return api.DeviceEnrollment{}, ErrNotFound
	}
	if err != nil {
		return api.DeviceEnrollment{}, err
	}
	if subtle.ConstantTimeCompare([]byte(thumb), []byte(thumbprint)) != 1 {
		return api.DeviceEnrollment{}, ErrNotFound
	}
	out := api.DeviceEnrollment{ID: id, State: api.DeviceWaiting, VerificationURI: s.VerificationURI, ExpiresAt: expires,
		Interval: DevicePollInterval, RecoveryKeyFingerprint: s.RecoveryKeyFingerprint}
	switch {
	case enrollmentID != nil:
		e, err := s.Status(ctx, *enrollmentID, thumbprint)
		if err != nil {
			return out, err
		}
		out.State, out.Enrollment = api.DeviceConfirmed, &e
	case s.now().After(expires):
		out.State = api.DeviceExpired
	}
	return out, nil
}

// --- device codes (person side) ---------------------------------------------

// Device is a cluster waiting for its code to be confirmed, as the person
// entering the code sees it.
type Device struct {
	ID, SiteName, Thumbprint, AgentVersion, KubernetesVersion, ClusterID, Source string
	Preflight                                                                    *api.PreflightSummary
	CreatedAt, ExpiresAt                                                         time.Time
}

// LookupDevice finds the live (unconfirmed, unexpired) device for code, and
// the invitations of sub that could confirm it.
func (s *Service) LookupDevice(ctx context.Context, sub, code string) (Device, []Invitation, error) {
	norm, ok := NormalizeCode(code)
	if !ok {
		return Device{}, nil, ErrNotFound
	}
	var d Device
	var pf []byte
	err := s.Store.Pool.QueryRow(ctx, `SELECT id, site_name, thumbprint, agent_version, kubernetes_version, cluster_id, source, preflight, created_at, expires_at
		FROM engine.device_enrollments WHERE code_hash = $1 AND confirmed_at IS NULL AND expires_at > $2`, hashCode(norm), s.now()).
		Scan(&d.ID, &d.SiteName, &d.Thumbprint, &d.AgentVersion, &d.KubernetesVersion, &d.ClusterID, &d.Source, &pf, &d.CreatedAt, &d.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Device{}, nil, ErrNotFound
	}
	if err != nil {
		return Device{}, nil, err
	}
	d.Preflight = parsePreflight(pf)
	rows, err := s.Store.Pool.Query(ctx, `SELECT `+invitationCols+invitationFrom+`
		WHERE i.owner_sub = $1 AND i.site_name = $2 AND i.used_at IS NULL AND i.revoked_at IS NULL AND i.expires_at > $3
		ORDER BY i.created_at`, sub, d.SiteName, s.now())
	if err != nil {
		return d, nil, err
	}
	invs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Invitation, error) { return scanInvitation(r) })
	return d, invs, err
}

// ConfirmDevice binds the cluster behind code to sub's invitation, creating a
// pending join request for the operator. This is the only way a join request
// is created.
func (s *Service) ConfirmDevice(ctx context.Context, sub, code, invitationID string) (Request, error) {
	norm, ok := NormalizeCode(code)
	if !ok {
		return Request{}, ErrNotFound
	}
	now := s.now()
	var id string
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		// Per person (ADR-0027 §4): a few join requests waiting at once, and
		// a few a day. Checked before the code, so the answer never says
		// whether a code is live (ADR-0028 §6).
		var pending, today int
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state = 'pending'), count(*) FILTER (WHERE confirmed_at > $2)
			FROM engine.enrollments WHERE confirmed_by = $1`, sub, now.Add(-24*time.Hour)).Scan(&pending, &today); err != nil {
			return err
		}
		if pending >= MaxPendingJoins {
			return ValidationError{fmt.Sprintf("you already have %d clusters waiting for the pool operator's approval", pending)}
		}
		if today >= MaxRequestsPerDay {
			return ValidationError{fmt.Sprintf("you've confirmed %d clusters in the last day; ask the pool operator if you need more", today)}
		}
		var devID, site, thumb, agentVer, kubeVer, clusterID, source string
		var pub, pf []byte
		err := tx.QueryRow(ctx, `SELECT id, site_name, thumbprint, public_jwk, agent_version, kubernetes_version, cluster_id, source, preflight
			FROM engine.device_enrollments WHERE code_hash = $1 AND confirmed_at IS NULL AND expires_at > $2 FOR UPDATE`, hashCode(norm), now).
			Scan(&devID, &site, &thumb, &pub, &agentVer, &kubeVer, &clusterID, &source, &pf)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		var invSite string
		err = tx.QueryRow(ctx, `SELECT site_name FROM engine.invitations
			WHERE id = $1 AND owner_sub = $2 AND used_at IS NULL AND revoked_at IS NULL AND expires_at > $3 FOR UPDATE`, invitationID, sub, now).Scan(&invSite)
		// A code paired with the wrong invitation gets the same answer as a
		// wrong code: it must never reveal another cluster's site name, or
		// that its code is live (ADR-0028 §6).
		if errors.Is(err, pgx.ErrNoRows) || isBadUUID(err) || (err == nil && invSite != site) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE engine.invitations SET used_at = $2 WHERE id = $1", invitationID, now); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO engine.enrollments (invitation_id, site_name, public_jwk, thumbprint, state, agent_version, preflight,
			requested_at, confirmed_by, confirmed_at, kubernetes_version, cluster_id, source)
			VALUES ($1, $2, $3, $4, 'pending', $5, $6, $7, $8, $7, $9, $10, $11) RETURNING id`,
			invitationID, site, pub, thumb, agentVer, pf, now, sub, kubeVer, clusterID, source).Scan(&id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE engine.device_enrollments SET confirmed_at = $2, confirmed_by = $3, enrollment_id = $4 WHERE id = $1",
			devID, now, sub, id); err != nil {
			return err
		}
		return store.Audit(ctx, tx, sub, "enrollment.confirm", site, false, map[string]any{
			"enrollment": id, "invitation": invitationID, "fingerprint": thumb, "clusterId": clusterID, "source": source,
		})
	})
	if err != nil {
		return Request{}, err
	}
	return s.GetRequest(ctx, id)
}

// --- the hub's own cluster (ADR-0015) ----------------------------------------

// RequestLocal creates (or returns) the join request of the hub's own cluster.
// The caller verified a DPoP proof signed by req.PublicKey (thumbprint). It is
// accepted only when this hub has a local site, the site name matches, and the
// fingerprint matches the one in the mounted local-site Secret; anything else
// is ErrNotFound. No invitation is needed; an operator still approves.
func (s *Service) RequestLocal(ctx context.Context, req api.DeviceEnrollmentRequest, thumbprint, source string) (Request, error) {
	if s.LocalSite == nil || req.SiteName != s.LocalSite.Name {
		return Request{}, ErrNotFound
	}
	site, want, err := s.LocalSite.read()
	if err != nil {
		return Request{}, ErrLocalNotReady
	}
	if site != s.LocalSite.Name || subtle.ConstantTimeCompare([]byte(want), []byte(thumbprint)) != 1 {
		if want != thumbprint {
			// The Secret may still hold an older key's fingerprint; the kubelet
			// catches up within about a minute.
			return Request{}, ErrLocalNotReady
		}
		return Request{}, ErrNotFound
	}
	pub, err := json.Marshal(req.PublicKey)
	if err != nil {
		return Request{}, ErrNotFound
	}
	var pf []byte
	if req.PreflightSummary != nil {
		if pf, err = json.Marshal(req.PreflightSummary); err != nil {
			return Request{}, err
		}
	}
	var id string
	err = s.Store.InTx(ctx, func(tx pgx.Tx) error {
		// One request per key: a retry (or a restarted agent) gets the same one
		// back. A pending one that expired unanswered is renewed.
		var state string
		var requested time.Time
		err := tx.QueryRow(ctx, "SELECT id, state, requested_at FROM engine.enrollments WHERE local AND thumbprint = $1 FOR UPDATE",
			thumbprint).Scan(&id, &state, &requested)
		if err == nil {
			if state == api.StatePending && s.now().After(requested.Add(LocalRequestTTL)) {
				_, err = tx.Exec(ctx, "UPDATE engine.enrollments SET requested_at = $2 WHERE id = $1", id, s.now())
			}
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO engine.enrollments (site_name, public_jwk, thumbprint, state, agent_version, preflight,
			requested_at, kubernetes_version, cluster_id, source, local)
			VALUES ($1, $2, $3, 'pending', $4, $5, $6, $7, $8, $9, true) RETURNING id`,
			req.SiteName, pub, thumbprint, truncate(req.AgentVersion, 64), pf, s.now(),
			truncate(req.KubernetesVersion, 64), truncate(req.ClusterID, 64), source).Scan(&id); err != nil {
			return err
		}
		return store.Audit(ctx, tx, "site:"+req.SiteName, "enrollment.request-local", req.SiteName, false, map[string]any{
			"enrollment": id, "fingerprint": thumbprint, "clusterId": req.ClusterID, "source": source,
		})
	})
	if err != nil {
		return Request{}, err
	}
	return s.GetRequest(ctx, id)
}

// --- join requests ----------------------------------------------------------

// Request is a join request as operators see it.
type Request struct {
	ID                string
	SiteName          string
	State             string // pending, approved, rejected, expired
	Thumbprint        string
	AgentVersion      string
	KubernetesVersion string
	ClusterID         string
	Source            string
	Preflight         *api.PreflightSummary
	RequestedAt       time.Time
	ExpiresAt         time.Time
	DecidedAt         *time.Time
	DecidedBy         *string
	Note              string
	InvitationID      *string
	ConfirmedBySub    *string
	// ConfirmedBy is who confirmed the cluster (email or name).
	ConfirmedBy string
	// Local: the hub's own cluster (role hub+site), which joins without an
	// invitation and still needs approval (ADR-0015).
	Local bool
}

// LocalRequestTTL is how long the hub's own join request stays pending.
const LocalRequestTTL = MaxInvitationTTL

// requestExpiry is when a join request expires: with its invitation, or
// LocalRequestTTL after the hub's own cluster asked.
const requestExpiry = `coalesce(i.expires_at, e.requested_at + interval '7 days')`

var requestCols = `e.id, e.site_name, e.state, e.thumbprint, e.agent_version, e.kubernetes_version, e.cluster_id, e.source,
	e.preflight, e.requested_at, ` + requestExpiry + `, e.decided_at, ` + whoSQL("e.decided_by") + `, e.decision_note, e.invitation_id, e.confirmed_by, p.email, p.name, e.local`

const requestFrom = ` FROM engine.enrollments e LEFT JOIN engine.invitations i ON i.id = e.invitation_id
	LEFT JOIN engine.people p ON p.sub = e.confirmed_by `

func scanRequest(r pgx.Row, now time.Time) (Request, error) {
	var q Request
	var pf []byte
	var email, name *string
	err := r.Scan(&q.ID, &q.SiteName, &q.State, &q.Thumbprint, &q.AgentVersion, &q.KubernetesVersion, &q.ClusterID, &q.Source,
		&pf, &q.RequestedAt, &q.ExpiresAt, &q.DecidedAt, &q.DecidedBy, &q.Note, &q.InvitationID, &q.ConfirmedBySub, &email, &name, &q.Local)
	if err != nil {
		return q, err
	}
	if q.ConfirmedBySub != nil {
		q.ConfirmedBy = display(*q.ConfirmedBySub, email, name)
	}
	q.Preflight = parsePreflight(pf)
	if q.State == api.StatePending && now.After(q.ExpiresAt) {
		q.State = api.StateExpired
	}
	return q, nil
}

func (s *Service) ListRequests(ctx context.Context, limit int) ([]Request, error) {
	rows, err := s.Store.Pool.Query(ctx, `SELECT `+requestCols+requestFrom+` ORDER BY e.requested_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	now := s.now()
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Request, error) { return scanRequest(r, now) })
}

// ListMyRequests returns the join requests sub confirmed.
func (s *Service) ListMyRequests(ctx context.Context, sub string, limit int) ([]Request, error) {
	rows, err := s.Store.Pool.Query(ctx, `SELECT `+requestCols+requestFrom+` WHERE e.confirmed_by = $1 ORDER BY e.requested_at DESC LIMIT $2`, sub, limit)
	if err != nil {
		return nil, err
	}
	now := s.now()
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Request, error) { return scanRequest(r, now) })
}

func (s *Service) GetRequest(ctx context.Context, id string) (Request, error) {
	q, err := scanRequest(s.Store.Pool.QueryRow(ctx, `SELECT `+requestCols+requestFrom+` WHERE e.id = $1`, id), s.now())
	if errors.Is(err, pgx.ErrNoRows) || isBadUUID(err) {
		return q, ErrNotFound
	}
	return q, err
}

// Status is getEnrollmentStatus for the agent that holds the registered key.
// Anyone else gets ErrNotFound.
func (s *Service) Status(ctx context.Context, id, thumbprint string) (api.Enrollment, error) {
	q, err := s.GetRequest(ctx, id)
	if err != nil {
		return api.Enrollment{}, err
	}
	if subtle.ConstantTimeCompare([]byte(q.Thumbprint), []byte(thumbprint)) != 1 {
		return api.Enrollment{}, ErrNotFound
	}
	out := api.Enrollment{ID: q.ID, SiteName: q.SiteName, State: q.State, PublicKeyFingerprint: q.Thumbprint,
		RequestedAt: q.RequestedAt, DecidedAt: q.DecidedAt}
	if q.State == api.StateApproved {
		// The credential is handed over once (ADR-0027 §5): to the key that
		// joined, while it is still the site's key, within CredentialPickup
		// of the first pickup. After that the join is spent.
		var siteID string
		err := s.Store.Pool.QueryRow(ctx, `SELECT s.id FROM engine.sites s JOIN engine.enrollments e ON e.id = s.enrollment_id
			WHERE s.enrollment_id = $1 AND s.state NOT IN ('revoked', 'left') AND s.thumbprint = e.thumbprint
			AND (e.delivered_at IS NULL OR e.delivered_at > $2)`, id, s.now().Add(-CredentialPickup)).Scan(&siteID)
		if err == nil {
			out.Credential = &api.SiteCredential{SiteID: siteID}
			if s.HubKeys != nil {
				if out.Credential.HubKeys, err = s.HubKeys(ctx); err != nil {
					return out, err
				}
			}
			_, _ = s.Store.Pool.Exec(ctx, "UPDATE engine.enrollments SET delivered_at = $2 WHERE id = $1 AND delivered_at IS NULL", id, s.now())
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return out, err
		}
	}
	return out, nil
}

// Approve is the only way a site joins. The person who confirmed the cluster
// becomes the site's first contact.
func (s *Service) Approve(ctx context.Context, actor, id, note string) (Request, error) {
	now := s.now()
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var site, state, thumb string
		var pub []byte
		var expires time.Time
		var confirmedBy *string
		var local bool
		err := tx.QueryRow(ctx, `SELECT e.site_name, e.state, e.thumbprint, e.public_jwk, `+requestExpiry+`, e.confirmed_by, e.local
			FROM engine.enrollments e LEFT JOIN engine.invitations i ON i.id = e.invitation_id
			WHERE e.id = $1 FOR UPDATE OF e`, id).Scan(&site, &state, &thumb, &pub, &expires, &confirmedBy, &local)
		if errors.Is(err, pgx.ErrNoRows) || isBadUUID(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if state != api.StatePending {
			return ErrNotPending
		}
		if now.After(expires) {
			return ErrExpired
		}
		var existing string
		err = tx.QueryRow(ctx, "SELECT state FROM engine.sites WHERE name = $1 FOR UPDATE", site).Scan(&existing)
		switch {
		case err == nil && existing != "revoked" && existing != "left":
			return ErrSiteExists
		case err == nil:
			_, err = tx.Exec(ctx, `UPDATE engine.sites SET id = gen_random_uuid(), state = 'active', thumbprint = $2, public_jwk = $3,
				enrollment_id = $4, enrolled_at = $5, approved_by = $6, left_at = NULL, left_by = NULL WHERE name = $1`, site, thumb, pub, id, now, actor)
		case errors.Is(err, pgx.ErrNoRows):
			_, err = tx.Exec(ctx, `INSERT INTO engine.sites (name, state, thumbprint, public_jwk, enrollment_id, enrolled_at, approved_by)
				VALUES ($1, 'active', $2, $3, $4, $5, $6)`, site, thumb, pub, id, now, actor)
		}
		if err != nil {
			return err
		}
		// The person who confirmed the cluster is its first contact; for the
		// hub's own cluster (nobody confirmed it), the approving operator is.
		contact := actor
		if confirmedBy != nil {
			contact = *confirmedBy
		}
		if _, err := tx.Exec(ctx, `INSERT INTO engine.site_contacts (site_name, sub, added_at, added_by)
			SELECT $1, $2, $3, $4 WHERE EXISTS (SELECT 1 FROM engine.people WHERE sub = $2)
			ON CONFLICT DO NOTHING`, site, contact, now, actor); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE engine.enrollments SET state = 'approved', decided_at = $2, decided_by = $3, decision_note = $4
			WHERE id = $1`, id, now, actor, truncate(note, 500)); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "site.approve", site, false, map[string]any{"enrollment": id, "fingerprint": thumb, "local": local})
	})
	if err != nil {
		return Request{}, err
	}
	return s.GetRequest(ctx, id)
}

func (s *Service) Reject(ctx context.Context, actor, id, note string) error {
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var site string
		err := tx.QueryRow(ctx, `UPDATE engine.enrollments SET state = 'rejected', decided_at = $2, decided_by = $3, decision_note = $4
			WHERE id = $1 AND state = 'pending' RETURNING site_name`, id, s.now(), actor, truncate(note, 500)).Scan(&site)
		if errors.Is(err, pgx.ErrNoRows) || isBadUUID(err) {
			return ErrNotPending
		}
		if err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "site.reject", site, false, map[string]any{"enrollment": id})
	})
}

// --- sites ------------------------------------------------------------------

// Site as operators and its contacts see it.
type Site struct {
	Name       string
	ID         string
	State      string
	Thumbprint string
	EnrolledAt time.Time
	ApprovedBy string // email, else name, else subject (whoSQL)
	Contacts   []string
}

// ListSites for operators (contactSub == "") or the sites one person is a contact for.
func (s *Service) ListSites(ctx context.Context, contactSub string) ([]Site, error) {
	rows, err := s.Store.Pool.Query(ctx, `SELECT s.name, s.id, s.state, s.thumbprint, s.enrolled_at, `+whoSQL("s.approved_by")+`,
		coalesce(array_agg(coalesce(nullif(p.email, ''), nullif(p.name, ''), c.sub) ORDER BY c.added_at) FILTER (WHERE c.sub IS NOT NULL), '{}')
		FROM engine.sites s LEFT JOIN engine.site_contacts c ON c.site_name = s.name LEFT JOIN engine.people p ON p.sub = c.sub
		WHERE $1 = '' OR EXISTS (SELECT 1 FROM engine.site_contacts m WHERE m.site_name = s.name AND m.sub = $1)
		GROUP BY s.name ORDER BY s.name`, contactSub)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Site, error) {
		var x Site
		err := r.Scan(&x.Name, &x.ID, &x.State, &x.Thumbprint, &x.EnrolledAt, &x.ApprovedBy, &x.Contacts)
		return x, err
	})
}

// --- helpers ----------------------------------------------------------------

// PublicKeyThumbprint validates an agent-supplied public key and returns its fingerprint.
func PublicKeyThumbprint(jwk jose.JSONWebKey) (string, error) {
	if !jwk.IsPublic() || !jwk.Valid() {
		return "", errors.New("publicKey must be a valid public JWK")
	}
	return proof.Thumbprint(jwk)
}

func newUserCode() (string, error) {
	b := make([]byte, codeLength)
	max := big.NewInt(int64(len(codeAlphabet)))
	for i := range b {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b[i] = codeAlphabet[n.Int64()]
	}
	return string(b), nil
}

// NormalizeCode accepts what a person might type ("wdjb-mjht", "WDJB MJHT")
// and returns the 8 code letters, or false if it can't be a code.
func NormalizeCode(code string) (string, bool) {
	var b strings.Builder
	for _, r := range strings.ToUpper(code) {
		switch {
		case r == '-' || r == ' ':
			continue
		case r < 128 && strings.IndexByte(string(codeAlphabet), byte(r)) >= 0:
			b.WriteRune(r)
		default:
			return "", false
		}
	}
	if b.Len() != codeLength {
		return "", false
	}
	return b.String(), true
}

// FormatCode shows a normalized code as XXXX-XXXX.
func FormatCode(code string) string {
	if len(code) != codeLength {
		return code
	}
	return code[:4] + "-" + code[4:]
}

func hashCode(code string) []byte {
	h := sha256.Sum256([]byte("rp-device-code:" + code))
	return h[:]
}

func parsePreflight(pf []byte) *api.PreflightSummary {
	if len(pf) == 0 {
		return nil
	}
	var p api.PreflightSummary
	if err := json.Unmarshal(pf, &p); err != nil {
		return nil
	}
	return &p
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func isBadUUID(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "22P02" // invalid_text_representation
}

// checkSiteName: a DNS label that, with one sessions host per site, still
// fits in its host (ADR-0029).
func (s *Service) checkSiteName(site string) error {
	if !api.ValidSiteName(site) {
		return siteNameError
	}
	if s.MaxSiteName > 0 && len(site) > s.MaxSiteName {
		return ValidationError{fmt.Sprintf("The site name can be at most %d characters: its sessions are served at a host named after it.", s.MaxSiteName)}
	}
	return nil
}
