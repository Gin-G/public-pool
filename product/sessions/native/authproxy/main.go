// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Command public-pool-auth-proxy runs as a sidecar in every session pod.
//
// It accepts the hub-issued session token once (audience = site + session,
// short TTL), exchanges it for an HttpOnly/Secure/SameSite cookie scoped to the
// per-session host, checks the revocation list from the agent, records activity
// for idle timeout, and proxies to the interface container on localhost.
// Threat model: T-4. Token format: TODO(ADR-0002/0003).
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "public-pool-auth-proxy: not implemented (Phase 0)")
	os.Exit(1)
}
