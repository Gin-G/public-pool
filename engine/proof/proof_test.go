// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package proof

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var bases = []string{"https://pool-agents.example.org"}

func signed(t *testing.T, method, target string, at time.Time) (*Verified, error) {
	t.Helper()
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	p, err := Sign(key, method, target, at)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(method, "/engine/v1/enrollments", nil)
	r.Header.Set(Header, p)
	v, err := Verify(r, bases, time.Now())
	if err == nil {
		want, _ := Thumbprint(PublicJWK(key))
		if v.Thumbprint != want {
			t.Fatalf("thumbprint %s, want %s", v.Thumbprint, want)
		}
	}
	return v, err
}

func TestVerify(t *testing.T) {
	now := time.Now()
	ok := "https://pool-agents.example.org/engine/v1/enrollments"
	cases := []struct {
		name, method, target string
		at                   time.Time
		wantErr              string
	}{
		{"valid", "POST", ok, now, ""},
		{"query ignored", "POST", ok + "?x=1", now, ""},
		{"host case ignored", "POST", "https://POOL-AGENTS.Example.org/engine/v1/enrollments", now, ""},
		{"wrong method", "GET", ok, now, "htm"},
		{"wrong host", "POST", "https://evil.example.org/engine/v1/enrollments", now, "htu"},
		{"wrong path", "POST", "https://pool-agents.example.org/engine/v1/other", now, "htu"},
		{"too old", "POST", ok, now.Add(-2 * time.Minute), "iat"},
		{"from the future", "POST", ok, now.Add(2 * time.Minute), "iat"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The request is always POST; "wrong method" signs GET.
			key, _ := NewKey()
			p, err := Sign(key, c.method, c.target, c.at)
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("POST", "/engine/v1/enrollments", nil)
			r.Header.Set(Header, p)
			_, err = Verify(r, bases, now)
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
				t.Fatalf("error %v, want one mentioning %q", err, c.wantErr)
			}
		})
	}
}

func TestVerifyRejectsTampering(t *testing.T) {
	key, _ := NewKey()
	p, _ := Sign(key, "POST", "https://pool-agents.example.org/engine/v1/enrollments", time.Now())
	parts := strings.Split(p, ".")
	other, _ := NewKey()
	q, _ := Sign(other, "POST", "https://pool-agents.example.org/engine/v1/x", time.Now())
	// Header and signature from p, payload from q.
	forged := parts[0] + "." + strings.Split(q, ".")[1] + "." + parts[2]
	for name, h := range map[string][]string{
		"forged payload": {forged},
		"missing":        nil,
		"two headers":    {p, p},
		"garbage":        {"not.a.jwt"},
	} {
		r := httptest.NewRequest("POST", "/engine/v1/enrollments", nil)
		for _, v := range h {
			r.Header.Add(Header, v)
		}
		if _, err := Verify(r, bases, time.Now()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPrivateRoundTrip(t *testing.T) {
	key, _ := NewKey()
	data, err := MarshalPrivate(key)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParsePrivate(data)
	if err != nil || !back.Equal(key) {
		t.Fatalf("round trip failed: %v", err)
	}
	if _, err := signed(t, "POST", "https://pool-agents.example.org/engine/v1/enrollments", time.Now()); err != nil {
		t.Fatal(err)
	}
}
