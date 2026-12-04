// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package enroll is the agent side of joining a pool (install/docs/site-enrollment.md,
// ADR-0014): generate the site key, run preflight, get a short code from the
// hub, log it for the site admin to confirm in the hub console, and wait for
// the pool operator's decision.
//
// The site's key lives in OpenBao Transit and never leaves it (ADR-0023 §4):
// the agent asks OpenBao to sign. State lives in one Secret (the credential
// Secret): which key version the hub knows, the hub's pinned signing keys,
// and enrollment progress, so a restarted agent resumes where it left off. An
// older agent's in-Secret private key is used once, to rotate onto OpenBao,
// and then deleted.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package enroll

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/keys"
	"github.com/Gin-G/public-pool-src/engine/proof"
)

// Keys in the credential Secret.
const (
	// keyPrivate held the private key before OpenBao (read only to migrate).
	keyPrivate = "private.jwk"
	// keyKid is the key version the hub has registered for this site.
	keyKid = "key-id"
	// keyHubKeys are the hub's signing keys this site trusts (JSON JWKs).
	keyHubKeys = "hub-keys"
	// keyHubKeysPending are endorsed hub keys still in their announcement
	// window, with when this site first saw each (ADR-0031).
	keyHubKeysPending = "hub-keys-pending"
	keyHubURL         = "hub-url"
	keySite           = "site"
	keyRecovery       = "recovery-fingerprint"
	keyEnrollment     = "enrollment-id"
	keyState          = "state"
	keySiteID         = "site-id"
	// The current device code, so a restarted agent keeps showing the same one.
	keyDevice        = "device-id"
	keyDeviceCode    = "device-code"
	keyDeviceExpires = "device-expires"
)

type Options struct {
	// Signer holds the site's key (OpenBao Transit). Required.
	Signer    keys.Signer
	Kube      kubernetes.Interface
	Namespace string
	// CredentialSecret is where the key and enrollment state are kept.
	CredentialSecret string
	// SiteName and HubURL come from the values.
	SiteName, HubURL string
	// RecoveryPin is engine.site.hubTrust.recoveryKeyFingerprint. Empty: the
	// hub's answer is pinned when the agent first asks to join.
	RecoveryPin string
	// LocalSecret is set when this agent runs next to its hub (role hub+site,
	// ADR-0015): the agent writes its key fingerprint to this Secret, which the
	// hub mounts, and asks to join without an invitation or code.
	LocalSecret  string
	HTTP         *http.Client
	Log          *slog.Logger
	AgentVersion string
	// Preflight runs the checks and summarizes them. A NotReady site doesn't ask to join.
	Preflight func(ctx context.Context) (*api.PreflightSummary, error)
	// Poll is how often to check for the decision. Zero means 10s.
	Poll time.Duration
	Now  func() time.Time
}

// Result of a finished enrollment.
type Result struct {
	Site, SiteID, Fingerprint string
	// Credential keeps the registered key version and the hub's keys.
	Credential *Credential
}

