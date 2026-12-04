// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package preflight

import (
	"context"
	"net/netip"
	"strings"

	"github.com/Gin-G/public-pool-src/engine/netguard"
)

// checkSessionEgress (PF-SESSION-EGRESS, ADR-0023): every address this
// cluster is known to use (the agent's pod IP, the kube-apiserver Service,
// node addresses when readable) is denied to sessions, and no allowed
// network contains one. A failure means sessions could reach the cluster, so
// the site runs none. With platform.networkPolicy.enabled false it fails too.
func checkSessionEgress() Check {
	return Check{
		ID:        "PF-SESSION-EGRESS",
		Severity:  Gating,
		Gates:     []string{"all sessions"},
		DependsOn: []string{"PF-K8S-VERSION"},
		Run: func(ctx context.Context, env *Env) Outcome {
			np := env.Values.Platform.NetworkPolicy
			if !np.Enabled {
				return Fail("NetworkPolicyDisabled", "platform.networkPolicy.enabled is false: sessions can't run without NetworkPolicy, so this site takes none until it is true")
			}
			s := np.Sessions
			addrs := netguard.ClusterAddrs(ctx, env.Kube)
			if len(addrs) == 0 {
				return Fail("NoClusterAddresses", "no cluster address is known (POD_IP and KUBERNETES_SERVICE_HOST are unset), so egress can't be verified")
			}
			var open []string
			for _, a := range addrs {
				if !netguard.Denied(a, s.DenyCIDRs) {
					open = append(open, a.String())
				}
			}
			if len(open) > 0 {
				return Fail("ClusterReachable", "sessions could reach this cluster at %s: add its pod, Service and node ranges to platform.networkPolicy.sessions.denyCIDRs", strings.Join(open, ", "))
			}
			if err := netguard.CheckAllowed(s.AllowedNetworks, s, addrs, nil); err != nil {
				return Fail("AllowedNetworkInvalid", "%v", err)
			}
			for _, w := range s.HubAllowedWithin {
				for _, a := range addrs {
					if p, err := netip.ParsePrefix(w); err == nil && p.Contains(a) {
						return Fail("HubRangeContainsCluster", "hubAllowedWithin %s contains %s, an address of this cluster", w, a)
					}
				}
			}
			return Pass("ClusterDenied", "%d cluster addresses are denied to sessions; %d allowed networks", len(addrs), len(s.AllowedNetworks))
		},
	}
}
