// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package enrollment

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/hub/store/storetest"
	"github.com/Gin-G/public-pool-src/engine/proof"
)

type harness struct {
	t   *testing.T
	svc *Service
	srv *httptest.Server
	api *AgentAPI
	now time.Time
}

func newHarness(t *testing.T) *harness {
	s := storetest.New(t)
	h := &harness{t: t, now: time.Now().UTC()}
	h.svc = &Service{Store: s, DefaultTTL: 24 * time.Hour, VerificationURI: "https://pool.example.org/join",
		RecoveryKeyFingerprint: "recovery-fp", Now: func() time.Time { return h.now }}
	mux := http.NewServeMux()
	h.api = &AgentAPI{Svc: h.svc, JoinBurst: 100, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	h.api.Register(mux)
	h.srv = httptest.NewServer(mux)
	h.api.BaseURLs = []string{h.srv.URL}
	t.Cleanup(h.srv.Close)
	return h
}

// person signs someone in, as the console does.
func (h *harness) person(sub, email string) {
	h.t.Helper()
	if err := h.svc.SignedIn(context.Background(), Person{Sub: sub, Email: email, EmailVerified: true}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) invite(site, owner string) Invitation {
	h.t.Helper()
	inv, err := h.svc.CreateInvitation(context.Background(), "op", site, owner, 0, "")
	if err != nil {
		h.t.Fatal(err)
	}
	return inv
}

// call sends a request signed by key.
func (h *harness) call(key ed25519.PrivateKey, method, path string, body any) (int, map[string]any) {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, h.srv.URL+path, rd)
	p, err := proof.Sign(key, method, h.srv.URL+path, h.now)
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set(proof.Header, p)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// start asks for a device code as an agent would; returns the device id and code.
func (h *harness) start(key ed25519.PrivateKey, site string) (string, string) {
	h.t.Helper()
	code, body := h.call(key, "POST", "/engine/v1/device-enrollments", api.DeviceEnrollmentRequest{
		SiteName: site, PublicKey: proof.PublicJWK(key), AgentVersion: "test", ClusterID: "uid-1",
		PreflightSummary: &api.PreflightSummary{Phase: "Ready"},
	})
	if code != 201 || body["state"] != api.DeviceWaiting || body["userCode"] == nil {
		h.t.Fatalf("start: %d %v", code, body)
	}
	if body["verificationUri"] != "https://pool.example.org/join" || body["recoveryKeyFingerprint"] != "recovery-fp" {
		h.t.Fatalf("start: %v", body)
	}
	return body["id"].(string), body["userCode"].(string)
}

func agentKey(t *testing.T) ed25519.PrivateKey {
	k, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestDeviceConfirmApproveFlow(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.person("jane", "jane@uni.example")
	h.person("mallory", "mallory@else.example")
	inv := h.invite("site-a", "jane")
	if !inv.Claimed() || inv.Owner != "jane@uni.example" {
		t.Fatalf("invitation: %+v", inv)
	}
	agent := agentKey(t)
	fp, _ := proof.Thumbprint(proof.PublicJWK(agent))
	dev, code := h.start(agent, "site-a")

	// Nothing for the operator yet.
	if reqs, _ := h.svc.ListRequests(ctx, 10); len(reqs) != 0 {
		t.Fatalf("requests before confirmation: %+v", reqs)
	}
	if c, st := h.call(agent, "GET", "/engine/v1/device-enrollments/"+dev, nil); c != 200 || st["state"] != api.DeviceWaiting || st["userCode"] != nil {
		t.Fatalf("device status: %d %v", c, st)
	}
	if c, _ := h.call(agentKey(t), "GET", "/engine/v1/device-enrollments/"+dev, nil); c != 404 {
		t.Fatalf("device status with another key: %d", c)
	}

	// Someone else sees the cluster but has no invitation to confirm it with.
	d, invs, err := h.svc.LookupDevice(ctx, "mallory", code)
	if err != nil || d.SiteName != "site-a" || d.ClusterID != "uid-1" || len(invs) != 0 {
		t.Fatalf("mallory lookup: %v %+v %+v", err, d, invs)
	}
	// Someone else's invitation gets the answer a wrong code gets: it never
	// says the code is live (ADR-0028 §6).
	if _, err := h.svc.ConfirmDevice(ctx, "mallory", code, inv.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("mallory confirm: %v", err)
	}

	// Jane can, typing the code however she likes.
	d, invs, err = h.svc.LookupDevice(ctx, "jane", " "+code[:4]+" "+code[5:]+" ")
	if err != nil || len(invs) != 1 || invs[0].ID != inv.ID || d.Thumbprint != fp {
		t.Fatalf("jane lookup: %v %+v", err, invs)
	}
	q, err := h.svc.ConfirmDevice(ctx, "jane", code, inv.ID)
	if err != nil || q.State != api.StatePending || q.ConfirmedBy != "jane@uni.example" || q.Thumbprint != fp || q.ClusterID != "uid-1" {
		t.Fatalf("confirm: %v %+v", err, q)
	}
	// The code is spent.
	if _, _, err := h.svc.LookupDevice(ctx, "jane", code); !errors.Is(err, ErrNotFound) {
		t.Fatalf("lookup after confirm: %v", err)
	}
	c, st := h.call(agent, "GET", "/engine/v1/device-enrollments/"+dev, nil)
	e, _ := st["enrollment"].(map[string]any)
	if c != 200 || st["state"] != api.DeviceConfirmed || e["id"] != q.ID || e["state"] != api.StatePending {
		t.Fatalf("device after confirm: %d %v", c, st)
	}

	// The operator approves; Jane becomes the site's contact.
	if q, err := h.svc.Approve(ctx, "op", q.ID, "ok"); err != nil || q.State != api.StateApproved {
		t.Fatalf("approve: %v %+v", err, q)
	}
	if _, err := h.svc.Approve(ctx, "op", q.ID, ""); !errors.Is(err, ErrNotPending) {
		t.Fatalf("second approve: %v", err)
	}
	c, st = h.call(agent, "GET", "/engine/v1/enrollments/"+q.ID, nil)
	cred, _ := st["credential"].(map[string]any)
	if c != 200 || st["state"] != api.StateApproved || cred["siteId"] == nil {
		t.Fatalf("approved status: %d %v", c, st)
	}
	sites, _ := h.svc.ListSites(ctx, "jane")
	if len(sites) != 1 || sites[0].Name != "site-a" || sites[0].Thumbprint != fp || len(sites[0].Contacts) != 1 || sites[0].Contacts[0] != "jane@uni.example" {
		t.Fatalf("jane's sites: %+v", sites)
	}
	if sites, _ := h.svc.ListSites(ctx, "mallory"); len(sites) != 0 {
		t.Fatalf("mallory's sites: %+v", sites)
	}
	if mine, _ := h.svc.ListMyRequests(ctx, "jane", 10); len(mine) != 1 {
		t.Fatalf("jane's requests: %+v", mine)
	}

	// A second cluster under the same name can't be approved while the first is active.
	inv2 := h.invite("site-a", "jane")
	_, code2 := h.start(agentKey(t), "site-a")
	q2, err := h.svc.ConfirmDevice(ctx, "jane", code2, inv2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Approve(ctx, "op", q2.ID, ""); !errors.Is(err, ErrSiteExists) {
		t.Fatalf("duplicate site: %v", err)
	}

	// Its sessions host is in DNS while it's active or suspended, not once it
	// has left (ADR-0029 §6).
	for _, c := range []struct {
		state string
		want  []string
	}{{"active", []string{"site-a"}}, {"suspended", []string{"site-a"}}, {"left", nil}, {"revoked", nil}} {
		if _, err := h.svc.Store.Pool.Exec(ctx, "UPDATE engine.sites SET state = $1 WHERE name = 'site-a'", c.state); err != nil {
			t.Fatal(err)
		}
		if got, err := h.svc.RecordSites(ctx); err != nil || !slices.Equal(got, c.want) {
			t.Fatalf("record sites when %s: %v %v", c.state, got, err)
		}
	}
}

func TestDeviceCodes(t *testing.T) {
	for in, want := range map[string]string{"wdjb-mjht": "WDJBMJHT", "WDJB MJHT": "WDJBMJHT", "bcdfghjk": "BCDFGHJK"} {
		if got, ok := NormalizeCode(in); !ok || got != want {
			t.Errorf("NormalizeCode(%q) = %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "WDJB-MJH", "WDJB-MJHTG", "AEIO-UBCD", "WDJB_MJHT", "ŴDJB-MJHT"} {
		if _, ok := NormalizeCode(in); ok {
			t.Errorf("NormalizeCode(%q) accepted", in)
		}
	}
	c, err := newUserCode()
	if _, ok := NormalizeCode(c); err != nil || !ok {
		t.Fatalf("generated code %q is not valid: %v", c, err)
	}

	h := newHarness(t)
	ctx := context.Background()
	h.person("jane", "jane@uni.example")
	inv := h.invite("site-a", "jane")
	agent := agentKey(t)
	_, first := h.start(agent, "site-a")
	dev, second := h.start(agent, "site-a")
	// A new code for the same key closes the old one.
	if _, _, err := h.svc.LookupDevice(ctx, "jane", first); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old code still open: %v", err)
	}
	// Codes run out.
	h.now = h.now.Add(DeviceCodeTTL + time.Second)
	if _, _, err := h.svc.LookupDevice(ctx, "jane", second); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired code found: %v", err)
	}
	if _, err := h.svc.ConfirmDevice(ctx, "jane", second, inv.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired code confirmed: %v", err)
	}
	if c, st := h.call(agent, "GET", "/engine/v1/device-enrollments/"+dev, nil); c != 200 || st["state"] != api.DeviceExpired {
		t.Fatalf("expired device: %d %v", c, st)
	}
}

func TestConfirmNeedsMatchingInvitation(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.person("jane", "jane@uni.example")
	other := h.invite("site-b", "jane")
	_, code := h.start(agentKey(t), "site-a")
	if _, invs, err := h.svc.LookupDevice(ctx, "jane", code); err != nil || len(invs) != 0 {
		t.Fatalf("lookup: %v %+v", err, invs)
	}
	if _, err := h.svc.ConfirmDevice(ctx, "jane", code, other.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("confirm with another site's invitation: %v", err)
	}
	// Revoked and expired invitations don't count either.
	inv := h.invite("site-a", "jane")
	if err := h.svc.RevokeInvitation(ctx, "op", inv.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.ConfirmDevice(ctx, "jane", code, inv.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("confirm with revoked invitation: %v", err)
	}
	if _, err := h.svc.ConfirmDevice(ctx, "jane", code, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("confirm with bad id: %v", err)
	}
}

func TestInviteByEmail(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	inv := h.invite("site-a", "New.Admin@Uni.example")
	if inv.Claimed() || inv.Owner != "New.Admin@Uni.example" {
		t.Fatalf("unclaimed invitation: %+v", inv)
	}
	// An unverified email claims nothing.
	if err := h.svc.SignedIn(ctx, Person{Sub: "imposter", Email: "new.admin@uni.example"}); err != nil {
		t.Fatal(err)
	}
	if mine, _ := h.svc.ListInvitations(ctx, "imposter", 10); len(mine) != 0 {
		t.Fatalf("claimed with an unverified email: %+v", mine)
	}
	h.person("newadmin", "new.admin@uni.example")
	mine, _ := h.svc.ListInvitations(ctx, "newadmin", 10)
	if len(mine) != 1 || mine[0].ID != inv.ID || !mine[0].Claimed() {
		t.Fatalf("claimed: %+v", mine)
	}
	// Once someone has signed in, an email invitation goes straight to them.
	if inv := h.invite("site-b", "NEW.ADMIN@uni.example"); !inv.Claimed() || *inv.OwnerSub != "newadmin" {
		t.Fatalf("invite known email: %+v", inv)
	}
	var ve ValidationError
	if _, err := h.svc.CreateInvitation(ctx, "op", "site-c", "never-signed-in-sub", 0, ""); !errors.As(err, &ve) {
		t.Fatalf("unknown subject: %v", err)
	}
	if _, err := h.svc.CreateInvitation(ctx, "op", "site-c", "", 0, ""); !errors.As(err, &ve) {
		t.Fatalf("no owner: %v", err)
	}
	if _, err := h.svc.CreateInvitation(ctx, "op", "Bad_Name", "newadmin", 0, ""); !errors.As(err, &ve) {
		t.Fatalf("bad site name: %v", err)
	}
	if _, err := h.svc.CreateInvitation(ctx, "op", "site-c", "newadmin", 8*24*time.Hour, ""); !errors.As(err, &ve) {
		t.Fatalf("too long: %v", err)
	}
}

func TestHostingRequests(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.person("jane", "jane@uni.example")
	var ve ValidationError
	if _, err := h.svc.CreateHostingRequest(ctx, "jane", "Not Valid", "", ""); !errors.As(err, &ve) {
		t.Fatalf("bad name: %v", err)
	}
	var ids []string
	for _, site := range []string{"a", "b"} {
		hr, err := h.svc.CreateHostingRequest(ctx, "jane", site, "Uni", "GPUs")
		if err != nil || hr.State != "pending" || hr.Requester != "jane@uni.example" {
			t.Fatalf("create %s: %v %+v", site, err, hr)
		}
		ids = append(ids, hr.ID)
	}
	// ADR-0027 §4: two waiting at once per person.
	if _, err := h.svc.CreateHostingRequest(ctx, "jane", "c", "", ""); !errors.As(err, &ve) {
		t.Fatalf("third pending request: %v", err)
	}
	if inv, err := h.svc.DecideHostingRequest(ctx, "op", ids[0], false, 0, "no room"); err != nil || inv != nil {
		t.Fatalf("decline: %v %+v", err, inv)
	}
	inv, err := h.svc.DecideHostingRequest(ctx, "op", ids[1], true, time.Hour, "")
	if err != nil || inv == nil || inv.SiteName != "b" || inv.OwnerSub == nil || *inv.OwnerSub != "jane" {
		t.Fatalf("approve: %v %+v", err, inv)
	}
	if _, err := h.svc.DecideHostingRequest(ctx, "op", ids[1], true, 0, ""); !errors.Is(err, ErrNotPending) {
		t.Fatalf("decide twice: %v", err)
	}
	if _, err := h.svc.DecideHostingRequest(ctx, "op", "not-a-uuid", true, 0, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	mine, _ := h.svc.ListHostingRequests(ctx, "jane", 10)
	all, _ := h.svc.ListHostingRequests(ctx, "", 10)
	if len(mine) != 2 || len(all) != 2 {
		t.Fatalf("lists: %+v %+v", mine, all)
	}
	// Approving a hosting request doesn't create a join request or a site.
	if reqs, _ := h.svc.ListRequests(ctx, 10); len(reqs) != 0 {
		t.Fatalf("requests: %+v", reqs)
	}
	if sites, _ := h.svc.ListSites(ctx, ""); len(sites) != 0 {
		t.Fatalf("sites: %+v", sites)
	}
}

func TestProofRequirements(t *testing.T) {
	h := newHarness(t)
	agent := agentKey(t)
	body := api.DeviceEnrollmentRequest{SiteName: "site-a", PublicKey: proof.PublicJWK(agent)}

	// No proof.
	b, _ := json.Marshal(body)
	resp, err := http.Post(h.srv.URL+"/engine/v1/device-enrollments", "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("no proof: %d", resp.StatusCode)
	}
	// Proof by a different key than the one being registered.
	if c, out := h.call(agentKey(t), "POST", "/engine/v1/device-enrollments", body); c != 400 || out["reason"] != "KeyMismatch" {
		t.Fatalf("key mismatch: %d %v", c, out)
	}
	// Bad site name.
	if c, _ := h.call(agent, "POST", "/engine/v1/device-enrollments", api.DeviceEnrollmentRequest{SiteName: "Bad", PublicKey: proof.PublicJWK(agent)}); c != 400 {
		t.Fatalf("bad site: %d", c)
	}
	// A replayed proof.
	target := h.srv.URL + "/engine/v1/device-enrollments"
	p, _ := proof.Sign(agent, "POST", target, time.Now())
	for i, want := range []int{201, 401} {
		req, _ := http.NewRequest("POST", target, bytes.NewReader(b))
		req.Header.Set(proof.Header, p)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("attempt %d: %d, want %d", i, resp.StatusCode, want)
		}
	}
	// Unknown ids look like any other not-found.
	if c, _ := h.call(agent, "GET", "/engine/v1/device-enrollments/not-a-uuid", nil); c != 404 {
		t.Fatalf("bad id: %d", c)
	}
	if c, _ := h.call(agent, "GET", "/engine/v1/enrollments/00000000-0000-0000-0000-000000000000", nil); c != 404 {
		t.Fatalf("unknown enrollment: %d", c)
	}
	// The old activation-key endpoint is gone.
	if c, _ := h.call(agent, "POST", "/engine/v1/enrollments", body); c != 405 && c != 404 {
		t.Fatalf("old endpoint: %d", c)
	}
}

func TestStartRateLimit(t *testing.T) {
	h := newHarness(t)
	h.api.JoinBurst, h.api.JoinEvery = 2, time.Hour
	agent := agentKey(t)
	body := api.DeviceEnrollmentRequest{SiteName: "site-a", PublicKey: proof.PublicJWK(agent)}
	for i, want := range []int{201, 201, 429} {
		if c, _ := h.call(agent, "POST", "/engine/v1/device-enrollments", body); c != want {
			t.Fatalf("request %d: %d, want %d", i, c, want)
		}
	}
}

func TestRejectAndExpiry(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.person("jane", "jane@uni.example")

	inv := h.invite("site-a", "jane")
	_, code := h.start(agentKey(t), "site-a")
	q, err := h.svc.ConfirmDevice(ctx, "jane", code, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Reject(ctx, "op", q.ID, "not now"); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Reject(ctx, "op", q.ID, ""); !errors.Is(err, ErrNotPending) {
		t.Fatalf("reject twice: %v", err)
	}
	if _, err := h.svc.Approve(ctx, "op", q.ID, ""); !errors.Is(err, ErrNotPending) {
		t.Fatalf("approve rejected: %v", err)
	}

	// A pending request expires with its invitation.
	inv, err = h.svc.CreateInvitation(ctx, "op", "site-b", "jane", time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	_, code = h.start(agentKey(t), "site-b")
	q, err = h.svc.ConfirmDevice(ctx, "jane", code, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(2 * time.Hour)
	if got, _ := h.svc.GetRequest(ctx, q.ID); got.State != api.StateExpired {
		t.Fatalf("state: %s", got.State)
	}
	if _, err := h.svc.Approve(ctx, "op", q.ID, ""); !errors.Is(err, ErrExpired) {
		t.Fatalf("approve expired: %v", err)
	}
}

// writeLocal plays the agent writing the local-site Secret the hub mounts.
func writeLocal(t *testing.T, dir, site, thumbprint string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "site"), []byte(site), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "thumbprint"), []byte(thumbprint+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLocalSite(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	dir := t.TempDir()
	agent := agentKey(t)
	fp, _ := proof.Thumbprint(proof.PublicJWK(agent))
	body := api.DeviceEnrollmentRequest{SiteName: "hub-site", PublicKey: proof.PublicJWK(agent), ClusterID: "uid-hub"}
	local := func(key ed25519.PrivateKey, req api.DeviceEnrollmentRequest) (int, map[string]any) {
		return h.call(key, "POST", "/engine/v1/local-enrollments", req)
	}

	// A hub without a local site answers like any unknown endpoint caller.
	if c, _ := local(agent, body); c != 404 {
		t.Fatalf("no local site configured: %d", c)
	}
	h.svc.LocalSite = &LocalSite{Name: "hub-site", Dir: dir}
	// The Secret isn't visible yet: retry later.
	if c, out := local(agent, body); c != 409 || out["reason"] != "LocalNotReady" {
		t.Fatalf("before the Secret: %d %v", c, out)
	}
	writeLocal(t, dir, "hub-site", fp)

	// Another key, or another site name, is refused.
	other := agentKey(t)
	if c, _ := local(other, api.DeviceEnrollmentRequest{SiteName: "hub-site", PublicKey: proof.PublicJWK(other)}); c == 202 {
		t.Fatal("a key the hub can't see was accepted")
	}
	if c, _ := local(agent, api.DeviceEnrollmentRequest{SiteName: "elsewhere", PublicKey: proof.PublicJWK(agent)}); c != 404 {
		t.Fatalf("other site name: %d", c)
	}

	c, out := local(agent, body)
	if c != 202 || out["state"] != api.StatePending {
		t.Fatalf("local request: %d %v", c, out)
	}
	id := out["id"].(string)
	if c, again := local(agent, body); c != 202 || again["id"] != id {
		t.Fatalf("retry: %d %v", c, again)
	}
	q, _ := h.svc.GetRequest(ctx, id)
	if !q.Local || q.InvitationID != nil || q.ClusterID != "uid-hub" || q.ExpiresAt.Sub(q.RequestedAt) != LocalRequestTTL {
		t.Fatalf("request: %+v", q)
	}

	// Still needs an operator; the approver becomes the contact.
	h.person("op", "op@example.org")
	if _, err := h.svc.Approve(ctx, "op", id, ""); err != nil {
		t.Fatal(err)
	}
	if c, st := h.call(agent, "GET", "/engine/v1/enrollments/"+id, nil); c != 200 || st["state"] != api.StateApproved {
		t.Fatalf("status: %d %v", c, st)
	}
	sites, _ := h.svc.ListSites(ctx, "op")
	if len(sites) != 1 || sites[0].Name != "hub-site" || len(sites[0].Contacts) != 1 || sites[0].Contacts[0] != "op@example.org" {
		t.Fatalf("sites: %+v", sites)
	}
}

func TestLocalSiteRejectedAndExpired(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	dir := t.TempDir()
	h.svc.LocalSite = &LocalSite{Name: "hub-site", Dir: dir}
	agent := agentKey(t)
	fp, _ := proof.Thumbprint(proof.PublicJWK(agent))
	writeLocal(t, dir, "hub-site", fp)
	body := api.DeviceEnrollmentRequest{SiteName: "hub-site", PublicKey: proof.PublicJWK(agent)}

	_, out := h.call(agent, "POST", "/engine/v1/local-enrollments", body)
	id := out["id"].(string)
	// An unanswered request expires, and asking again renews it.
	h.now = h.now.Add(LocalRequestTTL + time.Hour)
	if q, _ := h.svc.GetRequest(ctx, id); q.State != api.StateExpired {
		t.Fatalf("not expired: %s", q.State)
	}
	if _, out := h.call(agent, "POST", "/engine/v1/local-enrollments", body); out["id"] != id || out["state"] != api.StatePending {
		t.Fatalf("renewed: %v", out)
	}
	// A rejected request stays rejected for that key.
	if err := h.svc.Reject(ctx, "op", id, "no"); err != nil {
		t.Fatal(err)
	}
	if _, out := h.call(agent, "POST", "/engine/v1/local-enrollments", body); out["state"] != api.StateRejected {
		t.Fatalf("after rejection: %v", out)
	}
}

// ADR-0027 §4: per-network caps on open join codes, and per-person caps on
// join requests; one network or person can't crowd everyone else out.
func TestEnrollmentQuotas(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	// Three open codes per network (all of these come from 127.0.0.1)...
	keys := []ed25519.PrivateKey{agentKey(t), agentKey(t), agentKey(t)}
	var codes []string
	for i, k := range keys {
		_, c := h.start(k, fmt.Sprintf("site-%d", i))
		codes = append(codes, c)
	}
	// ...a fourth cluster from the same network is told to slow down...
	fourth := agentKey(t)
	code, body := h.call(fourth, "POST", "/engine/v1/device-enrollments", api.DeviceEnrollmentRequest{
		SiteName: "site-x", PublicKey: proof.PublicJWK(fourth), AgentVersion: "test"})
	if code != http.StatusTooManyRequests || body["reason"] != "RateLimited" {
		t.Fatalf("fourth code from one network: %d %v", code, body)
	}
	// ...while one of the three asking again (a new code for its own key) is fine.
	h.start(keys[0], "site-0")

	// Per person: two join requests waiting at once.
	h.person("ann", "ann@uni.example")
	for i := 0; i < 2; i++ {
		inv := h.invite(fmt.Sprintf("site-%d", i+1), "ann")
		if _, err := h.svc.ConfirmDevice(ctx, "ann", codes[i+1], inv.ID); err != nil {
			t.Fatalf("join %d: %v", i, err)
		}
	}
	_, c := h.start(agentKey(t), "site-9") // keys[1], keys[2] were confirmed: room again on this network
	inv := h.invite("site-9", "ann")
	var ve ValidationError
	if _, err := h.svc.ConfirmDevice(ctx, "ann", c, inv.ID); !errors.As(err, &ve) {
		t.Fatalf("third pending join: %v", err)
	}
}

func TestSourceNet(t *testing.T) {
	for ip, want := range map[string]string{
		"192.0.2.7":              "192.0.2.7/32",
		"::ffff:192.0.2.7":       "192.0.2.7/32",
		"2001:db8:1:2ff::1":      "2001:db8:1:200::/56",
		"2001:db8:1:2aa:abcd::9": "2001:db8:1:200::/56",
		"192.0.2.7:4321":         "192.0.2.7/32",
		"nonsense":               "",
	} {
		if got := SourceNet(ip); got != want {
			t.Errorf("%s: %q, want %q", ip, got, want)
		}
	}
}

// A flood of networks can't reset everyone's limits: when the table is full
// of busy networks, new ones wait; idle ones are forgotten first.
func TestLimiterEviction(t *testing.T) {
	a := &AgentAPI{JoinBurst: 1, JoinEvery: 50 * time.Millisecond}
	for i := 0; i < maxLimiters; i++ {
		a.allow(fmt.Sprintf("net-%d", i))
	}
	if a.allow("victim") {
		t.Fatal("a full table of busy networks admitted a new one")
	}
	if a.allow("net-1") {
		t.Fatal("a busy network got another code at once")
	}
	time.Sleep(60 * time.Millisecond) // everyone's limiter refills: idle
	if !a.allow("newcomer") {
		t.Fatal("idle networks weren't forgotten")
	}
}

// ADR-0027 §5: a join is one-shot. Once a cluster's key has joined (or is
// waiting), it can't start another join, and the credential is handed over
// only for a short while after the first pickup, and never after the
// site's key has rotated.
func TestJoinIsSpent(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.person("ann", "ann@uni.example")
	key := agentKey(t)
	_, code := h.start(key, "alpha")
	inv := h.invite("alpha", "ann")
	q, err := h.svc.ConfirmDevice(ctx, "ann", code, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	fp, _ := proof.Thumbprint(proof.PublicJWK(key))
	start := func() (int, map[string]any) {
		return h.call(key, "POST", "/engine/v1/device-enrollments", api.DeviceEnrollmentRequest{
			SiteName: "alpha", PublicKey: proof.PublicJWK(key), AgentVersion: "test"})
	}
	if c, b := start(); c != 400 {
		t.Fatalf("a waiting key started another join: %d %v", c, b)
	}
	if _, err := h.svc.Approve(ctx, "op", q.ID, ""); err != nil {
		t.Fatal(err)
	}
	if c, b := start(); c != 400 {
		t.Fatalf("a joined key started another join: %d %v", c, b)
	}
	// The invitation and the code are spent too.
	if _, err := h.svc.ConfirmDevice(ctx, "ann", code, inv.ID); err == nil {
		t.Fatal("code reused")
	}
	// First pickup, and a retry soon after: the credential.
	for i := 0; i < 2; i++ {
		st, err := h.svc.Status(ctx, q.ID, fp)
		if err != nil || st.Credential == nil {
			t.Fatalf("pickup %d: %v %+v", i, err, st)
		}
	}
	// Later: the join is spent.
	h.now = h.now.Add(CredentialPickup + time.Minute)
	if st, err := h.svc.Status(ctx, q.ID, fp); err != nil || st.Credential != nil || st.State != api.StateApproved {
		t.Fatalf("after the pickup window: %v %+v", err, st)
	}
	// Someone else's key gets nothing at all.
	if _, err := h.svc.Status(ctx, q.ID, "not-the-key"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another key: %v", err)
	}
}
