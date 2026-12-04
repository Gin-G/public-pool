// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package preflight

import "github.com/Gin-G/public-pool-src/engine/config"

// Extensions lets a product add CRDs and permissions to the engine's checks
// without the engine importing it (ADR-0001). Products register their own
// checks on the Registry after RegisterEngine.
type Extensions struct {
	CRDs        []CRD
	Permissions []Permission
}

// RegisterEngine registers the engine checks implemented so far, in run order.
//
// Not implemented yet (install/docs/preflight.md): PF-GATEWAY, PF-CERT-ISSUER,
// PF-SESSION-ROUTE, PF-HUB-REACHABLE, PF-TUNNEL, PF-DNS, PF-REGISTRY-PULL,
// PF-QUOTA. PF-SESSION-EGRESS checks addresses statically; a live
// probe from a session-pattern pod is a later step.
func RegisterEngine(r *Registry, v config.Values, ext Extensions) {
	r.MustRegister(
		checkK8sVersion(),
		checkCRDs(append(append([]CRD{}, EngineCRDs...), ext.CRDs...)),
		checkRBAC(concat(EnginePermissions, ext.Permissions)),
		checkStorageClass(),
		checkStorageProvision(),
		checkIngressClass(),
		checkNetworkPolicy(),
		checkSessionEgress(),
		checkPodSecurity(),
		checkAdmissionFence(),
	)
}
