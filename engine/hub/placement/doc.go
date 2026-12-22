// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package placement — filter/score framework over site offers.
//
// (design) Empty: today a person picks the site on the launch pages, which
// list only sites that are Ready, offer the app, and let them in. The engine
// would ship generic filters (flavor, capability, capacity) and the product
// register its own.
//
// Design: docs/architecture.md §3, docs/adr/0001-engine-product-boundary.md
//
// Boundary: this package is part of the generic engine and must never import
// github.com/Gin-G/public-pool/product/... (ADR-0001).
package placement
