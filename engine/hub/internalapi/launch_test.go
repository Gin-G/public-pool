// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package internalapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Gin-G/public-pool/engine/api"
	"github.com/Gin-G/public-pool/engine/homefiles"
	"github.com/Gin-G/public-pool/engine/hub/access"
	"github.com/Gin-G/public-pool/engine/hub/enrollment"
	"github.com/Gin-G/public-pool/engine/hub/homestore"
	"github.com/Gin-G/public-pool/engine/hub/limits"
	"github.com/Gin-G/public-pool/engine/hub/store/storetest"
	"github.com/Gin-G/public-pool/engine/hub/templates"
	"github.com/Gin-G/public-pool/engine/hub/workorders"
	"github.com/Gin-G/public-pool/engine/keys"
	"github.com/Gin-G/public-pool/engine/proof"
)

// A launch through the internal API carries what the hub resolved for the
// site: here, the session timeouts (ADR-0033), the site's own idle timeout
// and its chart's cap on wall time.
func TestLaunchCarriesTimeouts(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	orders := &workorders.Service{Store: st, Signer: keys.NewMemory()}
	catalog := &templates.Service{Store: st}
	quotas := &limits.Service{Store: st, TimeoutDefaults: limits.TimeoutDefaults{Idle: 2 * time.Hour, MaxLifetime: 7 * 24 * time.Hour}}
	a := &API{Auth: fakeAuth{}, Callers: []string{"system:serviceaccount:pp:services"}, Store: st, Orders: orders,
		Access: &access.Service{Store: st, Sessions: orders}, Templates: catalog, Limits: quotas}
	mux := http.NewServeMux()
	a.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// site-a, joined by adm, who is its admin and may launch there.
	if _, err := st.SeedOperators(ctx, []string{"op"}); err != nil {
		t.Fatal(err)
	}
	en := &enrollment.Service{Store: st, DefaultTTL: time.Hour, VerificationURI: "https://pool.test/join"}
	if err := en.SignedIn(ctx, enrollment.Person{Sub: "adm", Email: "adm@x.example", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	key, _ := proof.NewKey()
	jwk := proof.PublicJWK(key)
	fp, _ := proof.Thumbprint(jwk)
	inv, _ := en.CreateInvitation(ctx, "op", "site-a", "adm", 0, "")
	dev, err := en.StartDevice(ctx, api.DeviceEnrollmentRequest{SiteName: "site-a", PublicKey: jwk}, fp, "test")
	if err != nil {
		t.Fatal(err)
	}
	q, err := en.ConfirmDevice(ctx, "adm", dev.UserCode, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := en.Approve(ctx, "op", q.ID, ""); err != nil {
		t.Fatal(err)
	}
	offer, _ := json.Marshal(map[string]any{"phase": "Ready", "kinds": []string{"terminal", "web", "machine"},
		"templates": []map[string]any{{"name": "terminal", "kind": "terminal", "title": "Terminal", "image": "docker.io/tsl0922/ttyd:1.7.8"},
			{"name": "steam", "kind": "machine", "title": "Steam", "image": "docker.io/x/steam:1",
				"size": map[string]any{"name": "machine", "cpu": "6", "memory": "12Gi", "gpu": map[string]any{"count": 1, "resourceName": "nvidia.com/gpu"}}}},
		"console": map[string]any{"enabled": true}, "allowedRegistries": []string{"*"},
		"flavors":     []map[string]string{{"name": "small", "cpu": "1", "memory": "1Gi"}},
		"timeoutCaps": map[string]int64{"maxLifetimeSeconds": 3600}})
	if err := orders.PublishOffer(ctx, "site-a", offer); err != nil {
		t.Fatal(err)
	}
	thirty := 30 * time.Minute
	if err := quotas.SetTimeouts(ctx, "adm", "site-a", limits.Timeouts{Idle: &thirty}); err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256([]byte("adm-cookie"))
	now := time.Now().UTC()
	if _, err := st.Pool.Exec(ctx, `INSERT INTO engine.web_sessions (id_hash, sub, csrf, login_at, last_seen, expires_at, id_token, id_token_expires_at)
		VALUES ($1, 'adm', 'x', $2, $2, $3, 'header.claims.sig', $3)`, h[:], now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if err := (&homestore.Service{Store: st}).Save(ctx, "adm", homefiles.File{Path: ".bashrc", Content: "alias zz=1"}, true); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"site": "site-a", "type": workorders.TypeSession, "cookie": "adm-cookie", "template": "terminal"})
	req, _ := http.NewRequest("POST", srv.URL+"/internal/v1/work-orders", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer sa")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("launch: %d %s", resp.StatusCode, b)
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(b, &created)
	o, err := orders.Get(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Timeouts struct {
			IdleSeconds        int64 `json:"idleSeconds"`
			MaxLifetimeSeconds int64 `json:"maxLifetimeSeconds"`
		} `json:"timeouts"`
	}
	if err := json.Unmarshal(o.Payload, &p); err != nil || p.Timeouts.IdleSeconds != 1800 || p.Timeouts.MaxLifetimeSeconds != 3600 {
		t.Fatalf("payload timeouts: %s %v", o.Payload, err)
	}

	// ADR-0039: their settings files go to the site inside the signed order,
	// and nowhere else.
	if bytes.Contains(b, []byte("alias zz")) || bytes.Contains(o.Payload, []byte("alias zz")) {
		t.Fatalf("the files are in the answer or the stored payload: %s %s", b, o.Payload)
	}
	var jws string
	if err := st.Pool.QueryRow(ctx, "SELECT signed FROM engine.work_orders WHERE id = $1", created.ID).Scan(&jws); err != nil {
		t.Fatal(err)
	}
	claims, err := base64.RawURLEncoding.DecodeString(strings.Split(jws, ".")[1])
	if err != nil {
		t.Fatal(err)
	}
	var signed struct {
		Payload struct {
			Template json.RawMessage  `json:"template"`
			Files    []homefiles.File `json:"files"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(claims, &signed); err != nil || len(signed.Payload.Files) != 1 ||
		signed.Payload.Files[0].Content != "alias zz=1\n" || len(signed.Payload.Template) == 0 {
		t.Fatalf("signed payload: %s %v", claims, err)
	}

	// ADR-0034: a console template travels in full, a web one with its
	// port and path handling, for the agent to check.
	caps := templates.ParseCaps(offer)
	keep := false
	if err := catalog.SaveConsole(ctx, "adm", "site-a", templates.Template{Name: "app", Kind: "web", Title: "App",
		Image: "ghcr.io/lab/app:1", Port: 3000, StripPrefix: &keep}, caps, true); err != nil {
		t.Fatal(err)
	}
	body, _ = json.Marshal(map[string]string{"site": "site-a", "type": workorders.TypeSession, "cookie": "adm-cookie", "template": "app"})
	req, _ = http.NewRequest("POST", srv.URL+"/internal/v1/work-orders", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer sa")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	b, _ = io.ReadAll(resp2.Body)
	if resp2.StatusCode != http.StatusCreated {
		t.Fatalf("launch app: %d %s", resp2.StatusCode, b)
	}
	_ = json.Unmarshal(b, &created)
	o, _ = orders.Get(ctx, created.ID)
	var web struct {
		Template struct {
			Name, Kind, Image string
			Port              int32
			StripPrefix       *bool
		} `json:"template"`
	}
	if err := json.Unmarshal(o.Payload, &web); err != nil || web.Template.Kind != "web" || web.Template.Port != 3000 ||
		web.Template.StripPrefix == nil || *web.Template.StripPrefix || web.Template.Image != "ghcr.io/lab/app:1" {
		t.Fatalf("web payload: %s %v", o.Payload, err)
	}

	// ADR-0041: a machine's order counts what its site gave it, for limits.
	if _, err := st.Pool.Exec(ctx, "UPDATE engine.work_orders SET state = 'stopped' WHERE owner_sub = 'adm'"); err != nil {
		t.Fatal(err) // room under the two-session limit
	}
	one := 1 // GPUs are off for everyone until an admin raises the limit (ADR-0022)
	if err := quotas.Set(ctx, "adm", limits.ScopeSite, "site-a", "", limits.Limits{MaxGPUs: &one}); err != nil {
		t.Fatal(err)
	}
	body, _ = json.Marshal(map[string]string{"site": "site-a", "type": workorders.TypeSession, "cookie": "adm-cookie", "template": "steam"})
	req, _ = http.NewRequest("POST", srv.URL+"/internal/v1/work-orders", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer sa")
	resp3, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	b, _ = io.ReadAll(resp3.Body)
	if resp3.StatusCode != http.StatusCreated {
		t.Fatalf("launch steam: %d %s", resp3.StatusCode, b)
	}
	_ = json.Unmarshal(b, &created)
	o, _ = orders.Get(ctx, created.ID)
	var machine struct {
		Flavor    string           `json:"flavor"`
		Size      json.RawMessage  `json:"size"`
		Resources limits.Resources `json:"resources"`
	}
	if err := json.Unmarshal(o.Payload, &machine); err != nil || machine.Flavor != "machine" || machine.Size != nil ||
		machine.Resources != (limits.Resources{CPU: "6", Memory: "12Gi", GPUs: 1}) {
		t.Fatalf("machine payload: %s %v", o.Payload, err)
	}

	// ADR-0037: a site user launches only what a site admin approved.
	if err := en.SignedIn(ctx, enrollment.Person{Sub: "bob", Email: "bob@x.example", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	h = sha256.Sum256([]byte("bob-cookie"))
	if _, err := st.Pool.Exec(ctx, `INSERT INTO engine.web_sessions (id_hash, sub, csrf, login_at, last_seen, expires_at, id_token, id_token_expires_at)
		VALUES ($1, 'bob', 'x', $2, $2, $3, 'header.claims.sig', $3)`, h[:], now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	post := func(path string, in map[string]string) (int, []byte) {
		t.Helper()
		body, _ := json.Marshal(in)
		req, _ := http.NewRequest("POST", srv.URL+path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer sa")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	launch := func(template string) (int, []byte) {
		return post("/internal/v1/work-orders", map[string]string{"site": "site-a", "type": workorders.TypeSession, "cookie": "bob-cookie", "template": template, "flavor": "small"})
	}
	if code, b := launch("terminal"); code != http.StatusForbidden {
		t.Fatalf("no access at all: %d %s", code, b)
	}
	roles, err := a.Access.Roles(ctx, "adm")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Access.Grant(ctx, "adm", roles, "site-a", "bob", access.RoleUser); err != nil {
		t.Fatal(err)
	}
	if code, b := launch("terminal"); code != http.StatusForbidden {
		t.Fatalf("a site user with nothing approved: %d %s", code, b)
	}
	if err := a.Access.SetApprovals(ctx, "adm", roles, "site-a", "bob", []access.Approval{{Template: "terminal", Size: "small"}}); err != nil {
		t.Fatal(err)
	}
	if code, b := launch("terminal"); code != http.StatusCreated {
		t.Fatalf("approved: %d %s", code, b)
	}
	if code, b := launch("app"); code != http.StatusForbidden {
		t.Fatalf("another app: %d %s", code, b)
	}
	code, b := post("/internal/v1/web-sessions:resolve", map[string]string{"cookie": "bob-cookie"})
	var who WebSession
	if err := json.Unmarshal(b, &who); err != nil || code != 200 || len(who.LaunchApps["site-a"]) != 1 || who.LaunchApps["site-a"]["terminal"][0] != "small" {
		t.Fatalf("resolve: %d %s", code, b)
	}
}
