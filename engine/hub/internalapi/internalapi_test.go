// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package internalapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/hub/enrollment"
	"github.com/Gin-G/public-pool-src/engine/hub/store/storetest"
	"github.com/Gin-G/public-pool-src/engine/hub/workorders"
	"github.com/Gin-G/public-pool-src/engine/keys"
	"github.com/Gin-G/public-pool-src/engine/proof"
)

type fakeAuth struct{}

func (fakeAuth) Authenticate(_ context.Context, tok string) (string, error) {
	return "system:serviceaccount:rp:services", nil
}

// ADR-0027 §2: reads answer only for the person signed in with the
// X-RP-Session cookie. No owner parameter, no "everyone", no path tricks,
// and never another person's order or a signed order.
func TestReadsAreTheCallersOnly(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	orders := &workorders.Service{Store: st, Signer: keys.NewMemory()}
	a := &API{Auth: fakeAuth{}, Callers: []string{"system:serviceaccount:rp:services"}, Store: st, Orders: orders}
	mux := http.NewServeMux()
	a.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	login := func(sub, cookie string) {
		h := sha256.Sum256([]byte(cookie))
		now := time.Now().UTC()
		if _, err := st.Pool.Exec(ctx, `INSERT INTO engine.web_sessions (id_hash, sub, csrf, login_at, last_seen, expires_at)
			VALUES ($1, $2, 'x', $3, $3, $4)`, h[:], sub, now, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	login("jane", "jane-cookie")
	login("max", "max-cookie")
	// A joined site (the real enrollment flow), and an order for each of them.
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
	var janes, maxs string
	for _, o := range []struct {
		owner string
		id    *string
	}{{"jane", &janes}, {"max", &maxs}} {
		if err := st.Pool.QueryRow(ctx, `INSERT INTO engine.work_orders (site_name, type, owner_sub, payload, route_id, state, created_at, updated_at, signed)
			VALUES ('site-a', 'session.v1', $1, '{}', $2, 'queued', now(), now(), 'secret.jws.with-id-token') RETURNING id`,
			o.owner, map[string]string{"jane": "abcdefghijklmnop", "max": "bcdefghijklmnopq"}[o.owner]).Scan(o.id); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path, cookie string) (int, string) {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		req.Header.Set("Authorization", "Bearer sa")
		if cookie != "" {
			req.Header.Set(SessionHeader, cookie)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// Her list: only hers, never a signed order.
	code, body := get("/internal/v1/work-orders", "jane-cookie")
	var list []map[string]any
	_ = json.Unmarshal([]byte(body), &list)
	if code != 200 || len(list) != 1 || list[0]["owner"] != "jane" || strings.Contains(body, "secret.jws") {
		t.Fatalf("her list: %d %s", code, body)
	}
	// Naming an owner changes nothing; no cookie, or a forged one, is refused.
	if _, body := get("/internal/v1/work-orders?owner=max", "jane-cookie"); strings.Contains(body, `"owner":"max"`) {
		t.Fatalf("owner parameter honoured: %s", body)
	}
	if _, body := get("/internal/v1/work-orders?owner=", "jane-cookie"); strings.Contains(body, `"owner":"max"`) {
		t.Fatalf("empty owner listed everyone: %s", body)
	}
	for _, c := range []string{"", "forged"} {
		for _, p := range []string{"/internal/v1/work-orders", "/internal/v1/work-orders/" + janes, "/internal/v1/usage", "/internal/v1/favorites"} {
			if code, _ := get(p, c); code != http.StatusUnauthorized {
				t.Errorf("%s with cookie %q: %d", p, c, code)
			}
		}
	}
	// One order: hers, yes (without its signature); his, as if it didn't exist.
	if code, body := get("/internal/v1/work-orders/"+janes, "jane-cookie"); code != 200 || strings.Contains(body, "secret.jws") {
		t.Fatalf("her order: %d %s", code, body)
	}
	if code, _ := get("/internal/v1/work-orders/"+maxs, "jane-cookie"); code != http.StatusNotFound {
		t.Fatalf("his order: %d", code)
	}
	// Path tricks never reach the list or another order.
	for _, p := range []string{"/internal/v1/work-orders/.", "/internal/v1/work-orders/%2e", "/internal/v1/work-orders/" + maxs + "/..", "/internal/v1/work-orders/not-a-uuid"} {
		if _, body := get(p, "jane-cookie"); strings.Contains(body, `"owner":"max"`) || strings.Contains(body, "secret.jws") {
			t.Errorf("%s: %s", p, body)
		}
	}
	if _, err := orders.ListSessions(ctx, "", 50); err == nil {
		t.Fatal("ListSessions for everyone")
	}
}
