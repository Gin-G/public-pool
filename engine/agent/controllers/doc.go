// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package controllers — site-side reconcilers for engine CRDs (SiteOffer, WorkOrder).
//
// (design) Empty: the agent publishes its offer and carries out orders
// directly, and writes none of these objects. A product controller for
// Session would plug in as a handler under product/.
//
// Design: docs/architecture.md §4, docs/adr/0010-chart-structure-and-crds.md
//
// Boundary: this package is part of the generic engine and must never import
// github.com/Gin-G/public-pool/product/... (ADR-0001).
package controllers