// Run returns once the site is approved, or when ctx ends. An expired code is
// replaced with a new one; a rejected or expired join request starts over
// with a new code (same key), for a new invitation.
func Run(ctx context.Context, o Options) (*Result, error) {
	if o.Poll == 0 {
		o.Poll = 10 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	j := &joiner{Options: o}
	return j.run(ctx)
}

type joiner struct {
	Options
	cred *corev1.Secret
	// key is the registered key version (in OpenBao).
	key keys.Key
	// legacy is a private key an older agent kept in the Secret.
	legacy    ed25519.PrivateKey
	waitingAt time.Time // last "still waiting" log
}

func (j *joiner) run(ctx context.Context) (*Result, error) {
	for {
		res, err := j.step(ctx)
		if res != nil || err != nil {
			return res, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(j.Poll):
		}
	}
}

// step advances the state machine by one move. It returns (nil, nil) to be called again after Poll.
func (j *joiner) step(ctx context.Context) (*Result, error) {
	if err := j.loadCredential(ctx); err != nil {
		j.Log.Warn("reading credential Secret", "secret", j.CredentialSecret, "err", err)
		return nil, nil
	}
	if j.cred != nil && string(j.cred.Data[keyState]) == api.StateApproved {
		if j.legacy != nil {
			return nil, j.migrateLegacy(ctx)
		}
		return j.result(), nil
	}
	if j.cred == nil {
		if err := j.createCredential(ctx); err != nil {
			j.Log.Warn("creating credential Secret", "secret", j.CredentialSecret, "err", err)
			return nil, nil
		}
		j.Log.Info("generated the site key", "fingerprint", j.fingerprint())
	}
	if string(j.cred.Data[keySite]) != j.SiteName || strings.TrimSuffix(string(j.cred.Data[keyHubURL]), "/") != strings.TrimSuffix(j.HubURL, "/") {
		j.every(fmt.Sprintf("the credential Secret %s is for site %q at %s, but the values say %q at %s; delete the Secret to start over",
			j.CredentialSecret, j.cred.Data[keySite], j.cred.Data[keyHubURL], j.SiteName, j.HubURL))
		return nil, nil
	}
	switch {
	case string(j.cred.Data[keyEnrollment]) != "":
		return j.poll(ctx)
	case j.LocalSecret != "":
		return nil, j.requestLocal(ctx)
	case string(j.cred.Data[keyDevice]) != "":
		return nil, j.pollDevice(ctx)
	default:
		return nil, j.startDevice(ctx)
	}
}

// joinRequest describes this cluster and runs preflight. It returns nil if
// the site isn't ready to ask yet (already logged).
func (j *joiner) joinRequest(ctx context.Context) *api.DeviceEnrollmentRequest {
	pub := jose.JSONWebKey{Key: j.key.Public, Algorithm: string(jose.EdDSA), Use: "sig"}
	if j.legacy != nil {
		pub = proof.PublicJWK(j.legacy) // an older agent mid-join keeps its key until approved
	}
	req := api.DeviceEnrollmentRequest{SiteName: j.SiteName, PublicKey: pub, AgentVersion: j.AgentVersion}
	if ns, err := j.Kube.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{}); err == nil {
		req.ClusterID = string(ns.UID)
	}
	if v, err := j.Kube.Discovery().ServerVersion(); err == nil {
		req.KubernetesVersion = v.GitVersion
	}
	if j.Preflight != nil {
		sum, err := j.Preflight(ctx)
		if err != nil {
			j.Log.Warn("preflight did not run; not asking to join yet", "err", err)
			return nil
		}
		if sum.Phase == "NotReady" {
			var failed []string
			for _, c := range sum.Checks {
				if c.Result == "fail" || c.Result == "skipped" {
					failed = append(failed, c.ID+"="+c.Reason)
				}
			}
			j.Log.Warn("preflight: site is NotReady; fix the blocking checks before it can ask to join", "failed", strings.Join(failed, " "))
			return nil
		}
		req.PreflightSummary = sum
	}
	return &req
}

// requestLocal is how the hub's own cluster asks to join (ADR-0015).
func (j *joiner) requestLocal(ctx context.Context) error {
	if string(j.cred.Data[keyState]) == api.StateRejected {
		j.every("a pool operator rejected this cluster's join request; to ask again, delete the credential Secret " + j.CredentialSecret)
		return nil
	}
	if err := j.writeLocalSecret(ctx); err != nil {
		j.Log.Warn("writing the local-site Secret", "secret", j.LocalSecret, "err", err)
		return nil
	}
	req := j.joinRequest(ctx)
	if req == nil {
		return nil
	}
	var out api.Enrollment
	status, prob, err := j.call(ctx, http.MethodPost, "/local-enrollments", req, &out)
	switch {
	case err != nil:
		j.Log.Warn("hub unreachable; will retry", "hub", j.HubURL, "err", err)
	case status == http.StatusConflict:
		j.every("waiting for the hub to see this cluster's local-site Secret (up to a minute)")
	case status == http.StatusAccepted:
		if err := j.update(ctx, map[string]string{keyEnrollment: out.ID, keyState: out.State}); err != nil {
			j.Log.Warn("saving the join request", "err", err)
			return nil
		}
		j.Log.Info("asked to join as this hub's own cluster; waiting for a pool operator to approve it in the console",
			"site", out.SiteName, "enrollment", out.ID)
		j.waitingAt = j.Now()
	case status == http.StatusNotFound:
		j.every("the hub did not accept this as its own cluster: check that engine.site.name matches and the hub runs in this release (role hub+site)")
	default:
		j.Log.Warn("asking to join failed; will retry", "status", status, "problem", prob)
	}
	return nil
}

