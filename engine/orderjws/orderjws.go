// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package orderjws is the signed form of a work order (ADR-0023 §3): a
// compact JWS by the hub's signing key (in OpenBao), addressed to one site,
// valid for Lifetime, used once. The agent acts on the signed claims only.
//
// It also carries the hub's key set to agents: each new key version is
// endorsed by the version before it, so an agent extends the trust it pinned
// at enrollment and never takes an unsigned key.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package orderjws

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/Gin-G/public-pool-src/engine/keys"
)

const (
	// Typ is the JWS typ of a work order.
	Typ = "rp-workorder+jwt"
	// KeyTyp is the JWS typ of a hub key endorsement.
	KeyTyp = "rp-hub-key+jwt"
	// Lifetime of a signed order: the site must pick it up within this.
	Lifetime = 5 * time.Minute
	// Skew allowed between the hub's and the site's clocks.
	Skew = 60 * time.Second
)

// Claims of a signed work order.
type Claims struct {
	Issuer    string          `json:"iss"`
	Audience  string          `json:"aud"` // the site name
	IssuedAt  int64           `json:"iat"`
	NotBefore int64           `json:"nbf"`
	Expiry    int64           `json:"exp"`
	ID        string          `json:"jti"` // the work order ID
	Type      string          `json:"orderType"`
	Owner     string          `json:"owner"`
	RouteID   string          `json:"routeId,omitempty"`
	Stops     string          `json:"stops,omitempty"`
	Payload   json.RawMessage `json:"payload"`
	// IDToken is the owner's ID token from their hub sign-in, signed by the
	// identity provider (launch orders). The site checks it itself.
	IDToken string `json:"idToken,omitempty"`
}

// Sign signs c with s's current key, setting iat/nbf/exp from now.
func Sign(ctx context.Context, s keys.Signer, c Claims, now time.Time) (string, error) {
	if c.Audience == "" || c.ID == "" || c.Type == "" || c.Owner == "" {
		return "", errors.New("a work order needs a site, an ID, a type, and an owner")
	}
	k, err := s.Current(ctx)
	if err != nil {
		return "", err
	}
	return SignWith(ctx, s, k, c, now)
}

// SignWith signs c with version k of s: the hub signs each site's orders
// with the newest key that site already trusts (ADR-0031).
func SignWith(ctx context.Context, s keys.Signer, k keys.Key, c Claims, now time.Time) (string, error) {
	if c.Audience == "" || c.ID == "" || c.Type == "" || c.Owner == "" {
		return "", errors.New("a work order needs a site, an ID, a type, and an owner")
	}
	c.IssuedAt, c.NotBefore, c.Expiry = now.Unix(), now.Unix(), now.Add(Lifetime).Unix()
	b, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return keys.SignJWS(ctx, s, k, map[string]any{"typ": Typ}, b)
}

// Verify checks a signed order: signed by a trusted key, typ, addressed to
// site, within its validity window. Replay is the caller's job (by ID).
func Verify(compact string, trusted []keys.Key, site string, now time.Time) (Claims, error) {
	payload, typ, _, err := keys.VerifyJWS(compact, trusted)
	if err != nil {
		return Claims{}, err
	}
	if typ != Typ {
		return Claims{}, fmt.Errorf("not a work order (typ %q)", typ)
	}
	var c Claims
	if err := json.Unmarshal(payload, &c); err != nil {
		return Claims{}, errors.New("unreadable claims")
	}
	if c.Audience != site {
		return Claims{}, fmt.Errorf("addressed to %q, not this site", c.Audience)
	}
	t := now.Unix()
	if c.NotBefore-int64(Skew.Seconds()) > t {
		return Claims{}, errors.New("not valid yet")
	}
	if c.Expiry+int64(Skew.Seconds()) < t {
		return Claims{}, errors.New("expired")
	}
	if c.Expiry-c.IssuedAt > int64((Lifetime + Skew).Seconds()) {
		return Claims{}, errors.New("valid for too long")
	}
	if c.ID == "" || c.Type == "" || c.Owner == "" {
		return Claims{}, errors.New("incomplete claims")
	}
	return c, nil
}

