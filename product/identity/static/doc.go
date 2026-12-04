// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package static implements the static identity-map provider (Phase 1 default).
//
// Reads a StaticIdentityMap (public-pool.io/v1alpha1) from the ConfigMap or
// Secret referenced by publicPool.identityMapping.static.ref. Format:
// examples/identity-map.yaml, install/docs/identity-mapping.md §4.1.
//
// Implemented: parse (strict) and validate (static.go), and Resolve.
// TODO(ADR-0004): keep the last valid map if a new one fails validation; watch
// the ConfigMap for changes; the passwd/group overlay renderer.
package static
