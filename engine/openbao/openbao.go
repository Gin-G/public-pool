// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package openbao signs with an Ed25519 key in OpenBao (or Vault) Transit
// (ADR-0023 §4). The key is created non-exportable by the chart's setup job;
// the hub and the agent only ask OpenBao to sign and read public keys, so the
// private key never reaches them, a Kubernetes Secret, or a person. OpenBao
// rotates it (auto_rotate_period); every version keeps verifying until it is
// retired.
//
// Pods sign in to OpenBao with their ServiceAccount token: Kubernetes auth for
// a bundled OpenBao (it asks the cluster's TokenReview API), or JWT auth for
// an existing OpenBao elsewhere (it checks the token against the cluster's
// ServiceAccount issuer keys and never calls the kube-apiserver).
//
// Boundary: engine package; must never import product/... (ADR-0001).
package openbao

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Gin-G/public-pool-src/engine/incluster"
	"github.com/Gin-G/public-pool-src/engine/keys"
)

// Config says where the key is and how to sign in.
type Config struct {
	// Address of OpenBao, e.g. http://rp-openbao.public-pool.svc:8200 or
	// https://bao.example.edu.
	Address string `json:"address"`
	// TransitMount is the Transit secrets engine's path (default "transit").
	TransitMount string `json:"transitMount"`
	// Key is the Transit key name.
	Key string `json:"key"`
	// AuthMount is the auth method's path, e.g. "kubernetes" or "jwt".
	AuthMount string `json:"authMount"`
	// Role is the auth role the pod signs in as.
	Role string `json:"role"`
	// TokenFile is the projected ServiceAccount token presented to OpenBao.
	TokenFile string `json:"tokenFile"`
	// Namespace is an OpenBao namespace (X-Vault-Namespace), if used.
	Namespace string `json:"namespace"`
	// CABundleFile is a PEM file of CAs for OpenBao's TLS, if not public.
	CABundleFile string `json:"caBundleFile"`
}

// Validate checks the config is complete.
func (c Config) Validate() error {
	u, err := url.Parse(c.Address)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("openbao.address %q must be an http(s) URL", c.Address)
	}
	if u.Scheme == "http" && !incluster.Host(u.Hostname()) {
		return fmt.Errorf("openbao.address %q: plain http is only for an in-cluster Service (<service>.<namespace>.svc); use https", c.Address)
	}
	if c.Key == "" || c.AuthMount == "" || c.Role == "" || c.TokenFile == "" {
		return errors.New("openbao: key, authMount, role and tokenFile are required")
	}
	return nil
}

// Transit is a keys.Signer backed by an OpenBao Transit key.
type Transit struct {
	cfg  Config
	http *http.Client

	mu       sync.Mutex
	token    string
	tokenExp time.Time
	keys     []keys.Key
	keysAt   time.Time
}

// New returns a Transit signer. hc carries any CA bundle for OpenBao.
func New(cfg Config, hc *http.Client) (*Transit, error) {
	if cfg.TransitMount == "" {
		cfg.TransitMount = "transit"
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	return &Transit{cfg: cfg, http: hc}, nil
}

// KeysCacheFor is how long the key list is reused before asking again
// (rotation shows up within this).
const KeysCacheFor = 30 * time.Second

func (t *Transit) Keys(ctx context.Context) ([]keys.Key, error) {
	t.mu.Lock()
	if t.keys != nil && time.Since(t.keysAt) < KeysCacheFor {
		ks := t.keys
		t.mu.Unlock()
		return ks, nil
	}
	t.mu.Unlock()
	var out struct {
		Data struct {
			Type                string `json:"type"`
			Exportable          bool   `json:"exportable"`
			MinAvailableVersion int    `json:"min_available_version"`
			Keys                map[string]struct {
				PublicKey string `json:"public_key"`
			} `json:"keys"`
		} `json:"data"`
	}
	if err := t.do(ctx, http.MethodGet, "/v1/"+t.cfg.TransitMount+"/keys/"+url.PathEscape(t.cfg.Key), nil, &out); err != nil {
		return nil, err
	}
	if out.Data.Type != "ed25519" {
		return nil, fmt.Errorf("OpenBao key %s is %q, not ed25519", t.cfg.Key, out.Data.Type)
	}
	if out.Data.Exportable {
		return nil, fmt.Errorf("OpenBao key %s is exportable; it must be created with exportable=false", t.cfg.Key)
	}
	var ks []keys.Key
	for v, k := range out.Data.Keys {
		n, err := strconv.Atoi(v)
		if err != nil || n < out.Data.MinAvailableVersion {
			continue
		}
		pub, err := base64.StdEncoding.DecodeString(k.PublicKey)
		if err != nil {
			return nil, fmt.Errorf("OpenBao key %s v%d: unreadable public key", t.cfg.Key, n)
		}
		key, err := keys.NewKey(ed25519.PublicKey(pub), n)
		if err != nil {
			return nil, err
		}
		ks = append(ks, key)
	}
	if len(ks) == 0 {
		return nil, fmt.Errorf("OpenBao key %s has no versions", t.cfg.Key)
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i].Version < ks[j].Version })
	t.mu.Lock()
	t.keys, t.keysAt = ks, time.Now()
	t.mu.Unlock()
	return ks, nil
}