// --- the hub's key set ------------------------------------------------------------

// KeySet is what the hub publishes to its sites: its keys, oldest first, and
// for each key after the first an endorsement by the key before it.
type KeySet struct {
	Keys         []jose.JSONWebKey `json:"keys"`
	Endorsements []Endorsement     `json:"endorsements"`
}

// Endorsement says "Kid is a hub key", signed by key By.
type Endorsement struct {
	Kid string `json:"kid"`
	By  string `json:"by"`
	JWS string `json:"jws"`
}

type endorsed struct {
	Kid string          `json:"kid"`
	JWK jose.JSONWebKey `json:"jwk"`
}

// PublishedKeys: how many of the newest hub key versions the hub publishes.
// Sites trust a new version only after the announcement window, so the
// newest may still be pending while the hub signs with the one before, and
// orders signed just before a switch need the one before that (ADR-0027 §5,
// ADR-0031). Older versions drop out of every site's trust.
const PublishedKeys = 3

// EndorsedChain: how many of the newest versions the endorsement chain
// covers, so an agent that was offline for a few rotations can still follow
// it to the current key. One offline longer must join again.
const EndorsedChain = 8

// Publish builds the KeySet for s: the newest PublishedKeys versions, and
// endorsements along the newest EndorsedChain versions, each by the one
// before (signed now, with that older version).
func Publish(ctx context.Context, s keys.Signer) (KeySet, error) {
	ks, err := s.Keys(ctx)
	if err != nil {
		return KeySet{}, err
	}
	if n := len(ks) - EndorsedChain; n > 0 {
		ks = ks[n:]
	}
	var out KeySet
	for i, k := range ks {
		if i >= len(ks)-PublishedKeys {
			out.Keys = append(out.Keys, k.JWK())
		}
		if i == 0 {
			continue
		}
		b, err := json.Marshal(endorsed{Kid: k.Kid, JWK: k.JWK()})
		if err != nil {
			return KeySet{}, err
		}
		jws, err := keys.SignJWS(ctx, s, ks[i-1], map[string]any{"typ": KeyTyp}, b)
		if err != nil {
			return KeySet{}, err
		}
		out.Endorsements = append(out.Endorsements, Endorsement{Kid: k.Kid, By: ks[i-1].Kid, JWS: jws})
	}
	return out, nil
}

// Extend returns trusted plus every key in set that a trusted key endorses,
// directly or through a chain, trusted at once. Keys the hub no longer
// publishes are dropped, unless that would leave nothing trusted. It never
// trusts an unendorsed key. The agent uses Advance, which adds the
// announcement window; Extend is the chain walk alone.
func Extend(trusted []keys.Key, set KeySet) []keys.Key {
	return retire(append(append([]keys.Key{}, trusted...), endorsedKeys(trusted, set)...), set)
}

// endorsedKeys returns the keys in set that a key in known endorses, directly or
// through a chain of endorsed keys, other than those already known.
func endorsedKeys(known []keys.Key, set KeySet) []keys.Key {
	all := append([]keys.Key{}, known...)
	var added []keys.Key
	has := func(kid string) bool {
		for _, k := range all {
			if k.Kid == kid {
				return true
			}
		}
		return false
	}
	for changed := true; changed; {
		changed = false
		for _, e := range set.Endorsements {
			if has(e.Kid) || !has(e.By) {
				continue
			}
			payload, typ, signer, err := keys.VerifyJWS(e.JWS, all)
			if err != nil || typ != KeyTyp || signer.Kid != e.By {
				continue
			}
			var en endorsed
			if json.Unmarshal(payload, &en) != nil || en.Kid != e.Kid {
				continue
			}
			pub, ok := en.JWK.Key.(ed25519.PublicKey)
			if !ok {
				continue
			}
			k, err := keys.NewKey(pub, 0)
			if err != nil || k.Kid != e.Kid {
				continue
			}
			all = append(all, k)
			added = append(added, k)
			changed = true
		}
	}
	return added
}

