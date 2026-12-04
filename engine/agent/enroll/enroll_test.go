// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package enroll

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/hub/enrollment"
	"github.com/Gin-G/public-pool-src/engine/hub/store/storetest"
	"github.com/Gin-G/public-pool-src/engine/keys"
	"github.com/Gin-G/public-pool-src/engine/proof"
)

const ns = "public-pool"

// A real hub (enrollment API on Postgres) behind TLS, and a fake cluster for the agent.
type world struct {
	t    *testing.T
	svc  *enrollment.Service
	kube *fake.Clientset
	j    *joiner
	pre  *api.PreflightSummary
	log  bytes.Buffer
	now  time.Time
	hub  *keys.Memory // the hub's work-order signing key
}

func newWorld(t *testing.T) *world {
	st := storetest.New(t)
	w := &world{t: t, now: time.Now().UTC()}
	clock := func() time.Time { return w.now }
	w.hub = keys.NewMemory()
	w.svc = &enrollment.Service{Store: st, DefaultTTL: time.Hour, VerificationURI: "https://pool.test/join", RecoveryKeyFingerprint: "HUB-RECOVERY", Now: clock,
		HubKeys: func(ctx context.Context) ([]jose.JSONWebKey, error) {
			ks, _ := w.hub.Keys(ctx)
			var out []jose.JSONWebKey
			for _, k := range ks {
				out = append(out, k.JWK())
			}
			return out, nil
		}}
	mux := http.NewServeMux()
	a := &enrollment.AgentAPI{Svc: w.svc, JoinBurst: 100, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	a.Register(mux)
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	a.BaseURLs = []string{srv.URL}
	w.kube = fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: "kube-system-uid"}})
	w.pre = &api.PreflightSummary{Phase: "Ready", Checks: []api.PreflightCheck{{ID: "PF-K8S-VERSION", Result: "pass", Reason: "Supported"}}}
	w.j = &joiner{Options: Options{
		Signer: keys.NewMemory(), // the site key in OpenBao
		Kube:   w.kube, Namespace: ns, CredentialSecret: "cred",
		SiteName: "site-a", HubURL: srv.URL, HTTP: srv.Client(), Poll: time.Millisecond, Now: clock,
		Log:       slog.New(slog.NewTextHandler(&w.log, nil)),
		Preflight: func(context.Context) (*api.PreflightSummary, error) { return w.pre, nil },
	}}
	if err := w.svc.SignedIn(context.Background(), enrollment.Person{Sub: "jane", Email: "jane@uni.example", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *world) invite(site string) enrollment.Invitation {
	w.t.Helper()
	inv, err := w.svc.CreateInvitation(context.Background(), "op", site, "jane", 0, "")
	if err != nil {
		w.t.Fatal(err)
	}
	return inv
}

func (w *world) step() *Result {
	w.t.Helper()
	res, err := w.j.step(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	return res
}

func (w *world) state() map[string]string {
	s, err := w.kube.CoreV1().Secrets(ns).Get(context.Background(), "cred", metav1.GetOptions{})
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for k, v := range s.Data {
		out[k] = string(v)
	}
	return out
}

// loggedCode is the last code the agent told the site admin to enter.
func (w *world) loggedCode() string {
	m := regexp.MustCompile(`code=([A-Z]{4}-[A-Z]{4})`).FindAllStringSubmatch(w.log.String(), -1)
	if len(m) == 0 {
		return ""
	}
	return m[len(m)-1][1]
}

// confirm is the site admin entering the code in the console.
func (w *world) confirm(inv enrollment.Invitation) enrollment.Request {
	w.t.Helper()
	q, err := w.svc.ConfirmDevice(context.Background(), "jane", w.loggedCode(), inv.ID)
	if err != nil {
		w.t.Fatal(err)
	}
	return q
}

func TestJoinFlow(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	inv := w.invite("site-a")

	w.step() // key, preflight, code
	st := w.state()
	code := w.loggedCode()
	if st[keyPrivate] != "" || st[keyKid] == "" || st[keyDevice] == "" || code == "" || st[keyDeviceCode] != code || st[keyRecovery] != "HUB-RECOVERY" {
		t.Fatalf("after asking for a code: %v\n%s", st, w.log.String())
	}
	if !strings.Contains(w.log.String(), "https://pool.test/join") {
		t.Fatal("the log doesn't say where to enter the code")
	}
	// The hub saw what the person confirming will check.
	dev, _, err := w.svc.LookupDevice(ctx, "jane", code)
	if err != nil || dev.ClusterID != "kube-system-uid" || dev.Preflight == nil || dev.Preflight.Phase != "Ready" || dev.KubernetesVersion == "" {
		t.Fatalf("device at the hub: %v %+v", err, dev)
	}
	// Waiting: a restarted agent (fresh joiner) keeps the same key and code.
	fp := w.j.fingerprint()
	w.j.cred, w.j.key = nil, keys.Key{}
	w.step()
	if w.j.fingerprint() != fp || w.state()[keyDeviceCode] != code {
		t.Fatal("restart changed the key or the code")
	}

	q := w.confirm(inv)
	w.step() // sees the confirmation
	if st := w.state(); st[keyEnrollment] != q.ID || st[keyState] != api.StatePending || st[keyDevice] != "" || st[keyDeviceCode] != "" {
		t.Fatalf("after confirmation: %v", st)
	}
	w.step() // pending
	if _, err := w.svc.Approve(ctx, "op", q.ID, ""); err != nil {
		t.Fatal(err)
	}
	res := w.step()
	if res == nil || res.Site != "site-a" || res.SiteID == "" || res.Fingerprint != fp {
		t.Fatalf("result: %+v", res)
	}
	if res := w.step(); res == nil || res.SiteID == "" {
		t.Fatal("approved state not remembered")
	}
	// The hub's signing keys are pinned with the credential.
	pinned, err := res.Credential.HubKeys(ctx)
	hubKey, _ := w.hub.Current(ctx)
	if err != nil || len(pinned) != 1 || pinned[0].Kid != hubKey.Kid {
		t.Fatalf("pinned hub keys: %+v %v", pinned, err)
	}
	// The key never left OpenBao: no private key in the Secret.
	if st := w.state(); st[keyPrivate] != "" || st[keyKid] != fp {
		t.Fatalf("credential Secret: %v", st)
	}
}

// An agent from before OpenBao kept its private key in the Secret: once
// approved, it moves the site onto its OpenBao key (the hub registers it,
// proven by both keys) and deletes the old key.
func TestLegacyKeyMovesToOpenBao(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	inv := w.invite("site-a")
	old, _ := proof.NewKey()
	priv, _ := proof.MarshalPrivate(old)
	if _, err := w.kube.CoreV1().Secrets(ns).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "cred", Namespace: ns},
		Data: map[string][]byte{keyPrivate: priv, keyHubURL: []byte(w.j.HubURL), keySite: []byte("site-a")}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	oldFP, _ := proof.Thumbprint(proof.PublicJWK(old))
	w.step()
	if w.j.fingerprint() != oldFP {
		t.Fatal("mid-join, the old key must stay the site's key")
	}
	q := w.confirm(inv)
	w.step()
	if _, err := w.svc.Approve(ctx, "op", q.ID, ""); err != nil {
		t.Fatal(err)
	}
	w.step() // approved, with the old key
	if res := w.step(); res != nil {
		t.Fatal("should migrate before reporting joined")
	}
	next, _ := w.j.Signer.Current(ctx)
	st := w.state()
	if st[keyPrivate] != "" || st[keyKid] != next.Kid {
		t.Fatalf("after moving to OpenBao: %v\n%s", st, w.log.String())
	}
	var thumb string
	_ = w.svc.Store.Pool.QueryRow(ctx, "SELECT thumbprint FROM engine.sites WHERE name = 'site-a'").Scan(&thumb)
	if thumb != next.Kid {
		t.Fatalf("hub still has %s", thumb)
	}
	if res := w.step(); res == nil || res.Fingerprint != next.Kid {
		t.Fatalf("result: %+v", res)
	}
}

func TestExpiredCodeIsReplaced(t *testing.T) {
	w := newWorld(t)
	w.step()
	first := w.loggedCode()
	w.now = w.now.Add(enrollment.DeviceCodeTTL + time.Second)
	w.step() // notices the expiry
	w.step() // asks for a new code
	second := w.loggedCode()
	if second == "" || second == first || w.state()[keyDeviceCode] != second {
		t.Fatalf("codes: %q then %q", first, second)
	}
}

func TestRejectedStartsOver(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.step()
	q := w.confirm(w.invite("site-a"))
	w.step()
	fp := w.j.fingerprint()
	if err := w.svc.Reject(ctx, "op", q.ID, ""); err != nil {
		t.Fatal(err)
	}
	w.step() // sees the rejection
	if st := w.state(); st[keyState] != api.StateRejected || st[keyEnrollment] != "" {
		t.Fatalf("after rejection: %v", st)
	}
	w.step() // new code, same key
	q2 := w.confirm(w.invite("site-a"))
	w.step()
	if _, err := w.svc.Approve(ctx, "op", q2.ID, ""); err != nil {
		t.Fatal(err)
	}
	if res := w.step(); res == nil || res.Fingerprint != fp {
		t.Fatalf("not approved with the original key: %+v", res)
	}
}

func TestDoesNotAskWhenNotReady(t *testing.T) {
	w := newWorld(t)
	w.pre = &api.PreflightSummary{Phase: "NotReady", Checks: []api.PreflightCheck{{ID: "PF-CRDS", Result: "fail", Reason: "Missing"}}}
	w.step()
	if w.state()[keyDevice] != "" || w.loggedCode() != "" {
		t.Fatal("asked for a code while NotReady")
	}
	w.pre.Phase = "Ready"
	w.step()
	if w.loggedCode() == "" {
		t.Fatal("did not ask once Ready")
	}
}

func TestPinsAndMismatches(t *testing.T) {
	w := newWorld(t)
	w.j.RecoveryPin = "VALUES-PIN"
	w.step()
	if st := w.state(); st[keyRecovery] != "VALUES-PIN" {
		t.Fatalf("pin from values: %v", st)
	}
	if !strings.Contains(w.log.String(), "different recovery key") {
		t.Fatal("a hub disagreeing with the pin should be logged")
	}
	// A credential Secret for another site isn't reused.
	w.j.SiteName = "site-b"
	w.log.Reset()
	w.j.waitingAt = time.Time{} // "still waiting" messages are rate-limited
	w.step()
	if !strings.Contains(w.log.String(), "delete the Secret to start over") {
		t.Fatalf("site mismatch not reported: %s", w.log.String())
	}
}

func TestLocalJoin(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	dir := t.TempDir()
	w.svc.LocalSite = &enrollment.LocalSite{Name: "site-a", Dir: dir}
	w.j.LocalSecret = "local-site"
	// sync plays the kubelet: copy the Secret the agent wrote into the hub's mount.
	sync := func() {
		s, err := w.kube.CoreV1().Secrets(ns).Get(ctx, "local-site", metav1.GetOptions{})
		if err != nil {
			t.Fatalf("local-site Secret: %v", err)
		}
		for k, v := range s.Data {
			if err := os.WriteFile(filepath.Join(dir, k), v, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	w.step() // writes the Secret; the hub can't see it yet
	if st := w.state(); st[keyEnrollment] != "" || w.loggedCode() != "" {
		t.Fatalf("asked before the hub could see the Secret, or used a code: %v", st)
	}
	sync()
	w.step() // asks as the hub's own cluster
	st := w.state()
	if st[keyEnrollment] == "" || st[keyState] != api.StatePending || w.loggedCode() != "" {
		t.Fatalf("local request: %v\n%s", st, w.log.String())
	}
	q, _ := w.svc.GetRequest(ctx, st[keyEnrollment])
	if !q.Local || q.ClusterID != "kube-system-uid" {
		t.Fatalf("hub side: %+v", q)
	}
	w.step() // pending
	if _, err := w.svc.Approve(ctx, "op", q.ID, ""); err != nil {
		t.Fatal(err)
	}
	if res := w.step(); res == nil || res.SiteID == "" {
		t.Fatalf("not approved: %+v", res)
	}
}

func TestLocalJoinRejected(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	dir := t.TempDir()
	w.svc.LocalSite = &enrollment.LocalSite{Name: "site-a", Dir: dir}
	w.j.LocalSecret = "local-site"
	w.step()
	s, _ := w.kube.CoreV1().Secrets(ns).Get(ctx, "local-site", metav1.GetOptions{})
	for k, v := range s.Data {
		os.WriteFile(filepath.Join(dir, k), v, 0o600)
	}
	w.step()
	id := w.state()[keyEnrollment]
	if err := w.svc.Reject(ctx, "op", id, ""); err != nil {
		t.Fatal(err)
	}
	w.step() // sees the rejection
	w.log.Reset()
	w.j.waitingAt = time.Time{}
	w.step() // stops asking
	if st := w.state(); st[keyState] != api.StateRejected || st[keyEnrollment] != "" || !strings.Contains(w.log.String(), "delete the credential Secret") {
		t.Fatalf("after rejection: %v %s", st, w.log.String())
	}
}
