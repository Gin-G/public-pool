// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package preflight — checks that a site is fit to run sessions, shared by the
// agent and its preflight subcommand.
//
// Checks have stable IDs (PF-...) and run at start and periodically. Only a
// site whose blocking and gating checks all pass is Ready, and only a Ready
// site runs sessions (ADR-0026). The product adds its own checks
// (product/checks). docs/preflight.md lists them, and marks the ones
// not built yet.
//
// Boundary: this package is part of the generic engine and must never import
// github.com/Gin-G/public-pool/product/... (ADR-0001).
package preflight