func (t *Transit) Current(ctx context.Context) (keys.Key, error) {
	ks, err := t.Keys(ctx)
	if err != nil {
		return keys.Key{}, err
	}
	return ks[len(ks)-1], nil
}

func (t *Transit) Sign(ctx context.Context, version int, msg []byte) ([]byte, error) {
	var out struct {
		Data struct {
			Signature string `json:"signature"`
		} `json:"data"`
	}
	body := map[string]any{"input": base64.StdEncoding.EncodeToString(msg), "key_version": version}
	if err := t.do(ctx, http.MethodPost, "/v1/"+t.cfg.TransitMount+"/sign/"+url.PathEscape(t.cfg.Key), body, &out); err != nil {
		return nil, err
	}
	// "vault:v<N>:<base64>" (OpenBao keeps Vault's prefix).
	sig := out.Data.Signature
	i := strings.LastIndexByte(sig, ':')
	if i < 0 {
		return nil, errors.New("OpenBao returned an unreadable signature")
	}
	return base64.StdEncoding.DecodeString(sig[i+1:])
}

// login signs in with the pod's ServiceAccount token.
func (t *Transit) login(ctx context.Context) (string, error) {
	t.mu.Lock()
	if t.token != "" && time.Now().Before(t.tokenExp) {
		tok := t.token
		t.mu.Unlock()
		return tok, nil
	}
	t.mu.Unlock()
	jwt, err := os.ReadFile(t.cfg.TokenFile)
	if err != nil {
		return "", fmt.Errorf("reading the ServiceAccount token for OpenBao: %w", err)
	}
	var out struct {
		Auth struct {
			ClientToken   string `json:"client_token"`
			LeaseDuration int    `json:"lease_duration"`
		} `json:"auth"`
	}
	body := map[string]string{"role": t.cfg.Role, "jwt": strings.TrimSpace(string(jwt))}
	if err := t.send(ctx, http.MethodPost, "/v1/auth/"+t.cfg.AuthMount+"/login", "", body, &out); err != nil {
		return "", fmt.Errorf("signing in to OpenBao: %w", err)
	}
	if out.Auth.ClientToken == "" {
		return "", errors.New("signing in to OpenBao: no token")
	}
	ttl := time.Duration(out.Auth.LeaseDuration) * time.Second
	if ttl <= 0 || ttl > time.Hour {
		ttl = time.Hour
	}
	t.mu.Lock()
	// Sign in again well before the token runs out.
	t.token, t.tokenExp = out.Auth.ClientToken, time.Now().Add(ttl*3/4)
	t.mu.Unlock()
	return out.Auth.ClientToken, nil
}

// do calls OpenBao with a token, signing in again once if it was refused.
func (t *Transit) do(ctx context.Context, method, path string, body, out any) error {
	for attempt := 0; ; attempt++ {
		tok, err := t.login(ctx)
		if err != nil {
			return err
		}
		err = t.send(ctx, method, path, tok, body, out)
		var se statusError
		if attempt == 0 && errors.As(err, &se) && se.code == http.StatusForbidden {
			t.mu.Lock()
			t.token = ""
			t.mu.Unlock()
			continue
		}
		return err
	}
}

type statusError struct {
	code int
	msg  string
}

func (e statusError) Error() string { return fmt.Sprintf("OpenBao answered %d: %s", e.code, e.msg) }

func (t *Transit) send(ctx context.Context, method, path, token string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(t.cfg.Address, "/")+path, rd)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	if t.cfg.Namespace != "" {
		req.Header.Set("X-Vault-Namespace", t.cfg.Namespace)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := t.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Errors []string `json:"errors"`
		}
		_ = json.Unmarshal(data, &e)
		return statusError{code: resp.StatusCode, msg: strings.Join(e.Errors, "; ")}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}
