// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package identity maps a pool identity (OIDC sub) to a site POSIX identity.
//
// Two providers are built: static (a map the site maintains) and allocate
// (each person gets a uid of their own on first launch, for sites whose users
// have no accounts there). Guide: docs/identity-mapping.md §4.
// Decision: docs/adr/0004-identity-mapping-provider.md.
//
// TODO(ADR-0004): result cache (cacheTTL).
package identity

import (
	"context"
	"errors"
)

// PoolIdentity is the hub-side identity carried in a session work order.
type PoolIdentity struct {
	// Sub is the OIDC subject from the pool's OIDC provider.
	Sub string
	// Claims are the login claims the site asked for
	// (engine.site.policy.requiredClaims), read from the ID token the agent
	// verified; without that, "email" is the hub's hint. Hints only; never
	// keys. Which claims exist depends on the identity provider.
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
// Implementations: static, allocate.
type Provider interface {
	// Resolve returns the site identity or one of ErrUnmapped, ErrInvalid,
	// ErrProviderUnavailable (possibly wrapped).
	Resolve(ctx context.Context, id PoolIdentity) (SiteIdentity, error)
	// Health is used by preflight.
	Health(ctx context.Context) error
	// Version identifies the map/provider state, recorded in the site audit log.
	Version() string
}
