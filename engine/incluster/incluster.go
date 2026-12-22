// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package incluster says whether a host name is a Kubernetes Service inside
// the cluster. Plain (unencrypted) transport is allowed only to such hosts:
// everything that leaves the cluster uses TLS (ADR-0027 §3).
package incluster

import (
	"regexp"
	"strings"
)

var label = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// Host reports whether host (no port) is a Service's cluster DNS name:
// <service>.<namespace>.svc or <service>.<namespace>.svc.cluster.local.
// Look-alikes such as x.svc.example.org are not.
func Host(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	if rest, ok := strings.CutSuffix(h, ".svc.cluster.local"); ok {
		return serviceNS(rest)
	}
	if rest, ok := strings.CutSuffix(h, ".svc"); ok {
		return serviceNS(rest)
	}
	return false
}

// HostIn is Host, or the short form <service>.<namespace> for one of
// namespaces (as CloudNativePG writes it), resolved by the pod's DNS search
// path inside the cluster.
func HostIn(host string, namespaces ...string) bool {
	if Host(host) {
		return true
	}
	h := strings.ToLower(host)
	for _, ns := range namespaces {
		if svc, ok := strings.CutSuffix(h, "."+ns); ok && label.MatchString(ns) && label.MatchString(svc) {
			return true
		}
	}
	return false
}

func serviceNS(s string) bool {
	parts := strings.Split(s, ".")
	return len(parts) == 2 && label.MatchString(parts[0]) && label.MatchString(parts[1])
}