// writeLocalSecret records this agent's key fingerprint where its hub can see it.
func (j *joiner) writeLocalSecret(ctx context.Context) error {
	data := map[string][]byte{"thumbprint": []byte(j.fingerprint()), "site": []byte(j.SiteName)}
	secrets := j.Kube.CoreV1().Secrets(j.Namespace)
	cur, err := secrets.Get(ctx, j.LocalSecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = secrets.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: j.LocalSecret, Namespace: j.Namespace, Labels: map[string]string{
				"app.kubernetes.io/part-of": "public-pool", "app.kubernetes.io/component": "agent-local-site",
			}},
			Type: corev1.SecretTypeOpaque, Data: data,
		}, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if string(cur.Data["thumbprint"]) == string(data["thumbprint"]) && string(cur.Data["site"]) == string(data["site"]) {
		return nil
	}
	cur = cur.DeepCopy()
	cur.Data = data
	_, err = secrets.Update(ctx, cur, metav1.UpdateOptions{})
	return err
}

// startDevice runs preflight and asks the hub for a code.
func (j *joiner) startDevice(ctx context.Context) error {
	reqp := j.joinRequest(ctx)
	if reqp == nil {
		return nil
	}
	req := *reqp
	var out api.DeviceEnrollment
	status, prob, err := j.call(ctx, http.MethodPost, "/device-enrollments", req, &out)
	switch {
	case err != nil:
		j.Log.Warn("hub unreachable; will retry", "hub", j.HubURL, "err", err)
		return nil
	case status != http.StatusCreated:
		j.Log.Warn("asking the hub for a code failed; will retry", "status", status, "problem", prob)
		return nil
	}
	kv := map[string]string{keyDevice: out.ID, keyDeviceCode: out.UserCode, keyDeviceExpires: out.ExpiresAt.UTC().Format(time.RFC3339)}
	if string(j.cred.Data[keyRecovery]) == "" && out.RecoveryKeyFingerprint != "" {
		kv[keyRecovery] = out.RecoveryKeyFingerprint
	} else if pinned := string(j.cred.Data[keyRecovery]); pinned != "" && out.RecoveryKeyFingerprint != "" && pinned != out.RecoveryKeyFingerprint {
		j.Log.Warn("the hub reports a different recovery key than the one pinned for this site; keeping the pin", "pinned", pinned, "hub", out.RecoveryKeyFingerprint)
	}
	if err := j.update(ctx, kv); err != nil {
		j.Log.Warn("saving the code", "err", err)
		return nil
	}
	j.showCode(out.VerificationURI)
	return nil
}

// showCode logs what the site admin needs to do with the current code.
func (j *joiner) showCode(uri string) {
	if uri == "" {
		uri = "the hub's /join page"
	}
	j.Log.Info("to join the pool, sign in at "+uri+" and enter this code; it is good for 10 minutes and a new one follows if it runs out",
		"code", string(j.cred.Data[keyDeviceCode]), "site", j.SiteName)
	j.waitingAt = j.Now()
}

// pollDevice waits for the site admin to confirm the code.
func (j *joiner) pollDevice(ctx context.Context) error {
	if exp, err := time.Parse(time.RFC3339, string(j.cred.Data[keyDeviceExpires])); err == nil && j.Now().After(exp) {
		j.Log.Info("the code expired without being confirmed; getting a new one")
		return j.clearDevice(ctx)
	}
	var out api.DeviceEnrollment
	status, prob, err := j.call(ctx, http.MethodGet, "/device-enrollments/"+string(j.cred.Data[keyDevice]), nil, &out)
	switch {
	case err != nil:
		j.Log.Warn("hub unreachable; will retry", "hub", j.HubURL, "err", err)
		return nil
	case status == http.StatusNotFound:
		return j.clearDevice(ctx) // the hub forgot it; start over
	case status != http.StatusOK:
		j.Log.Warn("checking the code failed; will retry", "status", status, "problem", prob)
		return nil
	}
	switch out.State {
	case api.DeviceConfirmed:
		if out.Enrollment == nil {
			return nil
		}
		if err := j.update(ctx, map[string]string{keyEnrollment: out.Enrollment.ID, keyState: out.Enrollment.State,
			keyDevice: "", keyDeviceCode: "", keyDeviceExpires: ""}); err != nil {
			j.Log.Warn("saving the join request", "err", err)
			return nil
		}
		j.Log.Info("the site admin confirmed this cluster; waiting for a pool operator to approve it", "site", out.Enrollment.SiteName, "enrollment", out.Enrollment.ID)
		j.waitingAt = j.Now()
	case api.DeviceExpired:
		j.Log.Info("the code expired without being confirmed; getting a new one")
		return j.clearDevice(ctx)
	default:
		if j.waitingAt.IsZero() || j.Now().Sub(j.waitingAt) >= 5*time.Minute {
			j.showCode(out.VerificationURI)
		}
	}
	return nil
}

