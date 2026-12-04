// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package static

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"sigs.k8s.io/yaml"

	"github.com/Gin-G/public-pool-src/product/identity"
)

const (
	APIVersion = "public-pool.io/v1alpha1"
	Kind       = "StaticIdentityMap"
)

// Map is a StaticIdentityMap document (examples/identity-map.yaml).
type Map struct {
	APIVersion string  `json:"apiVersion"`
	Kind       string  `json:"kind"`
	Version    string  `json:"version"`
	UIDFloor   *int64  `json:"uidFloor,omitempty"`
	Users      []User  `json:"users"`
	Groups     []Group `json:"groups"`
}

type User struct {
	Sub                string  `json:"sub"`
	Username           string  `json:"username"`
	UID                int64   `json:"uid"`
	GID                int64   `json:"gid"`
	SupplementalGroups []int64 `json:"supplementalGroups,omitempty"`
	Home               string  `json:"home,omitempty"`
	// Preflight marks the preflight-only test identity; never usable for sessions.
	Preflight bool `json:"preflight,omitempty"`
	// SharedUID allows this entry's UID to repeat (only if allowSharedUID is set).
	SharedUID bool `json:"sharedUID,omitempty"`
}

type Group struct {
	Name string `json:"name"`
	GID  int64  `json:"gid"`
}

// Parse reads a map strictly: unknown fields (typos) are errors.
func Parse(data []byte) (*Map, error) {
	var m Map
	if err := yaml.UnmarshalStrict(data, &m); err != nil {
		return nil, fmt.Errorf("identity map: %w", err)
	}
	return &m, nil
}

// Options come from publicPool.identityMapping.
type Options struct {
	UIDFloor       int64
	AllowSharedUID bool
}

// Validate applies install/docs/identity-mapping.md §4.1 and returns every problem
// found (not just the first), so an admin can fix them in one pass.
func (m *Map) Validate(o Options) []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if m.APIVersion != APIVersion || m.Kind != Kind {
		bad("apiVersion/kind must be %s/%s (got %q/%q)", APIVersion, Kind, m.APIVersion, m.Kind)
	}
	if m.Version == "" {
		bad("version is required (bump it on every change; it is recorded in the audit log)")
	}
	floor := o.UIDFloor
	if m.UIDFloor != nil && *m.UIDFloor > floor {
		floor = *m.UIDFloor
	}

	groups := map[int64]string{}
	names := map[string]bool{}
	for i, g := range m.Groups {
		switch {
		case g.Name == "":
			bad("groups[%d]: name is required", i)
		case names[g.Name]:
			bad("groups[%d]: duplicate group name %q", i, g.Name)
		}
		if _, dup := groups[g.GID]; dup {
			bad("groups[%d]: duplicate gid %d", i, g.GID)
		}
		if g.GID == 0 {
			bad("groups[%d]: gid 0 (root) is not allowed", i)
		}
		names[g.Name] = true
		groups[g.GID] = g.Name
	}

	subs := map[string]int{}
	usernames := map[string]int{}
	uids := map[int64]int{}
	preflight := 0
	for i, u := range m.Users {
		at := fmt.Sprintf("users[%d] (%s)", i, u.Username)
		if u.Sub == "" {
			bad("%s: sub is required", at)
		} else if j, dup := subs[u.Sub]; dup {
			bad("%s: sub %q already used by users[%d]", at, u.Sub, j)
		}
		subs[u.Sub] = i
		if u.Username == "" {
			bad("users[%d]: username is required", i)
		} else if j, dup := usernames[u.Username]; dup {
			bad("%s: username already used by users[%d]", at, j)
		}
		usernames[u.Username] = i
		switch {
		case u.UID == 0:
			bad("%s: uid 0 (root) is never allowed", at)
		case u.UID < floor:
			bad("%s: uid %d is below uidFloor %d", at, u.UID, floor)
		}
		if j, dup := uids[u.UID]; dup && !(u.SharedUID && o.AllowSharedUID) {
			bad("%s: uid %d already used by users[%d] (set sharedUID: true and identityMapping.allowSharedUID to allow)", at, u.UID, j)
		}
		uids[u.UID] = i
		for _, gid := range append([]int64{u.GID}, u.SupplementalGroups...) {
			if gid == 0 {
				bad("%s: gid 0 (root) is not allowed", at)
			} else if _, ok := groups[gid]; !ok {
				bad("%s: gid %d is not listed in groups", at, gid)
			}
		}
		if u.Preflight {
			preflight++
		}
	}
	if preflight > 1 {
		bad("%d users have preflight: true; at most one is allowed", preflight)
	}
	return errs
}

// PreflightIdentity returns the preflight-only identity, if the map has one.
func (m *Map) PreflightIdentity() (identity.SiteIdentity, bool) {
	for _, u := range m.Users {
		if u.Preflight {
			return m.toSite(u), true
		}
	}
	return identity.SiteIdentity{}, false
}

func (m *Map) toSite(u User) identity.SiteIdentity {
	names := map[int64]string{}
	for _, g := range m.Groups {
		if g.GID == u.GID || slices.Contains(u.SupplementalGroups, g.GID) {
			names[g.GID] = g.Name
		}
	}
	return identity.SiteIdentity{
		Username:           u.Username,
		UID:                u.UID,
		GID:                u.GID,
		SupplementalGroups: slices.Clone(u.SupplementalGroups),
		GroupNames:         names,
		Home:               u.Home,
	}
}

// Provider serves a validated map.
type Provider struct {
	m     *Map
	bySub map[string]User
}

var _ identity.Provider = (*Provider)(nil)

// New validates m and returns a provider, or every validation error joined.
func New(m *Map, o Options) (*Provider, error) {
	if errs := m.Validate(o); len(errs) > 0 {
		return nil, fmt.Errorf("%w: %w", identity.ErrInvalid, errors.Join(errs...))
	}
	p := &Provider{m: m, bySub: map[string]User{}}
	for _, u := range m.Users {
		p.bySub[u.Sub] = u
	}
	return p, nil
}

// Resolve maps a pool identity. The preflight identity is never returned for sessions.
func (p *Provider) Resolve(_ context.Context, id identity.PoolIdentity) (identity.SiteIdentity, error) {
	u, ok := p.bySub[id.Sub]
	if !ok || u.Preflight {
		return identity.SiteIdentity{}, identity.ErrUnmapped
	}
	return p.m.toSite(u), nil
}

func (p *Provider) Health(context.Context) error { return nil }
func (p *Provider) Version() string              { return p.m.Version }
