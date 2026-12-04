// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package keys is how the hub and the agent sign: with Ed25519 keys that live
// in OpenBao Transit and never leave it (ADR-0023 §4). A Signer names its key
// versions; the hub signs work orders with one, the agent its DPoP proofs.
//
// Memory is an in-process Signer for tests only; the hub and agent refuse to
// run without OpenBao.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package keys

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	jose "github.com/go-jose/go-jose/v4"
)

// Key is one version of a signing key.
type Key struct {
	// Kid is the RFC 7638 thumbprint of the public key.
	Kid     string
	Version int
	Public  ed25519.PublicKey
}

// JWK is the key's public JWK, with its kid.
func (k Key) JWK() jose.JSONWebKey {
	return jose.JSONWebKey{Key: k.Public, KeyID: k.Kid, Algorithm: string(jose.EdDSA), Use: "sig"}
}

// Signer signs with versioned Ed25519 keys held elsewhere.
type Signer interface {
	// Current is the version new signatures use.
	Current(ctx context.Context) (Key, error)
	// Keys are every version that may still sign or verify, oldest first.
	Keys(ctx context.Context) ([]Key, error)
	// Sign signs msg with the given version.
	Sign(ctx context.Context, version int, msg []byte) ([]byte, error)
}

// Kid is the RFC 7638 thumbprint of an Ed25519 public key, base64url.
func Kid(pub ed25519.PublicKey) (string, error) {
	t, err := (&jose.JSONWebKey{Key: pub}).Thumbprint(crypto.SHA256)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(t), nil
}

// NewKey builds a Key from a public key and version.
func NewKey(pub ed25519.PublicKey, version int) (Key, error) {
	if len(pub) != ed25519.PublicKeySize {
		return Key{}, errors.New("not an Ed25519 public key")
	}
	kid, err := Kid(pub)
	return Key{Kid: kid, Version: version, Public: pub}, err
}

// --- compact JWS --------------------------------------------------------------

// SignJWS returns a compact JWS (alg EdDSA) of payload, signed with version k
// of s. header adds fields to the protected header (typ, jwk, ...); kid is
// set to k's unless header carries a "jwk" (DPoP proofs embed the key).
func SignJWS(ctx context.Context, s Signer, k Key, header map[string]any, payload []byte) (string, error) {
	h := map[string]any{"alg": string(jose.EdDSA)}
	for name, v := range header {
		h[name] = v
	}
	if _, ok := h["jwk"]; !ok {
		h["kid"] = k.Kid
	}
	hb, err := json.Marshal(h)
	if err != nil {
		return "", err
	}
	input := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(payload)
	sig, err := s.Sign(ctx, k.Version, []byte(input))
	if err != nil {
		return "", err
	}
	if len(sig) != ed25519.SignatureSize || !ed25519.Verify(k.Public, []byte(input), sig) {
		return "", fmt.Errorf("signer returned a signature that doesn't verify with key %s", k.Kid)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// ErrUnknownKey: the JWS names a key that isn't among the trusted ones.
var ErrUnknownKey = errors.New("signed by an unknown key")

// VerifyJWS checks a compact JWS signed by one of trusted (by kid) and
// returns its payload, the header's typ, and the signing key.
func VerifyJWS(compact string, trusted []Key) (payload []byte, typ string, signer Key, err error) {
	jws, err := jose.ParseSigned(compact, []jose.SignatureAlgorithm{jose.EdDSA})
	if err != nil || len(jws.Signatures) != 1 {
		return nil, "", Key{}, errors.New("not a signed object")
	}
	h := jws.Signatures[0].Protected
	if h.JSONWebKey != nil {
		return nil, "", Key{}, errors.New("embedded keys are not trusted")
	}
	for _, k := range trusted {
		if k.Kid != "" && k.Kid == h.KeyID {
			payload, err := jws.Verify(k.Public)
			if err != nil {
				return nil, "", Key{}, errors.New("bad signature")
			}
			t, _ := h.ExtraHeaders[jose.HeaderType].(string)
			return payload, t, k, nil
		}
	}
	return nil, "", Key{}, fmt.Errorf("%w %q", ErrUnknownKey, h.KeyID)
}

// --- in-memory signer (tests only) ----------------------------------------------

// Memory is an in-process Signer for tests. Rotate adds a version.
type Memory struct {
	mu   sync.Mutex
	keys []ed25519.PrivateKey
}

// NewMemory returns a Memory signer with one version.
func NewMemory() *Memory {
	m := &Memory{}
	m.Rotate()
	return m
}

// Rotate adds a new current version.
func (m *Memory) Rotate() {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	m.mu.Lock()
	m.keys = append(m.keys, priv)
	m.mu.Unlock()
}

func (m *Memory) Keys(context.Context) ([]Key, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Key
	for i, k := range m.keys {
		key, err := NewKey(k.Public().(ed25519.PublicKey), i+1)
		if err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, nil
}

func (m *Memory) Current(ctx context.Context) (Key, error) {
	ks, err := m.Keys(ctx)
	if err != nil || len(ks) == 0 {
		return Key{}, errors.New("no keys")
	}
	return ks[len(ks)-1], nil
}

func (m *Memory) Sign(_ context.Context, version int, msg []byte) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if version < 1 || version > len(m.keys) {
		return nil, fmt.Errorf("no key version %d", version)
	}
	return ed25519.Sign(m.keys[version-1], msg), nil
}

// FromPrivate wraps one existing private key as a single-version Signer
// (tests, and reading keys written by older agents before OpenBao).
func FromPrivate(k ed25519.PrivateKey) *Memory { return &Memory{keys: []ed25519.PrivateKey{k}} }
