// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package tunnel — hub side of the agent-initiated reverse tunnel.
//
// Phase 0 skeleton: no business logic yet.
//
// TODO(ADR-0003): accept agent tunnels (openTunnel), route per-workload hosts
// to the owning site's tunnel, TLS termination model, backpressure, and
// behavior when a site vanishes. Core, not optional (Phase 2 Codespaces sites).
//
// Design: docs/adr/0003-session-ingress.md
//
// Boundary: this package is part of the generic engine and must never import
// github.com/Gin-G/public-pool-src/product/... (ADR-0001).
package tunnel
