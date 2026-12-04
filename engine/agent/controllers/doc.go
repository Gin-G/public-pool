// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package controllers — site-side reconcilers for engine CRDs (SiteOffer, WorkOrder).
//
// Phase 0 skeleton: no business logic yet.
//
// TODO: SiteOffer reconciler (values + preflight → advertised capabilities),
// WorkOrder reconciler (dispatch by payloadType to registered product handlers,
// mirror status to the hub). Product controllers (Session, DatasetMount,
// UserEnvironment) plug in as handlers and live under product/.
//
// Design: docs/architecture.md §4, docs/adr/0010-chart-structure-and-crds.md
//
// Boundary: this package is part of the generic engine and must never import
// github.com/Gin-G/public-pool-src/product/... (ADR-0001).
package controllers
