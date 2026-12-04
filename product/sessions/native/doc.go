// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package native is the built-in launch backend: Public Pool's own session pod.
//
// Phase 0 skeleton. Design: install/docs/sessions.md. Other backends (Coder, Open
// OnDemand) would implement the same adapter interface later
// (docs/adr/0009-future-launch-backends.md).
//
// TODO: Session reconciler: namespace (tenancy provider), identity resolve,
// DatasetMount checks, UserEnvironment init, render pod-template.yaml, Service,
// route (ingress / gatewayAPI / hubTunnel, ADR-0003), idle + max-lifetime
// enforcement, status back to the WorkOrder.
// TODO(ADR-0007): interface containers for terminal and code-server first.
package native