// retire keeps the keys the hub still publishes (it can only shrink trust
// this way), unless none would be left.
func retire(ks []keys.Key, set KeySet) []keys.Key {
	published := map[string]bool{}
	for _, j := range set.Keys {
		published[j.KeyID] = true
	}
	var kept []keys.Key
	for _, k := range ks {
		if published[k.Kid] {
			kept = append(kept, k)
		}
	}
	if len(kept) == 0 {
		return ks
	}
	return kept
}

// --- the announcement window (ADR-0031) ----------------------------------------

// AnnounceWindow is how long a site waits, from first seeing a new hub key
// endorsed, before it accepts orders signed by it. A key a compromised hub
// endorses can be withdrawn in this time (the recovered hub stops
// publishing it), and every site and the operator can see it.
const AnnounceWindow = 7 * 24 * time.Hour

// MaxPending caps keys waiting out their window at one site; further
// announcements wait until one is trusted or withdrawn.
const MaxPending = 3

// Pending is an endorsed hub key a site doesn't trust yet: Since is when it
// first saw it (its own clock, which no hub can backdate).
type Pending struct {
	Key   keys.Key
	Since time.Time
}

// TrustedFrom is when the site starts accepting orders signed by the key.
func (p Pending) TrustedFrom(window time.Duration) time.Time { return p.Since.Add(window) }

// Advance moves a site's hub-key trust forward with the hub's latest key set:
//
//   - keys newly endorsed (by a trusted or pending key, through a chain) start
//     pending, from now;
//   - a pending key the hub no longer publishes is dropped: that's how a
//     recovered hub withdraws a key it didn't mean to announce;
//   - a pending key becomes trusted once window has passed since the site
//     first saw it;
//   - trusted keys the hub no longer publishes retire, unless none would be
//     left.
//
// announced are the keys that started pending in this call.
func Advance(trusted []keys.Key, pending []Pending, set KeySet, now time.Time, window time.Duration) (nextTrusted []keys.Key, nextPending, announced []Pending) {
	published := map[string]bool{}
	for _, j := range set.Keys {
		published[j.KeyID] = true
	}
	known := append([]keys.Key{}, trusted...)
	for _, p := range pending {
		if published[p.Key.Kid] {
			nextPending = append(nextPending, p)
			known = append(known, p.Key)
		}
	}
	for _, k := range endorsedKeys(known, set) {
		if len(nextPending) >= MaxPending {
			break
		}
		p := Pending{Key: k, Since: now}
		nextPending, announced = append(nextPending, p), append(announced, p)
	}
	nextTrusted = append([]keys.Key{}, trusted...)
	var still []Pending
	for _, p := range nextPending {
		if !now.Before(p.TrustedFrom(window)) {
			nextTrusted = append(nextTrusted, p.Key)
		} else {
			still = append(still, p)
		}
	}
	return retire(nextTrusted, set), still, announced
}

// ParseKeys reads public JWKs (with kids) into Keys, checking each kid is
// the key's thumbprint.
func ParseKeys(jwks []jose.JSONWebKey) ([]keys.Key, error) {
	var out []keys.Key
	for _, j := range jwks {
		pub, ok := j.Key.(ed25519.PublicKey)
		if !ok {
			return nil, errors.New("hub key is not Ed25519")
		}
		k, err := keys.NewKey(pub, 0)
		if err != nil {
			return nil, err
		}
		if j.KeyID != k.Kid {
			return nil, errors.New("hub key's kid isn't its thumbprint")
		}
		out = append(out, k)
	}
	return out, nil
}
