// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package tunnel — hub side of the agent-initiated reverse tunnel.
//
// Agents open one outbound WebSocket (yamux inside); the hub serves each
// session at /s/<route>/ on its own site's host through it (ADR-0003,
// ADR-0018, ADR-0029), only for the login that owns the session (ADR-0023).
//
// A tunnel lives in the memory of the hub replica the agent reached. The
// other replicas find that one in the database and open their streams
// through it (replicas.go, ADR-0038).
//
// Boundary: this package is part of the generic engine and must never import
// github.com/Gin-G/public-pool/product/... (ADR-0001).
package tunnel
