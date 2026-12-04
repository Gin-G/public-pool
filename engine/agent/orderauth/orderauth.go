// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package orderauth is the site's check of every work order before anything
// runs (ADR-0023 §3):
//
//   - signed by a hub key this site trusts (pinned at enrollment, extended
//     only through endorsed rotations), addressed to this site, unexpired,
//     and not seen before;
//   - for orders that act for a person (launches), carrying that person's ID
//     token, which the site verifies itself with the identity provider: the
//     issuer is one the site trusts, the signature checks against the
//     issuer's published keys, the audience is the hub's client, it hasn't
//     expired, and its subject is the order's owner.
//
// Anything else is dropped. The agent then acts on the signed claims only.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package orderauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/keys"
	"github.com/Gin-G/public-pool-src/engine/orderjws"
)

// ErrReplay: the order was already accepted once. Skip it silently.
var ErrReplay = errors.New("work order already seen")

// ErrUnknownKey: signed by a key not (yet) trusted; refresh the hub's keys.
var ErrUnknownKey = keys.ErrUnknownKey

// Policy is the site's own say over who may launch here
// (engine.site.policy, ADR-0026). It applies to orders of UserTypes only.
type Policy struct {
	// Allow: if non-empty, only these subjects may launch.
	Allow []string
	// Deny: these subjects may never launch.
	Deny []string
	// RequiredClaims must be in the owner's verified ID token, non-empty.
	RequiredClaims []string
	// RequiredClaimValues: for each claim, the verified ID token's value (a
	// string, or one of a list of strings) must be one of these, e.g.
	// {"isMemberOf": ["CO:COU:pool-users"]}. An entitlement the identity
	// provider asserts and the site checks itself, so the hub can't widen
	// who may launch here (ADR-0030).
	RequiredClaimValues map[string][]string
}

// PolicyError: a valid order the site's policy refuses. Reason is a code fit
// for the order's status (UserNotAllowed, MissingClaim, NotEntitled).
type PolicyError struct{ Reason, Message string }

func (e *PolicyError) Error() string { return e.Message }

// Verifier checks work orders for one site.
type Verifier struct {
	Site string
	// UserTypes are order types that act for a person and must carry their
	// ID token (e.g. session.v1). Other types need the hub's signature only.
	UserTypes []string
	Login     *LoginVerifier
	Policy    Policy
	Now       func() time.Time

	mu   sync.Mutex
	seen map[string]time.Time // order ID → when it stops mattering
}

func (v *Verifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

// Verify checks o against trusted hub keys and returns the order as signed.
func (v *Verifier) Verify(ctx context.Context, o api.WorkOrder, trusted []keys.Key) (api.WorkOrder, error) {
	if o.Signed == "" {
		return api.WorkOrder{}, errors.New("unsigned work order")
	}
	now := v.now()
	c, err := orderjws.Verify(o.Signed, trusted, v.Site, now)
	if err != nil {
		return api.WorkOrder{}, err
	}
	if c.ID != o.ID {
		return api.WorkOrder{}, errors.New("the signed order doesn't match the one delivered")
	}
	var claims map[string]string
	if slices.Contains(v.UserTypes, c.Type) {
		if v.Login == nil {
			return api.WorkOrder{}, errors.New("this site can't check sign-ins (engine.site.trust.oidc is not set)")
		}
		login, err := v.Login.Verify(ctx, c.IDToken, c.Owner)
		if err != nil {
			return api.WorkOrder{}, fmt.Errorf("the owner's sign-in: %w", err)
		}
		if claims, err = v.Policy.check(c.Owner, login); err != nil {
			return api.WorkOrder{}, err
		}
	}
	if !v.remember(c.ID, time.Unix(c.Expiry, 0).Add(orderjws.Skew), now) {
		return api.WorkOrder{}, ErrReplay
	}
	return api.WorkOrder{ID: c.ID, Site: c.Audience, Type: c.Type, Owner: c.Owner, Payload: c.Payload,
		RouteID: c.RouteID, Stops: c.Stops, State: o.State, Signed: o.Signed, Claims: claims}, nil
}

// check applies the site's user lists to the owner, and returns the claims
// the site requires from their verified sign-in.
func (p Policy) check(owner string, login *Login) (map[string]string, error) {
	if slices.Contains(p.Deny, owner) {
		return nil, &PolicyError{"UserNotAllowed", "this site doesn't accept sessions for this person (engine.site.policy.denyUsers)"}
	}
	if len(p.Allow) > 0 && !slices.Contains(p.Allow, owner) {
		return nil, &PolicyError{"UserNotAllowed", "this site accepts sessions only for the people it lists (engine.site.policy.allowUsers)"}
	}
	var out map[string]string
	for _, name := range p.RequiredClaims {
		v := login.Claims[name]
		if v == "" {
			return nil, &PolicyError{"MissingClaim", fmt.Sprintf("this site needs the %q claim from the identity provider, and this sign-in has none (engine.site.policy.requiredClaims)", name)}
		}
		if out == nil {
			out = map[string]string{}
		}
		out[name] = v
	}
	names := make([]string, 0, len(p.RequiredClaimValues))
	for name := range p.RequiredClaimValues {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		ok := false
		for _, have := range login.Values[name] {
			if slices.Contains(p.RequiredClaimValues[name], have) {
				ok = true
				break
			}
		}
		if !ok {
			return nil, &PolicyError{"NotEntitled", fmt.Sprintf("this site needs the identity provider to say %q is one of the values it lists, and this sign-in doesn't (engine.site.policy.requiredClaimValues)", name)}
		}
	}
	return out, nil
}

// remember records id until until; false if it was already there.
func (v *Verifier) remember(id string, until, now time.Time) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.seen == nil {
		v.seen = map[string]time.Time{}
	}
	for k, t := range v.seen {
		if now.After(t) {
			delete(v.seen, k)
		}
	}
	if _, ok := v.seen[id]; ok {
		return false
	}
	v.seen[id] = until
	return true
}

