// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package proof creates and verifies proof-of-possession headers for agent
// requests: a DPoP proof (RFC 9449), a small JWT signed with the agent's
// Ed25519 key, carrying the public key in its header and binding the
// signature to one HTTP method and URL at one moment.
//
// Used by the agent (sign) and the hub (verify) for enrollment, and later,
// with an access token, for every agent call (ADR-0012). The key's identity
// is its RFC 7638 JWK thumbprint, which is also the fingerprint the operator
// compares before approving a site.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package proof

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/Gin-G/public-pool-src/engine/keys"
)

// Header is the HTTP header carrying the proof (RFC 9449 §4.1).
const Header = "DPoP"

const typ = "dpop+jwt"

// MaxSkew is how far a proof's iat may be from the verifier's clock.
const MaxSkew = 60 * time.Second

// Claims are the RFC 9449 proof claims.
type Claims struct {
	JTI string `json:"jti"`
	HTM string `json:"htm"`
	HTU string `json:"htu"`
	IAT int64  `json:"iat"`
}

// NewKey generates an Ed25519 private key.
func NewKey() (ed25519.PrivateKey, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	return priv, err
}

// PublicJWK returns the public JWK for key.
func PublicJWK(key ed25519.PrivateKey) jose.JSONWebKey {
	return jose.JSONWebKey{Key: key.Public(), Algorithm: string(jose.EdDSA), Use: "sig"}
}

// Thumbprint is the RFC 7638 SHA-256 thumbprint of a public JWK, base64url
// without padding: the key's fingerprint.
func Thumbprint(jwk jose.JSONWebKey) (string, error) {
	if !jwk.IsPublic() {
		return "", errors.New("thumbprint of a non-public key")
	}
	t, err := jwk.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(t), nil
}

// HTU normalizes a request URL for the htu claim: scheme, host, and path,
// without query or fragment (RFC 9449 §4.2).
func HTU(u *url.URL) string {
	return (&url.URL{Scheme: strings.ToLower(u.Scheme), Host: strings.ToLower(u.Host), Path: u.Path}).String()
}

// Sign returns a proof for method and target URL, signed with an in-process
// key (tests; the agent signs with SignWith and a key in OpenBao).
func Sign(key ed25519.PrivateKey, method, target string, now time.Time) (string, error) {
	s := keys.FromPrivate(key)
	k, err := s.Current(context.Background())
	if err != nil {
		return "", err
	}
	return SignWith(context.Background(), s, k, method, target, now)
}

// SignWith returns a proof for method and target URL signed by version k of
// s (ADR-0023 §4: the agent's key stays in OpenBao). The public key rides in
// the proof's header, as RFC 9449 requires.
func SignWith(ctx context.Context, s keys.Signer, k keys.Key, method, target string, now time.Time) (string, error) {
	u, err := url.Parse(target)
	if err != nil {
		return "", err
	}
	jwk, err := json.Marshal(jose.JSONWebKey{Key: k.Public, Algorithm: string(jose.EdDSA), Use: "sig"})
	if err != nil {
		return "", err
	}
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", err
	}
	payload, err := json.Marshal(Claims{
		JTI: base64.RawURLEncoding.EncodeToString(jti),
		HTM: method,
		HTU: HTU(u),
		IAT: now.Unix(),
	})
	if err != nil {
		return "", err
	}
	return keys.SignJWS(ctx, s, k, map[string]any{"typ": typ, "jwk": json.RawMessage(jwk)}, payload)
}

// Verified is the result of a successful verification.
type Verified struct {
	Key        jose.JSONWebKey
	Thumbprint string
	Claims     Claims
}

// ErrInvalid wraps every verification failure. Callers answer 401 without detail.
var ErrInvalid = errors.New("invalid proof")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Verify checks the proof in r's DPoP header: a single EdDSA signature by the
// embedded public Ed25519 key, typ dpop+jwt, htm equal to r.Method, htu equal
// to one of baseURLs joined with r.URL.Path, and iat within MaxSkew of now.
// The caller must also reject a reused JTI (replay) and check the thumbprint
// against the key it expects.
func Verify(r *http.Request, baseURLs []string, now time.Time) (*Verified, error) {
	vals := r.Header.Values(Header)
	if len(vals) != 1 {
		return nil, invalid("want exactly one %s header, got %d", Header, len(vals))
	}
	jws, err := jose.ParseSigned(vals[0], []jose.SignatureAlgorithm{jose.EdDSA})
	if err != nil {
		return nil, invalid("parse: %v", err)
	}
	if len(jws.Signatures) != 1 {
		return nil, invalid("want one signature")
	}
	h := jws.Signatures[0].Protected
	if t, _ := h.ExtraHeaders[jose.HeaderType].(string); t != typ {
		return nil, invalid("typ %q", t)
	}
	if h.JSONWebKey == nil || !h.JSONWebKey.IsPublic() {
		return nil, invalid("header has no public jwk")
	}
	if _, ok := h.JSONWebKey.Key.(ed25519.PublicKey); !ok {
		return nil, invalid("jwk is not Ed25519")
	}
	payload, err := jws.Verify(h.JSONWebKey)
	if err != nil {
		return nil, invalid("signature: %v", err)
	}
	var c Claims
	if err := json.Unmarshal(payload, &c); err != nil {
		return nil, invalid("claims: %v", err)
	}
	if c.JTI == "" || len(c.JTI) > 64 {
		return nil, invalid("jti")
	}
	if c.HTM != r.Method {
		return nil, invalid("htm %q for a %s request", c.HTM, r.Method)
	}
	if !htuMatches(c.HTU, baseURLs, r.URL.Path) {
		return nil, invalid("htu %q does not match this endpoint", c.HTU)
	}
	if d := now.Sub(time.Unix(c.IAT, 0)); d > MaxSkew || d < -MaxSkew {
		return nil, invalid("iat is %s from now", d.Round(time.Second))
	}
	tp, err := Thumbprint(*h.JSONWebKey)
	if err != nil {
		return nil, invalid("thumbprint: %v", err)
	}
	return &Verified{Key: *h.JSONWebKey, Thumbprint: tp, Claims: c}, nil
}

func htuMatches(htu string, bases []string, path string) bool {
	for _, b := range bases {
		u, err := url.Parse(strings.TrimSuffix(b, "/") + path)
		if err == nil && HTU(u) == htu {
			return true
		}
	}
	return false
}

// MarshalPrivate and ParsePrivate store a key as a private JWK (JSON).
func MarshalPrivate(key ed25519.PrivateKey) ([]byte, error) {
	return json.Marshal(jose.JSONWebKey{Key: key, Algorithm: string(jose.EdDSA), Use: "sig"})
}

func ParsePrivate(data []byte) (ed25519.PrivateKey, error) {
	var jwk jose.JSONWebKey
	if err := json.Unmarshal(data, &jwk); err != nil {
		return nil, err
	}
	k, ok := jwk.Key.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("not an Ed25519 private key")
	}
	return k, nil
}