func (j *joiner) clearDevice(ctx context.Context) error {
	if err := j.update(ctx, map[string]string{keyDevice: "", keyDeviceCode: "", keyDeviceExpires: ""}); err != nil {
		j.Log.Warn("clearing the code", "err", err)
	}
	return nil
}

func (j *joiner) poll(ctx context.Context) (*Result, error) {
	id := string(j.cred.Data[keyEnrollment])
	var out api.Enrollment
	status, prob, err := j.call(ctx, http.MethodGet, "/enrollments/"+id, nil, &out)
	switch {
	case err != nil:
		j.Log.Warn("hub unreachable; will retry", "hub", j.HubURL, "err", err)
		return nil, nil
	case status == http.StatusNotFound:
		out.State = api.StateExpired // the hub no longer knows it
	case status != http.StatusOK:
		j.Log.Warn("checking the join request failed; will retry", "status", status, "problem", prob)
		return nil, nil
	}
	switch out.State {
	case api.StatePending:
		j.every(fmt.Sprintf("waiting for a pool operator to approve %s", out.SiteName))
		return nil, nil
	case api.StateApproved:
		if out.Credential == nil {
			j.Log.Warn("approved, but the hub sent no site credential yet; will retry")
			return nil, nil
		}
		if len(out.Credential.HubKeys) == 0 {
			j.Log.Warn("approved, but the hub sent no signing keys to pin (is it older than this agent?); will retry")
			return nil, nil
		}
		hubKeys, err := json.Marshal(out.Credential.HubKeys)
		if err != nil {
			return nil, err
		}
		if err := j.update(ctx, map[string]string{keyState: api.StateApproved, keySiteID: out.Credential.SiteID, keyHubKeys: string(hubKeys)}); err != nil {
			j.Log.Warn("saving approval", "err", err)
			return nil, nil
		}
		j.Log.Info("approved: this site is now part of the pool", "site", out.SiteName, "siteID", out.Credential.SiteID)
		return j.result(), nil
	default: // rejected or expired
		j.Log.Error("the join request was "+out.State+"; ask the pool operator for a new invitation, then confirm the new code this agent prints", "site", out.SiteName)
		_ = j.update(ctx, map[string]string{keyEnrollment: "", keyState: out.State})
		return nil, nil
	}
}

// call sends a request to the hub's agent listener with a DPoP proof.
func (j *joiner) call(ctx context.Context, method, path string, body, out any) (int, *api.Problem, error) {
	target := strings.TrimSuffix(j.HubURL, "/") + api.BasePath + path
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return 0, nil, err
	}
	var p string
	if j.legacy != nil {
		p, err = proof.Sign(j.legacy, method, target, j.Now())
	} else {
		p, err = proof.SignWith(ctx, j.Signer, j.key, method, target, j.Now())
	}
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set(proof.Header, p)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := j.HTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		var prob api.Problem
		_ = json.Unmarshal(data, &prob)
		return resp.StatusCode, &prob, nil
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, nil, fmt.Errorf("hub response: %w", err)
		}
	}
	return resp.StatusCode, nil, nil
}

func (j *joiner) loadCredential(ctx context.Context) error {
	s, err := j.Kube.CoreV1().Secrets(j.Namespace).Get(ctx, j.CredentialSecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		j.cred, j.key, j.legacy = nil, keys.Key{}, nil
		return nil
	}
	if err != nil {
		return err
	}
	j.cred, j.legacy = s, nil
	if raw := s.Data[keyPrivate]; len(raw) > 0 {
		legacy, err := proof.ParsePrivate(raw)
		if err != nil {
			return fmt.Errorf("Secret %s has an unreadable old key (%v); delete it to start over", j.CredentialSecret, err)
		}
		j.legacy = legacy
	}
	if kid := string(s.Data[keyKid]); kid != "" {
		k, err := findKey(ctx, j.Signer, kid)
		if err != nil {
			return fmt.Errorf("the site key %s registered with the hub isn't in OpenBao any more (%v): restore it, or delete Secret %s and join again", kid, err, j.CredentialSecret)
		}
		j.key = k
	} else if j.legacy != nil {
		j.key = keys.Key{} // registered key is the legacy one
	}
	return nil
}

