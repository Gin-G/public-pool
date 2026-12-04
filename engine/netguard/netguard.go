// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package netguard decides where session pods may connect (ADR-0023 §2).
//
// Sessions never reach the cluster they run on: every private, shared,
// loopback, link-local, multicast and reserved range is always denied
// (AlwaysDenied), plus the site's own denyCIDRs. DNS goes only to the
// cluster DNS pods. The public internet is open unless the site closes it.
// Site admins reopen specific ranges (e.g. HPC login nodes on 22/TCP) with
// allowed networks; none may contain one of the cluster's own addresses.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package netguard

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"

	"github.com/Gin-G/public-pool-src/engine/config"
)

// AlwaysDenied are never reachable from sessions through the internet rule.
// Clusters almost always address pods, Services and nodes from these ranges,
// so denying them all closes the cluster without knowing its CIDRs.
var AlwaysDenied = []string{
	// IPv4
	"0.0.0.0/8",       // "this" network
	"10.0.0.0/8",      // private
	"100.64.0.0/10",   // shared address space (CGNAT; some CNIs, Tailscale)
	"127.0.0.0/8",     // loopback
	"169.254.0.0/16",  // link-local, incl. cloud metadata and NodeLocal DNS
	"172.16.0.0/12",   // private
	"192.0.0.0/24",    // IETF protocol assignments
	"192.0.2.0/24",    // documentation
	"192.168.0.0/16",  // private
	"198.18.0.0/15",   // benchmarking
	"198.51.100.0/24", // documentation
	"203.0.113.0/24",  // documentation
	"224.0.0.0/4",     // multicast
	"240.0.0.0/4",     // reserved, broadcast
	// IPv6
	"::/127",         // unspecified, loopback
	"::ffff:0:0/96",  // IPv4-mapped
	"64:ff9b::/96",   // NAT64 (reaches IPv4 private ranges through a gateway)
	"64:ff9b:1::/48", // local-use NAT64
	"100::/64",       // discard
	"2001:db8::/32",  // documentation
	"fc00::/7",       // unique local
	"fe80::/10",      // link-local
	"ff00::/8",       // multicast
}

// neverAllowed may not be reopened by an allowed network: there is nothing a
// session should reach there (loopback, link-local incl. metadata, multicast,
// reserved). Private ranges may be reopened, e.g. for HPC login nodes.
var neverAllowed = []string{
	"0.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "224.0.0.0/4", "240.0.0.0/4",
	"::/127", "::ffff:0:0/96", "fe80::/10", "ff00::/8",
}

var namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,62}$`)

// Validate checks one allowed network's shape and that it doesn't reopen a
// range no session may reach. It does not know the cluster's addresses; see
// CheckAllowed.
func Validate(n config.AllowedNetwork) error {
	if !namePattern.MatchString(n.Name) {
		return fmt.Errorf("allowed network name %q: 1-63 letters, digits, spaces, '.', '_' or '-'", n.Name)
	}
	p, err := parsePrefix(n.CIDR)
	if err != nil {
		return fmt.Errorf("allowed network %q: %w", n.Name, err)
	}
	if p.Bits() == 0 {
		return fmt.Errorf("allowed network %q: %s is every address; use internet: true for the public internet", n.Name, n.CIDR)
	}
	for _, bad := range neverAllowed {
		if overlaps(p, netip.MustParsePrefix(bad)) {
			return fmt.Errorf("allowed network %q: %s overlaps %s, which sessions may never reach", n.Name, n.CIDR, bad)
		}
	}
	for _, port := range n.Ports {
		if port.Port < 1 || port.Port > 65535 {
			return fmt.Errorf("allowed network %q: port %d out of range", n.Name, port.Port)
		}
		if port.EndPort != 0 && (port.EndPort < port.Port || port.EndPort > 65535) {
			return fmt.Errorf("allowed network %q: endPort %d must be between port and 65535", n.Name, port.EndPort)
		}
		switch strings.ToUpper(port.Protocol) {
		case "", "TCP", "UDP", "SCTP":
		default:
			return fmt.Errorf("allowed network %q: protocol %q (TCP, UDP or SCTP)", n.Name, port.Protocol)
		}
	}
	return nil
}

// CheckAllowed validates allowed networks against the site's config and its
// cluster's own addresses: each must be valid, must not overlap denyCIDRs,
// and must not contain a cluster address. within, if non-nil, is the set of
// ranges entries must fall inside (hub-set entries: hubAllowedWithin).
func CheckAllowed(nets []config.AllowedNetwork, p config.SessionNetworkPolicy, clusterAddrs []netip.Addr, within []string) error {
	for _, n := range nets {
		if err := Validate(n); err != nil {
			return err
		}
		pfx, _ := parsePrefix(n.CIDR)
		for _, d := range p.DenyCIDRs {
			dp, err := parsePrefix(d)
			if err != nil {
				return fmt.Errorf("denyCIDRs %q: %w", d, err)
			}
			if overlaps(pfx, dp) {
				return fmt.Errorf("allowed network %q: %s overlaps denyCIDRs entry %s", n.Name, n.CIDR, d)
			}
		}
		for _, a := range clusterAddrs {
			if pfx.Contains(a) {
				return fmt.Errorf("allowed network %q: %s contains %s, an address of this cluster", n.Name, n.CIDR, a)
			}
		}
		if within != nil && !Within(n.CIDR, within) {
			return fmt.Errorf("allowed network %q: %s is outside the ranges this site lets the hub open (hubAllowedWithin)", n.Name, n.CIDR)
		}
	}
	return nil
}

// Within reports whether cidr lies entirely inside one of scopes.
func Within(cidr string, scopes []string) bool {
	p, err := parsePrefix(cidr)
	if err != nil {
		return false
	}
	for _, s := range scopes {
		sp, err := parsePrefix(s)
		if err == nil && sp.Bits() <= p.Bits() && sp.Contains(p.Addr()) {
			return true
		}
	}
	return false
}

// Denied reports whether addr is covered by the always-denied ranges or extra.
func Denied(addr netip.Addr, extra []string) bool {
	addr = addr.Unmap()
	for _, c := range slices.Concat(AlwaysDenied, extra) {
		if p, err := parsePrefix(c); err == nil && p.Contains(addr) {
			return true
		}
	}
	return false
}

// Egress builds a session namespace's egress rules: DNS to the cluster DNS
// pods, the public internet (if enabled) minus every denied range, and each
// allowed network on its ports.
func Egress(p config.SessionNetworkPolicy, allowed []config.AllowedNetwork) ([]networkingv1.NetworkPolicyEgressRule, error) {
	udp, tcp := corev1.ProtocolUDP, corev1.ProtocolTCP
	dnsPort := intstr.FromInt32(53)
	dnsNS := p.DNS.Namespace
	if dnsNS == "" {
		dnsNS = "kube-system"
	}
	dnsPods := p.DNS.PodLabels
	if len(dnsPods) == 0 {
		dnsPods = map[string]string{"k8s-app": "kube-dns"}
	}
	rules := []networkingv1.NetworkPolicyEgressRule{{
		To: []networkingv1.NetworkPolicyPeer{{
			NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": dnsNS}},
			PodSelector:       &metav1.LabelSelector{MatchLabels: dnsPods},
		}},
		Ports: []networkingv1.NetworkPolicyPort{{Protocol: &udp, Port: &dnsPort}, {Protocol: &tcp, Port: &dnsPort}},
	}}
	if p.Internet {
		var v4, v6 []string
		for _, c := range slices.Concat(AlwaysDenied, p.DenyCIDRs) {
			pfx, err := parsePrefix(c)
			if err != nil {
				return nil, fmt.Errorf("denyCIDRs %q: %w", c, err)
			}
			if pfx.Bits() == 0 {
				return nil, fmt.Errorf("denyCIDRs %q: use internet: false to close the internet", c)
			}
			switch {
			case pfx.Addr().Is4():
				v4 = append(v4, pfx.String())
			case pfx.Addr().Is4In6():
				// The API server reads an IPv4-mapped range (::ffff:a.b.c.d/n)
				// as IPv4, so it can't be an exception to ::/0. Packets to
				// those addresses go out as IPv4 anyway: deny the IPv4 range
				// it maps, and nothing more when it maps all of IPv4 (the
				// IPv4 block's own exceptions cover that).
				if bits := pfx.Bits() - 96; bits > 0 {
					v4 = append(v4, netip.PrefixFrom(pfx.Addr().Unmap(), bits).Masked().String())
				}
			default:
				v6 = append(v6, pfx.String())
			}
		}
		rules = append(rules, networkingv1.NetworkPolicyEgressRule{To: []networkingv1.NetworkPolicyPeer{
			{IPBlock: &networkingv1.IPBlock{CIDR: "0.0.0.0/0", Except: v4}},
			{IPBlock: &networkingv1.IPBlock{CIDR: "::/0", Except: v6}},
		}})
	}
	for _, n := range allowed {
		pfx, err := parsePrefix(n.CIDR)
		if err != nil {
			return nil, fmt.Errorf("allowed network %q: %w", n.Name, err)
		}
		r := networkingv1.NetworkPolicyEgressRule{To: []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: pfx.String()}}}}
		for _, port := range n.Ports {
			proto := corev1.Protocol(strings.ToUpper(port.Protocol))
			if proto == "" {
				proto = corev1.ProtocolTCP
			}
			pt := intstr.FromInt32(port.Port)
			np := networkingv1.NetworkPolicyPort{Protocol: &proto, Port: &pt}
			if port.EndPort > port.Port {
				end := port.EndPort
				np.EndPort = &end
			}
			r.Ports = append(r.Ports, np)
		}
		rules = append(rules, r)
	}
	return rules, nil
}

// ClusterAddrs are addresses known to belong to this cluster: the agent's
// own pod IP (env POD_IP), the kube-apiserver Service (env
// KUBERNETES_SERVICE_HOST), and node addresses when the agent may read
// nodes. Errors reading nodes are ignored (the agent may not have the right).
func ClusterAddrs(ctx context.Context, kube kubernetes.Interface) []netip.Addr {
	var out []netip.Addr
	add := func(s string) {
		if a, err := netip.ParseAddr(strings.TrimSpace(s)); err == nil && !slices.Contains(out, a.Unmap()) {
			out = append(out, a.Unmap())
		}
	}
	for _, ip := range strings.Split(os.Getenv("POD_IPS"), ",") {
		add(ip)
	}
	add(os.Getenv("POD_IP"))
	add(os.Getenv("KUBERNETES_SERVICE_HOST"))
	if kube != nil {
		if nodes, err := kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{}); err == nil {
			for _, n := range nodes.Items {
				for _, a := range n.Status.Addresses {
					if a.Type == corev1.NodeInternalIP || a.Type == corev1.NodeExternalIP {
						add(a.Address)
					}
				}
			}
		}
	}
	return out
}

func parsePrefix(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(strings.TrimSpace(s))
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%q is not a CIDR", s)
	}
	return p.Masked(), nil
}

func overlaps(a, b netip.Prefix) bool { return a.Overlaps(b) }
