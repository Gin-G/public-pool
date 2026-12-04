// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package store

import "testing"

// ADR-0027 §3: a database outside the cluster needs verified TLS.
func TestCheckTransport(t *testing.T) {
	for uri, ok := range map[string]bool{
		"postgresql://app:pw@rp-db-rw.public-pool:5432/app":                        true, // CloudNativePG, same namespace
		"postgresql://app:pw@rp-db-rw.public-pool.svc:5432/app":                    true,
		"postgresql://app:pw@pg.public-pool.svc.cluster.local/app?sslmode=disable": true,
		"postgresql://app:pw@db.example.org/app?sslmode=verify-full":               true,
		"postgresql://app:pw@db.example.org/app":                                   false, // prefer: falls back to plain
		"postgresql://app:pw@db.example.org/app?sslmode=disable":                   false,
		"postgresql://app:pw@db.example.org/app?sslmode=require":                   false, // unverified
		"postgresql://app:pw@rp-db-rw.other-ns:5432/app":                           false,
		"postgresql://app:pw@x.svc.evil.example/app?sslmode=disable":               false,
	} {
		if err := CheckTransport(uri, "public-pool"); (err == nil) != ok {
			t.Errorf("%s: %v", uri, err)
		}
	}
}