// findKey returns the version of s whose kid is kid.
func findKey(ctx context.Context, s keys.Signer, kid string) (keys.Key, error) {
	ks, err := s.Keys(ctx)
	if err != nil {
		return keys.Key{}, err
	}
	for _, k := range ks {
		if k.Kid == kid {
			return k, nil
		}
	}
	return keys.Key{}, fmt.Errorf("no key version with id %s", kid)
}

func (j *joiner) createCredential(ctx context.Context) error {
	key, err := j.Signer.Current(ctx)
	if err != nil {
		return fmt.Errorf("the site key in OpenBao: %w", err)
	}
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: j.CredentialSecret, Namespace: j.Namespace, Labels: map[string]string{
			"app.kubernetes.io/part-of": "public-pool", "app.kubernetes.io/component": "agent-credential",
		}},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{keyKid: []byte(key.Kid), keyHubURL: []byte(j.HubURL), keySite: []byte(j.SiteName)},
	}
	created, err := j.Kube.CoreV1().Secrets(j.Namespace).Create(ctx, s, metav1.CreateOptions{})
	if err != nil {
		return err
	}
	j.cred, j.key = created, key
	if j.RecoveryPin != "" {
		return j.update(ctx, map[string]string{keyRecovery: j.RecoveryPin})
	}
	return nil
}

func (j *joiner) update(ctx context.Context, kv map[string]string) error {
	s := j.cred.DeepCopy()
	for k, v := range kv {
		if v == "" {
			delete(s.Data, k)
		} else {
			s.Data[k] = []byte(v)
		}
	}
	updated, err := j.Kube.CoreV1().Secrets(j.Namespace).Update(ctx, s, metav1.UpdateOptions{})
	if err != nil {
		return err
	}
	j.cred = updated
	return nil
}

func (j *joiner) fingerprint() string {
	if j.legacy != nil && j.key.Kid == "" {
		fp, _ := proof.Thumbprint(proof.PublicJWK(j.legacy))
		return fp
	}
	return j.key.Kid
}

func (j *joiner) result() *Result {
	return &Result{Site: string(j.cred.Data[keySite]), SiteID: string(j.cred.Data[keySiteID]), Fingerprint: j.fingerprint(),
		Credential: &Credential{Kube: j.Kube, Namespace: j.Namespace, Name: j.CredentialSecret, Signer: j.Signer}}
}

// migrateLegacy moves an approved site from the private key an older agent
// kept in the Secret to its key in OpenBao: the hub registers the new key
// (proven by both), then the old key is deleted from the Secret.
func (j *joiner) migrateLegacy(ctx context.Context) error {
	next, err := j.Signer.Current(ctx)
	if err != nil {
		j.Log.Warn("the site key in OpenBao", "err", err)
		return nil
	}
	old := keys.FromPrivate(j.legacy)
	oldKey, _ := old.Current(ctx)
	if err := RotateAt(ctx, j.HTTP, j.HubURL, j.SiteName, old, oldKey, j.Signer, next, j.Now()); err != nil {
		j.Log.Warn("moving the site key into OpenBao; will retry", "err", err)
		return nil
	}
	if err := j.update(ctx, map[string]string{keyKid: next.Kid, keyPrivate: ""}); err != nil {
		return err
	}
	j.Log.Info("the site key now lives in OpenBao; the old key was deleted from the credential Secret", "fingerprint", next.Kid)
	j.legacy, j.key = nil, next
	return nil
}

// every logs msg at most every 5 minutes, so waiting doesn't flood the log.
func (j *joiner) every(msg string) {
	if j.waitingAt.IsZero() || j.Now().Sub(j.waitingAt) >= 5*time.Minute {
		j.Log.Info(msg)
		j.waitingAt = j.Now()
	}
}
