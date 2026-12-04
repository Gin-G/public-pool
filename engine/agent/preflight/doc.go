// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package preflight — runtime checks shared by the agent and the preflight subcommand.
//
// Phase 0 skeleton: no business logic yet.
//
// TODO: check registry with stable IDs; engine checks (k8s version, storage
// classes provision, ingress/Gateway, issuer, NetworkPolicy enforced, hub
// reachable, DNS). Product registers its checks (dataset mount test, identity
// map loads). A capability whose check failed is never advertised.
//
// Design: install/docs/preflight.md
//
// Boundary: this package is part of the generic engine and must never import
// github.com/Gin-G/public-pool-src/product/... (ADR-0001).
package preflight
