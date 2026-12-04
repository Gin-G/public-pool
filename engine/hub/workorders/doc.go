// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package workorders — offers, work orders, and session routes (ADR-0016).
//
// Every order is signed when it is created, with the hub's key in OpenBao
// (engine/orderjws, ADR-0023), and stored signed: the site verifies it and
// acts on the signed claims only. Launch orders carry the owner's ID token.
// Work orders carry intent, never pod specs.
//
// Boundary: this package is part of the generic engine and must never import
// product/... (ADR-0001).
package workorders
