// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package orderjws

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/Gin-G/public-pool-src/engine/keys"
)

func TestSignVerify(t *testing.T) {
	ctx := context.Background()
	hub := keys.NewMemory()
	trusted, _ := hub.Keys(ctx)
	now := time.Unix(1_800_000_000, 0)
	c := Claims{Issuer: "https://pool.test", Audience: "site-a", ID: "o-1", Type: "session.v1", Owner: "jane", Payload: json.RawMessage(`{"a":1}`)}
	jws, err := Sign(ctx, hub, c, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Verify(jws, trusted, "site-a", now.Add(time.Minute))
	if err != nil || got.Owner != "jane" || string(got.Payload) != `{"a":1}` {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := Verify(jws, trusted, "site-b", now); err == nil {
		t.Error("another site accepted it")
	}
	if _, err := Verify(jws, trusted, "site-a", now.Add(Lifetime+2*Skew)); err == nil {
		t.Error("expired order accepted")
	}
	other := keys.NewMemory()
	otherKeys, _ := other.Keys(ctx)
	if _, err := Verify(jws, otherKeys, "site-a", now); err == nil {
		t.Error("untrusted key accepted")
	}
	// A tampered payload (owner changed) fails.
	parts := strings.Split(jws, ".")
	forged, _ := json.Marshal(Claims{Audience: "site-a", ID: "o-1", Type: "session.v1", Owner: "mallory", IssuedAt: now.Unix(), NotBefore: now.Unix(), Expiry: now.Add(Lifetime).Unix()})
	parts[1] = b64(forged)
	if _, err := Verify(strings.Join(parts, "."), trusted, "site-a", now); err == nil {
		t.Error("tampered order accepted")
	}
	// An unsigned ("none") token fails.
	if _, err := Verify(parts[0]+"."+parts[1]+".", trusted, "site-a", now); err == nil {
		t.Error("unsigned order accepted")
	}
}

func TestKeyRotation(t *testing.T) {
	ctx := context.Background()
	hub := keys.NewMemory()
	pinned, _ := hub.Keys(ctx) // what the site pinned at enrollment
	hub.Rotate()
	hub.Rotate()
	set, err := Publish(ctx, hub)
	if err != nil {
		t.Fatal(err)
	}
	trusted := Extend(pinned, set)
	if len(trusted) != PublishedKeys { // the two newest; the pinned one retired (ADR-0027 §5)
		t.Fatalf("trust after two rotations: %d", len(trusted))
	}
	jws, _ := Sign(ctx, hub, Claims{Audience: "s", ID: "1", Type: "t", Owner: "o"}, time.Now())
	if _, err := Verify(jws, trusted, "s", time.Now()); err != nil {
		t.Fatalf("newest key: %v", err)
	}
	// A key set from someone else (not endorsed by a trusted key) adds nothing.
	evil := keys.NewMemory()
	evil.Rotate()
	evilSet, _ := Publish(ctx, evil)
	evilSet.Keys = append(evilSet.Keys, set.Keys...)
	if got := Extend(pinned, evilSet); len(got) != 1 {
		t.Fatalf("trusted an unendorsed key: %d", len(got))
	}
	// Endorsements that skip a link don't verify.
	broken := set
	broken.Endorsements = broken.Endorsements[1:]
	if got := Extend(pinned, broken); len(got) != 1 {
		t.Fatalf("followed a broken chain: %d", len(got))
	}
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// ADR-0027 §5: sites trust only the newest PublishedKeys versions; an agent
// a few rotations behind follows the endorsement chain to them; one further
// behind than the chain can't, and must join again.
func TestOldKeysRetire(t *testing.T) {
	ctx := context.Background()
	hub := keys.NewMemory()
	first, _ := hub.Keys(ctx) // version 1, pinned at join
	for i := 0; i < 4; i++ {
		hub.Rotate()
	}
	mid, _ := hub.Keys(ctx) // versions 1..5
	set, err := Publish(ctx, hub)
	if err != nil || len(set.Keys) != PublishedKeys {
		t.Fatalf("published: %v %d", err, len(set.Keys))
	}
	trusted := Extend(first, set)
	if len(trusted) != PublishedKeys || trusted[len(trusted)-1].Kid != mid[len(mid)-1].Kid {
		t.Fatalf("an agent four rotations behind: %+v", trusted)
	}
	for _, k := range trusted {
		if k.Kid == first[0].Kid {
			t.Fatal("the retired version is still trusted")
		}
	}
	// Far behind: version 1 no longer endorses anything published.
	for i := 0; i < EndorsedChain; i++ {
		hub.Rotate()
	}
	set, _ = Publish(ctx, hub)
	if got := Extend(first, set); len(got) != 1 || got[0].Kid != first[0].Kid {
		t.Fatalf("an agent beyond the chain trusted new keys: %+v", got)
	}
	cur, _ := hub.Current(ctx)
	jws, _ := Sign(ctx, hub, Claims{Audience: "site-a", ID: "1", Type: "session-stop.v1", Owner: "x"}, time.Now())
	if _, err := Verify(jws, Extend(first, set), "site-a", time.Now()); err == nil {
		t.Fatalf("an order signed by %s verified with only the old key", cur.Kid)
	}
}

// ADR-0031: a newly endorsed hub key waits out the announcement window,
// measured from when the site first saw it, before orders signed by it are
// accepted; withdrawn in that time, it is never trusted.
func TestAnnouncementWindow(t *testing.T) {
	ctx := context.Background()
	hub := keys.NewMemory()
	pinned, _ := hub.Keys(ctx)
	hub.Rotate() // a routine rotation
	set, _ := Publish(ctx, hub)
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	const w = AnnounceWindow

	trusted, pending, announced := Advance(pinned, nil, set, t0, w)
	if len(trusted) != 1 || len(pending) != 1 || len(announced) != 1 || !pending[0].Since.Equal(t0) {
		t.Fatalf("announced: %d trusted, %d pending, %d announced", len(trusted), len(pending), len(announced))
	}
	newest, _ := hub.Current(ctx)
	jws, _ := Sign(ctx, hub, Claims{Audience: "s", ID: "1", Type: "t", Owner: "o"}, t0)
	if _, err := Verify(jws, trusted, "s", t0); err == nil {
		t.Fatal("an order signed by a pending key verified")
	}
	// A day short: still pending (and not announced again).
	trusted, pending, announced = Advance(trusted, pending, set, t0.Add(w-24*time.Hour), w)
	if len(trusted) != 1 || len(pending) != 1 || len(announced) != 0 {
		t.Fatalf("before the window: %d trusted, %d pending, %d announced", len(trusted), len(pending), len(announced))
	}
	// After the window: trusted.
	trusted, pending, _ = Advance(trusted, pending, set, t0.Add(w), w)
	if len(pending) != 0 || trusted[len(trusted)-1].Kid != newest.Kid {
		t.Fatalf("after the window: %+v pending %d", trusted, len(pending))
	}

	// A compromised hub has OpenBao endorse a key of its own.
	thief := keys.NewMemory()
	tk, _ := thief.Current(ctx)
	b, _ := json.Marshal(endorsed{Kid: tk.Kid, JWK: tk.JWK()})
	e, err := keys.SignJWS(ctx, hub, newest, map[string]any{"typ": KeyTyp}, b)
	if err != nil {
		t.Fatal(err)
	}
	evil := set
	evil.Keys = append(append([]jose.JSONWebKey{}, set.Keys...), tk.JWK())
	evil.Endorsements = append(append([]Endorsement{}, set.Endorsements...), Endorsement{Kid: tk.Kid, By: newest.Kid, JWS: e})
	t1 := t0.Add(30 * 24 * time.Hour)
	trusted, pending, announced = Advance(trusted, pending, evil, t1, w)
	if len(announced) != 1 || announced[0].Key.Kid != tk.Kid || !announced[0].Since.Equal(t1) {
		t.Fatalf("the thief's key wasn't announced as new: %+v", announced)
	}
	stolen, _ := Sign(ctx, thief, Claims{Audience: "s", ID: "2", Type: "t", Owner: "o"}, t1)
	if _, err := Verify(stolen, trusted, "s", t1); err == nil {
		t.Fatal("the thief's key signed an accepted order at once")
	}
	// The operator recovers the hub within the window: it stops publishing
	// the key, and the site drops it, for good.
	trusted, pending, _ = Advance(trusted, pending, set, t1.Add(3*24*time.Hour), w)
	if len(pending) != 0 {
		t.Fatalf("a withdrawn key is still pending: %+v", pending)
	}
	trusted, _, _ = Advance(trusted, pending, set, t1.Add(30*24*time.Hour), w)
	if _, err := Verify(stolen, trusted, "s", t1.Add(30*24*time.Hour)); err == nil {
		t.Fatal("a withdrawn key became trusted")
	}
	for _, k := range trusted {
		if k.Kid == tk.Kid {
			t.Fatal("a withdrawn key is trusted")
		}
	}
}

// At most MaxPending keys wait at once: a flood of endorsements can't grow
// a site's state without bound.
func TestMaxPending(t *testing.T) {
	ctx := context.Background()
	hub := keys.NewMemory()
	pinned, _ := hub.Keys(ctx)
	for range 6 {
		hub.Rotate()
	}
	set, _ := Publish(ctx, hub)
	set.Keys = nil
	for _, k := range mustKeys(t, hub) {
		set.Keys = append(set.Keys, k.JWK())
	}
	_, pending, _ := Advance(pinned, nil, set, time.Now(), AnnounceWindow)
	if len(pending) != MaxPending {
		t.Fatalf("pending: %d", len(pending))
	}
}

func mustKeys(t *testing.T, s keys.Signer) []keys.Key {
	t.Helper()
	ks, err := s.Keys(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return ks
}
