// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package registry — generic published resources (site, kind, generation).
//
// (design) Empty. Sites, offers and their last contact are kept by
// engine/hub/store and engine/hub/workorders today; the `lost` state
// (engine.hub.siteLostAfter) isn't computed.
//
// Design: docs/architecture.md §3, docs/adr/0011-hub-database.md
//
// Boundary: this package is part of the generic engine and must never import
// github.com/Gin-G/public-pool/product/... (ADR-0001).
package registry
