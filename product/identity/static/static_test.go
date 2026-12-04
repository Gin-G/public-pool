// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package static

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Gin-G/public-pool-src/product/identity"
)

func loadExample(t *testing.T) *Map {
	t.Helper()
	data, err := os.ReadFile("../../../examples/identity-map.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestExampleIsValid(t *testing.T) {
	m := loadExample(t)
	if errs := m.Validate(Options{UIDFloor: 1000}); len(errs) > 0 {
		t.Fatalf("examples/identity-map.yaml should be valid: %v", errs)
	}
	id, ok := m.PreflightIdentity()
	if !ok || id.UID != 20999 || id.GroupNames[30042] != "era5-readers" {
		t.Fatalf("preflight identity: %+v %v", id, ok)
	}
}

func TestResolve(t *testing.T) {
	p, err := New(loadExample(t), Options{UIDFloor: 1000})
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Resolve(context.Background(), identity.PoolIdentity{Sub: "http://cilogon.org/serverA/users/0000000"})
	if err != nil || got.UID != 20001 || len(got.SupplementalGroups) != 2 {
		t.Fatalf("resolve jdoe: %+v %v", got, err)
	}
	for _, sub := range []string{"preflight", "nobody"} {
		if _, err := p.Resolve(context.Background(), identity.PoolIdentity{Sub: sub}); !errors.Is(err, identity.ErrUnmapped) {
			t.Errorf("Resolve(%q) err = %v, want ErrUnmapped", sub, err)
		}
	}
}

func TestStrictParse(t *testing.T) {
	_, err := Parse([]byte("apiVersion: public-pool.io/v1alpha1\nkind: StaticIdentityMap\nversion: x\nusers: [{sub: a, username: a, uid: 2000, gid: 2000, suplementalGroups: [1]}]\n"))
	if err == nil {
		t.Fatal("a misspelled field must be rejected")
	}
}

func TestValidateFindsEverything(t *testing.T) {
	m := &Map{
		APIVersion: APIVersion, Kind: Kind,
		Users: []User{
			{Sub: "a", Username: "a", UID: 0, GID: 5000},
			{Sub: "a", Username: "b", UID: 500, GID: 6000, Preflight: true},
			{Sub: "c", Username: "b", UID: 2000, GID: 5000, Preflight: true},
			{Sub: "d", Username: "d", UID: 2000, GID: 5000, SharedUID: true},
		},
		Groups: []Group{{Name: "g", GID: 5000}},
	}
	errs := m.Validate(Options{UIDFloor: 1000})
	joined := errors.Join(errs...).Error()
	for _, want := range []string{
		"version is required",
		"uid 0",
		`sub "a" already used`,
		"below uidFloor",
		"gid 6000 is not listed",
		"username already used",
		"uid 2000 already used", // sharedUID without allowSharedUID
		"at most one is allowed",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing error %q in:\n%s", want, joined)
		}
	}
	if errs := (&Map{APIVersion: APIVersion, Kind: Kind, Version: "1",
		Users:  []User{{Sub: "x", Username: "x", UID: 2000, GID: 5000}, {Sub: "y", Username: "y", UID: 2000, GID: 5000, SharedUID: true}},
		Groups: []Group{{Name: "g", GID: 5000}},
	}).Validate(Options{UIDFloor: 1000, AllowSharedUID: true}); len(errs) != 0 {
		t.Errorf("sharedUID with allowSharedUID should pass: %v", errs)
	}
}
