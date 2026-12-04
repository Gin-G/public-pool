// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Command public-pool-agent is the Public Pool site agent.
//
// Subcommands:
//
//	run        join if needed, then keep running (later: offers, work orders, tunnel)
//	join       print a join code for the site admin to confirm at the hub's /join
//	           page, then wait for the pool operator's explicit approval
//	           (install/docs/site-enrollment.md, ADR-0002, ADR-0014)
//	preflight  run runtime checks and exit non-zero on failure (install/docs/preflight.md)
//
// TODO(ADR-0006): CLI framework choice. Stdlib only for now.
// This main lives in the top-level cmd/ because it composes the engine agent
// runtime (engine/agent) with product plug-ins (product/identity,
// product/sessions/native, dataset preflight checks). cmd/ may import both;
// engine/ may never import product/ (ADR-0001).
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: public-pool-agent run|join|preflight")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "preflight":
		os.Exit(runPreflight(os.Args[2:], os.Stdout, os.Stderr))
	case "join":
		os.Exit(runJoin(os.Args[2:], os.Stderr, false))
	case "run":
		os.Exit(runJoin(os.Args[2:], os.Stderr, true))
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", os.Args[1])
		os.Exit(2)
	}
}
