// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package placement — filter/score framework over site offers.
//
// Phase 0 skeleton: no business logic yet.
//
// TODO(ADR-0001): Filter and Score plugin interfaces. Engine ships generic
// filters (site active, flavor offered, capability offered, capacity); product
// registers data-locality and identity-mappability filters.
//
// Design: docs/architecture.md §3, docs/adr/0001-engine-product-boundary.md
//
// Boundary: this package is part of the generic engine and must never import
// github.com/Gin-G/public-pool-src/product/... (ADR-0001).
package placement
