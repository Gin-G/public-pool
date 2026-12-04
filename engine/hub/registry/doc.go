// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package registry — sites, offers, and generic published resources.
//
// Phase 0 skeleton: no business logic yet.
//
// TODO(ADR-0011): persistence for sites, SiteOffer projections, and published
// resource sets keyed by (site, kind, generation). Product registers kinds and
// validators (e.g. datasets); the engine stores items opaquely.
// TODO: site liveness (engine.hub.siteLostAfter) → state lost.
//
// Design: docs/architecture.md §3, docs/adr/0011-hub-database.md
//
// Boundary: this package is part of the generic engine and must never import
// github.com/Gin-G/public-pool-src/product/... (ADR-0001).
package registry
