// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Command public-pool is the operator/admin CLI.
//
// Planned subcommands (stubs; map 1:1 to engine API operations).
// Not built yet: today the hub console does invitations and approvals (ADR-0014).
//
//	login                                  OIDC device login for the operator (ADR-0014)
//	invite create --site NAME --for EMAIL  createInvitation for one person; nothing secret is printed
//	invite list | invite revoke ID         listInvitations / revokeInvitation
//	site list | site get NAME              listSites / getSite
//	site approve NAME                      approveSite (always explicit; no auto-approve)
//	site reject | suspend | revoke NAME    rejectSite / suspendSite / revokeSite
//
//	hosting list | approve ID | decline ID listHostingRequests / decideHostingRequest
//
//	site quick-join                        site admin: install k3s if needed, run the setup wizard, install, join (ADR-0013)
//	site setup [--answers FILE]            setup wizard only (127.0.0.1 + one-time token), writes a values file
//	site leave                             leavePool, uninstall the release, optionally remove k3s it installed
//
//	recovery-key init --out DIR            create the OFFLINE recovery key (ADR-0012); prints the public half
//	recovery-key revoke --kid ID...        sign a recovery statement revoking hub signing keys (emergency)
//	identity resolve SUB                   site-side dry-run of the identity map (product, ADR-0004)
//
// Lives in top-level cmd/ so it can compose engine and product commands (ADR-0001).
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "public-pool: not built yet; use the hub console")
	os.Exit(1)
}
