// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package enroll

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/keys"
	"github.com/Gin-G/public-pool-src/engine/orderjws"
	"github.com/Gin-G/public-pool-src/engine/proof"
)

// Credential is a joined site's state in its credential Secret: which key
// version the hub has registered, and the hub signing keys it trusts. The
// key itself is in OpenBao (Signer).
type Credential struct {
	Kube      kubernetes.Interface
	Namespace string
	Name      string
	Signer    keys.Signer
}

func (c *Credential) get(ctx context.Context) (map[string][]byte, error) {
	s, err := c.Kube.CoreV1().Secrets(c.Namespace).Get(ctx, c.Name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return s.Data, nil
}

func (c *Credential) set(ctx context.Context, kv map[string]string) error {
	s, err := c.Kube.CoreV1().Secrets(c.Namespace).Get(ctx, c.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	s = s.DeepCopy()
	for k, v := range kv {
		s.Data[k] = []byte(v)
	}
	_, err = c.Kube.CoreV1().Secrets(c.Namespace).Update(ctx, s, metav1.UpdateOptions{})
	return err
}

// Key is the registered key version.
func (c *Credential) Key(ctx context.Context) (keys.Key, error) {
	d, err := c.get(ctx)
	if err != nil {
		return keys.Key{}, err
	}
	return findKey(ctx, c.Signer, string(d[keyKid]))
}

// SetKey records a newly registered key version.
func (c *Credential) SetKey(ctx context.Context, k keys.Key) error {
	return c.set(ctx, map[string]string{keyKid: k.Kid})
}

// HubKeys are the hub signing keys this site trusts.
func (c *Credential) HubKeys(ctx context.Context) ([]keys.Key, error) {
	d, err := c.get(ctx)
	if err != nil {
		return nil, err
	}
	var jwks []jose.JSONWebKey
	if len(d[keyHubKeys]) > 0 {
		if err := json.Unmarshal(d[keyHubKeys], &jwks); err != nil {
			return nil, fmt.Errorf("pinned hub keys: %w", err)
		}
	}
	return orderjws.ParseKeys(jwks)
}

// SetHubKeys records the hub signing keys this site trusts.
func (c *Credential) SetHubKeys(ctx context.Context, ks []keys.Key) error {
	var jwks []jose.JSONWebKey
	for _, k := range ks {
		jwks = append(jwks, k.JWK())
	}
	b, err := json.Marshal(jwks)
	if err != nil {
		return err
	}
	return c.set(ctx, map[string]string{keyHubKeys: string(b)})
}

type pendingJSON struct {
	JWK   jose.JSONWebKey `json:"jwk"`
	Since time.Time       `json:"since"`
}

// PendingHubKeys are endorsed hub keys this site doesn't trust yet, with
// when it first saw each (ADR-0031).
func (c *Credential) PendingHubKeys(ctx context.Context) ([]orderjws.Pending, error) {
	d, err := c.get(ctx)
	if err != nil {
		return nil, err
	}
	var raw []pendingJSON
	if len(d[keyHubKeysPending]) > 0 {
		if err := json.Unmarshal(d[keyHubKeysPending], &raw); err != nil {
			return nil, fmt.Errorf("pending hub keys: %w", err)
		}
	}
	var out []orderjws.Pending
	for _, p := range raw {
		ks, err := orderjws.ParseKeys([]jose.JSONWebKey{p.JWK})
		if err != nil {
			return nil, fmt.Errorf("pending hub keys: %w", err)
		}
		out = append(out, orderjws.Pending{Key: ks[0], Since: p.Since})
	}
	return out, nil
}

// SetPendingHubKeys records the endorsed hub keys still in their window.
func (c *Credential) SetPendingHubKeys(ctx context.Context, ps []orderjws.Pending) error {
	raw := []pendingJSON{}
	for _, p := range ps {
		raw = append(raw, pendingJSON{JWK: p.Key.JWK(), Since: p.Since.UTC()})
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return c.set(ctx, map[string]string{keyHubKeysPending: string(b)})
}

// RotateAt registers key next (of nextSigner) with the hub as site's key,
// proving possession of both the current key (cur, of curSigner) and next
// (ADR-0023 §4).
func RotateAt(ctx context.Context, hc *http.Client, hubURL, site string, curSigner keys.Signer, cur keys.Key,
	nextSigner keys.Signer, next keys.Key, now time.Time) error {
	target := strings.TrimSuffix(hubURL, "/") + api.BasePath + "/sites/" + site + "/key:rotate"
	pCur, err := proof.SignWith(ctx, curSigner, cur, http.MethodPost, target, now)
	if err != nil {
		return err
	}
	pNext, err := proof.SignWith(ctx, nextSigner, next, http.MethodPost, target, now)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader([]byte("{}")))
	if err != nil {
		return err
	}
	req.Header.Set(proof.Header, pCur)
	req.Header.Set("DPoP-New-Key", pNext)
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return fmt.Errorf("the hub refused the new key: %d %s", resp.StatusCode, b)
	}
	return nil
}