// --- sign-ins ---------------------------------------------------------------------

// LoginVerifier checks ID tokens from the identity providers a site trusts
// (engine.site.trust.oidc).
type LoginVerifier struct {
	// Issuers the site accepts sign-ins from (exact issuer URLs).
	Issuers []string
	// Audiences: the hub's OIDC client ID(s). The token must name one.
	Audiences []string
	// MaxLoginAge, if set, bounds how long ago the person authenticated
	// (auth_time) for a launch to be accepted.
	MaxLoginAge time.Duration
	HTTP        *http.Client
	Now         func() time.Time

	mu        sync.Mutex
	verifiers map[string]*oidc.IDTokenVerifier
}

// Login is a verified sign-in: its issuer, and its claims as strings
// (strings as they are, booleans and numbers formatted; others left out).
// Values holds each claim that is a string or a list of strings, as a list,
// for RequiredClaimValues.
type Login struct {
	Issuer string
	Claims map[string]string
	Values map[string][]string
}

// Verify checks raw is a valid ID token for sub.
func (l *LoginVerifier) Verify(ctx context.Context, raw, sub string) (*Login, error) {
	if raw == "" {
		return nil, errors.New("the order carries no sign-in")
	}
	iss, err := unverifiedIssuer(raw)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(l.Issuers, iss) {
		return nil, fmt.Errorf("signed in with %q, which this site doesn't trust", iss)
	}
	ver, err := l.verifier(ctx, iss)
	if err != nil {
		return nil, err
	}
	idt, err := ver.Verify(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("the identity provider's token didn't verify: %w", err)
	}
	ok := false
	for _, a := range idt.Audience {
		if slices.Contains(l.Audiences, a) {
			ok = true
		}
	}
	if !ok {
		return nil, errors.New("the sign-in wasn't for this pool's hub")
	}
	if idt.Subject != sub {
		return nil, errors.New("the sign-in is someone else's")
	}
	if l.MaxLoginAge > 0 {
		var c struct {
			AuthTime int64 `json:"auth_time"`
		}
		_ = idt.Claims(&c)
		at := idt.IssuedAt
		if c.AuthTime > 0 {
			at = time.Unix(c.AuthTime, 0)
		}
		if l.now().Sub(at) > l.MaxLoginAge {
			return nil, fmt.Errorf("the sign-in is older than this site allows (%s)", l.MaxLoginAge)
		}
	}
	var all map[string]any
	_ = idt.Claims(&all)
	login := &Login{Issuer: iss, Claims: map[string]string{}, Values: map[string][]string{}}
	for k, v := range all {
		switch x := v.(type) {
		case string:
			login.Claims[k] = x
			login.Values[k] = []string{x}
		case bool, float64:
			login.Claims[k] = fmt.Sprint(x)
		case []any:
			for _, e := range x {
				if s, ok := e.(string); ok {
					login.Values[k] = append(login.Values[k], s)
				}
			}
		}
	}
	return login, nil
}

func (l *LoginVerifier) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// verifier discovers iss once (outbound HTTPS to the identity provider) and
// keeps its key set, which go-oidc refreshes when keys rotate.
func (l *LoginVerifier) verifier(ctx context.Context, iss string) (*oidc.IDTokenVerifier, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if v, ok := l.verifiers[iss]; ok {
		return v, nil
	}
	hc := l.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	// The provider's key set outlives this call; it must not use ctx.
	p, err := oidc.NewProvider(oidc.ClientContext(context.WithoutCancel(ctx), hc), iss)
	if err != nil {
		return nil, fmt.Errorf("reaching the identity provider %s: %w", iss, err)
	}
	cfg := &oidc.Config{SkipClientIDCheck: true, SupportedSigningAlgs: []string{"RS256", "ES256", "EdDSA", "PS256"}}
	if l.Now != nil {
		cfg.Now = l.Now
	}
	v := p.Verifier(cfg)
	if l.verifiers == nil {
		l.verifiers = map[string]*oidc.IDTokenVerifier{}
	}
	l.verifiers[iss] = v
	return v, nil
}

// unverifiedIssuer reads iss from a JWT without checking it, only to pick
// which trusted issuer's keys to verify it with.
func unverifiedIssuer(raw string) (string, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", errors.New("the sign-in token is malformed")
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", errors.New("the sign-in token is malformed")
	}
	var c struct {
		Iss string `json:"iss"`
	}
	if json.Unmarshal(b, &c) != nil || c.Iss == "" {
		return "", errors.New("the sign-in token names no issuer")
	}
	return c.Iss, nil
}
