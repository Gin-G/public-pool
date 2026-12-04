// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package orderauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/internal/oidctest"
	"github.com/Gin-G/public-pool-src/engine/keys"
	"github.com/Gin-G/public-pool-src/engine/orderjws"
)

func TestVerify(t *testing.T) {
	ctx := context.Background()
	idp := oidctest.New(t)
	hub := keys.NewMemory()
	trusted, _ := hub.Keys(ctx)
	v := &Verifier{Site: "site-a", UserTypes: []string{"session.v1"},
		Login: &LoginVerifier{Issuers: []string{idp.URL}, Audiences: []string{"hub-client"}, HTTP: idp.Client()}}
	order := func(id, typ, owner, idToken, site string) api.WorkOrder {
		jws, err := orderjws.Sign(ctx, hub, orderjws.Claims{Audience: site, ID: id, Type: typ, Owner: owner, IDToken: idToken,
			Payload: json.RawMessage(`{}`)}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		// What came alongside the signature is ignored: the claims rule.
		return api.WorkOrder{ID: id, Type: typ, Owner: "mallory", Signed: jws}
	}
	jane := idp.Token(t, "jane", "hub-client", time.Hour)

	got, err := v.Verify(ctx, order("1", "session.v1", "jane", jane, "site-a"), trusted)
	if err != nil || got.Owner != "jane" {
		t.Fatalf("good launch: %+v %v", got, err)
	}
	if _, err := v.Verify(ctx, order("1", "session.v1", "jane", jane, "site-a"), trusted); !errors.Is(err, ErrReplay) {
		t.Fatalf("replay: %v", err)
	}
	// Stops need only the hub's signature.
	if _, err := v.Verify(ctx, order("2", "session-stop.v1", "jane", "", "site-a"), trusted); err != nil {
		t.Fatalf("stop: %v", err)
	}
	refused := map[string]api.WorkOrder{
		"unsigned":             {ID: "3", Type: "session.v1", Owner: "jane"},
		"no sign-in":           order("4", "session.v1", "jane", "", "site-a"),
		"someone else's login": order("5", "session.v1", "mallory", jane, "site-a"),
		"another audience":     order("6", "session.v1", "jane", idp.Token(t, "jane", "other-client", time.Hour), "site-a"),
		"expired login":        order("7", "session.v1", "jane", idp.Token(t, "jane", "hub-client", -time.Minute), "site-a"),
		"another site":         order("8", "session.v1", "jane", jane, "site-b"),
		"untrusted issuer":     order("9", "session.v1", "jane", oidctest.New(t).Token(t, "jane", "hub-client", time.Hour), "site-a"),
	}
	for why, o := range refused {
		if _, err := v.Verify(ctx, o, trusted); err == nil {
			t.Errorf("%s: accepted", why)
		}
	}
	// Signed by a key the site doesn't know: ErrUnknownKey (refresh trust).
	other := keys.NewMemory()
	jws, _ := orderjws.Sign(ctx, other, orderjws.Claims{Audience: "site-a", ID: "10", Type: "session-stop.v1", Owner: "jane"}, time.Now())
	if _, err := v.Verify(ctx, api.WorkOrder{ID: "10", Signed: jws}, trusted); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("unknown key: %v", err)
	}
	// A login older than the site allows.
	v.Login.MaxLoginAge = time.Hour
	old := idp.TokenWith(t, map[string]any{"sub": "jane", "aud": "hub-client", "exp": time.Now().Add(time.Hour).Unix(),
		"auth_time": time.Now().Add(-2 * time.Hour).Unix()})
	if _, err := v.Verify(ctx, order("11", "session.v1", "jane", old, "site-a"), trusted); err == nil || !strings.Contains(err.Error(), "older") {
		t.Fatalf("old login: %v", err)
	}
}

