// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package identity maps a pool identity (OIDC sub) to a site POSIX identity.
//
// Phase 0: interface and types only. Design: install/docs/identity-mapping.md §4.
// Provider choice and final interface: docs/adr/0004-identity-mapping-provider.md.
//
// TODO(ADR-0004): validation helpers (uid floor, uniqueness, gid resolvable),
// result cache (cacheTTL), and the passwd/group overlay renderer (§6.4).
package identity

import (
	"context"
	"errors"
)

// PoolIdentity is the hub-side identity carried in a session work order.
type PoolIdentity struct {
	// Sub is the OIDC subject from CILogon (or the generic OIDC provider).
	Sub string
	// Claims are the login claims the site asked for
	// (engine.site.policy.requiredClaims), read from the ID token the agent
	// verified; without that, "email" is the hub's hint. Hints only; never
	// keys. TODO(verify): claim names released for ACCESS.
	Claims map[string]string
}

// SiteIdentity is the POSIX identity the session runs as at this site.
type SiteIdentity struct {
	Username           string
	UID                int64
	GID                int64
	SupplementalGroups []int64
	// GroupNames maps every GID above to a name, for the /etc/group overlay.
	GroupNames map[int64]string
	// Home is optional; used only if the site enables home mounts.
	Home string
}

var (
	// ErrUnmapped: the provider has no identity for this pool user (failure F1).
	ErrUnmapped = errors.New("identity: unmapped")
	// ErrInvalid: the provider returned an identity that fails validation.
	ErrInvalid = errors.New("identity: invalid mapping")
	// ErrProviderUnavailable: provider could not be reached; fail closed (F9).
	ErrProviderUnavailable = errors.New("identity: provider unavailable")
)

// Provider resolves pool identities to site identities.
// Implementations: static (Phase 1 default), ldap, accountAPI.
type Provider interface {
	// Resolve returns the site identity or one of ErrUnmapped, ErrInvalid,
	// ErrProviderUnavailable (possibly wrapped).
	Resolve(ctx context.Context, id PoolIdentity) (SiteIdentity, error)
	// Health is used by preflight.
	Health(ctx context.Context) error
	// Version identifies the map/provider state, recorded in the site audit log.
	Version() string
}
