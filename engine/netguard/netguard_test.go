// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package netguard

import (
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/Gin-G/public-pool-src/engine/config"
)

func TestValidate(t *testing.T) {
	ok := []config.AllowedNetwork{
		{Name: "hpc-login", CIDR: "128.117.0.0/24", Ports: []config.NetworkPort{{Port: 22}}},
		{Name: "lab nfs", CIDR: "10.20.0.0/16", Ports: []config.NetworkPort{{Port: 2049, Protocol: "UDP"}, {Port: 6000, EndPort: 6010}}},
		{Name: "v6", CIDR: "2001:470::/32"},
	}
	for _, n := range ok {
		if err := Validate(n); err != nil {
			t.Errorf("%s: %v", n.Name, err)
		}
	}
	bad := []config.AllowedNetwork{
		{Name: "", CIDR: "10.0.0.0/8"},
		{Name: "x", CIDR: "not-a-cidr"},
		{Name: "x", CIDR: "0.0.0.0/0"},
		{Name: "x", CIDR: "::/0"},
		{Name: "metadata", CIDR: "169.254.169.254/32"},
		{Name: "loopback", CIDR: "127.0.0.1/32"},
		{Name: "mapped", CIDR: "::ffff:10.0.0.0/104"},
		{Name: "x", CIDR: "10.0.0.0/8", Ports: []config.NetworkPort{{Port: 0}}},
		{Name: "x", CIDR: "10.0.0.0/8", Ports: []config.NetworkPort{{Port: 22, EndPort: 21}}},
		{Name: "x", CIDR: "10.0.0.0/8", Ports: []config.NetworkPort{{Port: 22, Protocol: "ICMP"}}},
	}
	for _, n := range bad {
		if err := Validate(n); err == nil {
			t.Errorf("%+v: accepted", n)
		}
	}
}

func TestCheckAllowed(t *testing.T) {
	p := config.SessionNetworkPolicy{DenyCIDRs: []string{"203.0.0.0/16"}}
	cluster := []netip.Addr{netip.MustParseAddr("10.42.0.7"), netip.MustParseAddr("10.43.0.1")}
	n := func(cidr string) []config.AllowedNetwork { return []config.AllowedNetwork{{Name: "n", CIDR: cidr}} }
	if err := CheckAllowed(n("10.20.0.0/24"), p, cluster, nil); err != nil {
		t.Fatal(err)
	}
	for cidr, why := range map[string]string{"10.0.0.0/8": "contains the cluster", "203.0.5.0/24": "overlaps denyCIDRs"} {
		if err := CheckAllowed(n(cidr), p, cluster, nil); err == nil {
			t.Errorf("%s (%s): accepted", cidr, why)
		}
	}
	if err := CheckAllowed(n("10.20.0.0/24"), p, cluster, []string{}); err == nil {
		t.Error("empty within must refuse everything")
	}
	if err := CheckAllowed(n("10.20.1.0/24"), p, cluster, []string{"10.20.0.0/16"}); err != nil {
		t.Error(err)
	}
}

func TestWithinAndDenied(t *testing.T) {
	if !Within("10.20.1.0/24", []string{"10.20.0.0/16"}) || Within("10.20.0.0/15", []string{"10.20.0.0/16"}) || Within("10.20.1.0/24", nil) {
		t.Error("Within")
	}
	for _, a := range []string{"10.96.0.1", "172.20.0.5", "192.168.1.10", "100.64.3.4", "169.254.169.254", "127.0.0.1", "fd00::1", "fe80::1", "::ffff:10.0.0.1"} {
		if !Denied(netip.MustParseAddr(a), nil) {
			t.Errorf("%s not denied", a)
		}
	}
	if Denied(netip.MustParseAddr("8.8.8.8"), nil) || !Denied(netip.MustParseAddr("8.8.8.8"), []string{"8.8.0.0/16"}) {
		t.Error("extra deny")
	}
}

func TestEgressShape(t *testing.T) {
	p := config.Defaults().Platform.NetworkPolicy.Sessions
	rules, err := Egress(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 2 || rules[1].To[0].IPBlock.CIDR != "0.0.0.0/0" || rules[1].To[1].IPBlock.CIDR != "::/0" {
		t.Fatalf("%+v", rules)
	}
	// Except entries must be strict subsets of their block, judged as the API
	// server does (net.ParseCIDR, which reads ::ffff:a.b.c.d as IPv4).
	for _, peer := range rules[1].To {
		_, block, _ := net.ParseCIDR(peer.IPBlock.CIDR)
		bones, _ := block.Mask.Size()
		for _, e := range peer.IPBlock.Except {
			ip, ex, err := net.ParseCIDR(e)
			eones, _ := ex.Mask.Size()
			if err != nil || (ip.To4() != nil) != (block.IP.To4() != nil) || !block.Contains(ex.IP) || eones <= bones {
				t.Errorf("%s in %s", e, block)
			}
		}
	}
	p.Internet = false
	if rules, _ := Egress(p, nil); len(rules) != 1 {
		t.Fatalf("internet off: %+v", rules)
	}
	// A site's own IPv4-mapped deny range becomes the IPv4 range it maps.
	rules, err = Egress(config.SessionNetworkPolicy{Internet: true, DenyCIDRs: []string{"::ffff:198.51.0.0/112"}}, nil)
	if err != nil || !slices.Contains(rules[1].To[0].IPBlock.Except, "198.51.0.0/16") || slices.ContainsFunc(rules[1].To[1].IPBlock.Except, func(e string) bool { return strings.Contains(e, ".") }) {
		t.Errorf("mapped deny range: %v %+v", err, rules)
	}
	if _, err := Egress(config.SessionNetworkPolicy{Internet: true, DenyCIDRs: []string{"0.0.0.0/0"}}, nil); err == nil {
		t.Error("deny-all CIDR accepted")
	}
}
