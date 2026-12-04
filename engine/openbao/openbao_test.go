// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package openbao

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Gin-G/public-pool-src/engine/keys"
	"github.com/Gin-G/public-pool-src/engine/orderjws"
)

// fakeBao plays OpenBao: Kubernetes/JWT login and a Transit ed25519 key.
type fakeBao struct {
	mu         sync.Mutex
	versions   []ed25519.PrivateKey
	logins     int
	exportable bool
	revoke     bool // the next call with a token answers 403
}

func (f *fakeBao) rotate() {
	_, k, _ := ed25519.GenerateKey(rand.Reader)
	f.mu.Lock()
	f.versions = append(f.versions, k)
	f.mu.Unlock()
}

func (f *fakeBao) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.URL.Path == "/v1/auth/kubernetes/login":
		var in struct{ Role, JWT string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Role != "rp-hub" || in.JWT != "sa-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		f.logins++
		write(map[string]any{"auth": map[string]any{"client_token": fmt.Sprintf("tok-%d", f.logins), "lease_duration": 3600}})
		return
	case r.Header.Get("X-Vault-Token") != fmt.Sprintf("tok-%d", f.logins) || f.revoke:
		f.revoke = false
		w.WriteHeader(http.StatusForbidden)
		write(map[string]any{"errors": []string{"permission denied"}})
		return
	case r.Method == http.MethodGet && r.URL.Path == "/v1/transit/keys/hub-signing":
		ks := map[string]any{}
		for i, k := range f.versions {
			ks[fmt.Sprint(i+1)] = map[string]any{"public_key": base64.StdEncoding.EncodeToString(k.Public().(ed25519.PublicKey))}
		}
		write(map[string]any{"data": map[string]any{"type": "ed25519", "exportable": f.exportable, "min_available_version": 1, "keys": ks}})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/transit/sign/hub-signing":
		var in struct {
			Input      string `json:"input"`
			KeyVersion int    `json:"key_version"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		msg, _ := base64.StdEncoding.DecodeString(in.Input)
		sig := ed25519.Sign(f.versions[in.KeyVersion-1], msg)
		write(map[string]any{"data": map[string]any{"signature": fmt.Sprintf("vault:v%d:%s", in.KeyVersion, base64.StdEncoding.EncodeToString(sig))}})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func newTransit(t *testing.T, f *fakeBao) *Transit {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	tok := filepath.Join(t.TempDir(), "token")
	_ = os.WriteFile(tok, []byte("sa-token\n"), 0o600)
	tr, err := New(Config{Address: strings.Replace(srv.URL, "127.0.0.1", "rp-openbao.public-pool.svc", 1), Key: "hub-signing",
		AuthMount: "kubernetes", Role: "rp-hub", TokenFile: tok}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	tr.cfg.Address = srv.URL // the test server, after validation of the in-cluster form
	return tr
}

func TestTransitSignsAndRotates(t *testing.T) {
	ctx := context.Background()
	f := &fakeBao{}
	f.rotate()
	tr := newTransit(t, f)
	pinned, err := tr.Keys(ctx)
	if err != nil || len(pinned) != 1 {
		t.Fatalf("%v %v", pinned, err)
	}
	jws, err := orderjws.Sign(ctx, tr, orderjws.Claims{Audience: "s", ID: "1", Type: "t", Owner: "o"}, nowish())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := orderjws.Verify(jws, pinned, "s", nowish()); err != nil {
		t.Fatal(err)
	}
	// OpenBao rotates: new signatures use v2, endorsed by v1.
	f.rotate()
	tr.mu.Lock()
	tr.keysAt = tr.keysAt.Add(-KeysCacheFor)
	tr.mu.Unlock()
	cur, _ := tr.Current(ctx)
	if cur.Version != 2 {
		t.Fatalf("current: %+v", cur)
	}
	set, err := orderjws.Publish(ctx, tr)
	if err != nil {
		t.Fatal(err)
	}
	if got := orderjws.Extend(pinned, set); len(got) != 2 {
		t.Fatalf("trust after rotation: %d", len(got))
	}
	// A revoked token: sign in again, once.
	f.mu.Lock()
	f.revoke = true
	f.mu.Unlock()
	if _, err := tr.Sign(ctx, 2, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if f.logins != 2 {
		t.Fatalf("logins: %d", f.logins)
	}
}

func TestRefusesExportableKey(t *testing.T) {
	f := &fakeBao{exportable: true}
	f.rotate()
	if _, err := newTransit(t, f).Keys(context.Background()); err == nil || !strings.Contains(err.Error(), "exportable") {
		t.Fatalf("exportable key accepted: %v", err)
	}
}

func TestConfig(t *testing.T) {
	base := Config{Key: "k", AuthMount: "jwt", Role: "r", TokenFile: "/t"}
	for addr, ok := range map[string]bool{
		"https://bao.example.edu":                              true,
		"http://rp-openbao.public-pool.svc:8200":               true,
		"http://bao.example.edu:8200":                          false,
		"http://x.svc.evil.example:8200":                       false, // ADR-0027 §3: look-alikes
		"http://rp-openbao.svc:8200":                           false,
		"http://10.43.0.10:8200":                               false,
		"http://rp-openbao.public-pool.svc.cluster.local:8200": true,
		"ftp://x": false,
	} {
		c := base
		c.Address = addr
		if err := c.Validate(); (err == nil) != ok {
			t.Errorf("%s: %v", addr, err)
		}
	}
}

var _ keys.Signer = (*Transit)(nil)

func nowish() time.Time { return time.Now() }