// The site's own user lists and required claims (ADR-0026), applied after
// the sign-in is verified; stops are never refused by them.
func TestPolicy(t *testing.T) {
	ctx := context.Background()
	idp := oidctest.New(t)
	hub := keys.NewMemory()
	trusted, _ := hub.Keys(ctx)
	v := &Verifier{Site: "site-a", UserTypes: []string{"session.v1"},
		Login: &LoginVerifier{Issuers: []string{idp.URL}, Audiences: []string{"hub-client"}, HTTP: idp.Client()}}
	n := 0
	order := func(typ, owner string, claims map[string]any) api.WorkOrder {
		n++
		id := fmt.Sprint(n)
		tok := ""
		if typ == "session.v1" {
			c := map[string]any{"sub": owner, "aud": "hub-client", "exp": time.Now().Add(time.Hour).Unix()}
			for k, x := range claims {
				c[k] = x
			}
			tok = idp.TokenWith(t, c)
		}
		jws, err := orderjws.Sign(ctx, hub, orderjws.Claims{Audience: "site-a", ID: id, Type: typ, Owner: owner, IDToken: tok,
			Payload: json.RawMessage(`{"owner":{"email":"from-the-hub@x.example"}}`)}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return api.WorkOrder{ID: id, Signed: jws}
	}
	reason := func(err error) string {
		var pe *PolicyError
		if errors.As(err, &pe) {
			return pe.Reason
		}
		return fmt.Sprint(err)
	}

	v.Policy = Policy{Deny: []string{"mallory"}}
	if _, err := v.Verify(ctx, order("session.v1", "mallory", nil), trusted); reason(err) != "UserNotAllowed" {
		t.Fatalf("denied user: %v", err)
	}
	if _, err := v.Verify(ctx, order("session.v1", "jane", nil), trusted); err != nil {
		t.Fatalf("not denied: %v", err)
	}
	if _, err := v.Verify(ctx, order("session-stop.v1", "mallory", nil), trusted); err != nil {
		t.Fatalf("a denied user's stop: %v", err)
	}
	v.Policy = Policy{Allow: []string{"jane"}, Deny: []string{"jane"}}
	if _, err := v.Verify(ctx, order("session.v1", "jane", nil), trusted); reason(err) != "UserNotAllowed" {
		t.Fatalf("deny wins over allow: %v", err)
	}
	v.Policy = Policy{Allow: []string{"jane"}}
	if _, err := v.Verify(ctx, order("session.v1", "bob", nil), trusted); reason(err) != "UserNotAllowed" {
		t.Fatalf("not on the allow list: %v", err)
	}

	// Required claims come from the verified token, never the hub's payload.
	v.Policy = Policy{RequiredClaims: []string{"email", "email_verified"}}
	got, err := v.Verify(ctx, order("session.v1", "jane", map[string]any{"email": "jane@uni.example", "email_verified": true, "name": "Jane"}), trusted)
	if err != nil || got.Claims["email"] != "jane@uni.example" || got.Claims["email_verified"] != "true" || len(got.Claims) != 2 {
		t.Fatalf("required claims: %+v %v", got.Claims, err)
	}
	if _, err := v.Verify(ctx, order("session.v1", "jane", map[string]any{"email_verified": true}), trusted); reason(err) != "MissingClaim" {
		t.Fatalf("missing claim: %v", err)
	}
	// Entitlements the identity provider asserts (ADR-0030): a string, or
	// one of a list, must be a value the site lists; the hub can't add one.
	v.Policy = Policy{RequiredClaimValues: map[string][]string{"isMemberOf": {"pool-users", "pool-admins"}}}
	for _, c := range []struct {
		claims map[string]any
		want   string
	}{
		{map[string]any{"isMemberOf": []any{"other", "pool-users"}}, ""},
		{map[string]any{"isMemberOf": "pool-admins"}, ""},
		{map[string]any{"isMemberOf": []any{"other"}}, "NotEntitled"},
		{map[string]any{"isMemberOf": "pool-users-not"}, "NotEntitled"},
		{map[string]any{"isMemberOf": []any{1, true}}, "NotEntitled"},
		{map[string]any{"memberOf": "pool-users"}, "NotEntitled"},
		{nil, "NotEntitled"},
	} {
		_, err := v.Verify(ctx, order("session.v1", "jane", c.claims), trusted)
		if got := reason(err); (c.want == "" && err != nil) || (c.want != "" && got != c.want) {
			t.Errorf("claims %v: %v", c.claims, err)
		}
	}
	// Every listed claim must match.
	v.Policy = Policy{RequiredClaimValues: map[string][]string{"isMemberOf": {"pool-users"}, "acr": {"mfa"}}}
	if _, err := v.Verify(ctx, order("session.v1", "jane", map[string]any{"isMemberOf": "pool-users"}), trusted); reason(err) != "NotEntitled" {
		t.Fatalf("one of two entitlements: %v", err)
	}
	if _, err := v.Verify(ctx, order("session.v1", "jane", map[string]any{"isMemberOf": "pool-users", "acr": "mfa"}), trusted); err != nil {
		t.Fatalf("both entitlements: %v", err)
	}
	// A stop needs no entitlement (it acts for no one new).
	if _, err := v.Verify(ctx, order("session-stop.v1", "jane", nil), trusted); err != nil {
		t.Fatalf("stop: %v", err)
	}

	// No requirements: no claims passed on.
	v.Policy = Policy{}
	if got, err := v.Verify(ctx, order("session.v1", "jane", map[string]any{"email": "jane@uni.example"}), trusted); err != nil || got.Claims != nil {
		t.Fatalf("no requirements: %+v %v", got.Claims, err)
	}
}
