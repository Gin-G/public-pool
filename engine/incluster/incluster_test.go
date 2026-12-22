// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package incluster

import "testing"

func TestHost(t *testing.T) {
	for host, want := range map[string]bool{
		"pp-openbao.public-pool.svc":               true,
		"pp-openbao.public-pool.svc.cluster.local": true,
		"PP-OPENBAO.public-pool.SVC":               true,
		"x.svc.evil.example":                       false,
		"x.y.svc.evil.example":                     false,
		"evil.example/x.y.svc":                     false,
		"x.svc":                                    false, // no namespace
		"a.b.c.svc":                                false,
		"openbao":                                  false,
		"vault.example.org":                        false,
		"10.43.0.10":                               false,
		"":                                         false,
	} {
		if got := Host(host); got != want {
			t.Errorf("%q: %v, want %v", host, got, want)
		}
	}
	if !HostIn("pp-db-rw.public-pool", "public-pool") || HostIn("pp-db-rw.other", "public-pool") || HostIn("db.example.org", "example.org") {
		t.Error("HostIn")
	}
}
