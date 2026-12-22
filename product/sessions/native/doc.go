// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package native is the built-in launch backend: Public Pool's own session pod.
//
// It turns an accepted session.v1 order into a namespace, a NetworkPolicy, a
// pod and a Service, rendered here from the site's own templates (ADR-0034);
// the order never carries a pod spec. It also builds the site's offer, stops
// sessions, and reaps those that ran out of time or ended (ADR-0033). The
// admission fence in the chart mirrors what this package creates (ADR-0028
// §2): change one and you change the other.
//
// The person's settings files (ADR-0039) are written into the empty home by an
// init container with the session's own image and restrictions.
//
// (design) The auth-proxy sidecar and a Session reconciler: the agent creates
// pods directly.
//
// Guide: docs/sessions.md.
package native
