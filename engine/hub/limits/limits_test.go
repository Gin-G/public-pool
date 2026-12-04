// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package limits_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/hub/enrollment"
	"github.com/Gin-G/public-pool-src/engine/hub/limits"
	"github.com/Gin-G/public-pool-src/engine/hub/store"
	"github.com/Gin-G/public-pool-src/engine/hub/store/storetest"
	"github.com/Gin-G/public-pool-src/engine/hub/workorders"
	"github.com/Gin-G/public-pool-src/engine/keys"
	"github.com/Gin-G/public-pool-src/engine/proof"
)

func joinSite(t *testing.T, st *store.Store, name string) {
	t.Helper()
	ctx := context.Background()
	if _, err := st.SeedOperators(ctx, []string{"op"}); err != nil {
		t.Fatal(err)
	}
	e := &enrollment.Service{Store: st, DefaultTTL: time.Hour, VerificationURI: "https://pool.test/join"}
	if err := e.SignedIn(ctx, enrollment.Person{Sub: "admin-" + name, Email: "admin-" + name + "@uni.example", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	key, _ := proof.NewKey()
	jwk := proof.PublicJWK(key)
	fp, _ := proof.Thumbprint(jwk)
	inv, err := e.CreateInvitation(ctx, "op", name, "admin-"+name, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	dev, err := e.StartDevice(ctx, api.DeviceEnrollmentRequest{SiteName: name, PublicKey: jwk}, fp, "test")
	if err != nil {
		t.Fatal(err)
	}
	q, err := e.ConfirmDevice(ctx, "admin-"+name, dev.UserCode, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Approve(ctx, "op", q.ID, ""); err != nil {
		t.Fatal(err)
	}
	storetest.ReadyOffer(t, st, name)
}

func n(i int) *int { return &i }

func TestLimits(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	joinSite(t, st, "a")
	joinSite(t, st, "b")
	if err := (&enrollment.Service{Store: st}).SignedIn(ctx, enrollment.Person{Sub: "jane", Email: "jane@uni.example", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	svc := &limits.Service{Store: st}
	orders := &workorders.Service{Store: st, Signer: keys.NewMemory()}
	small := limits.Resources{CPU: "2", Memory: "4Gi"}
	gpu := limits.Resources{CPU: "4", Memory: "16Gi", GPUs: 1}
	launch := func(sub, site string, r limits.Resources) error {
		t.Helper()
		if err := svc.Admit(ctx, sub, site, 0, r); err != nil {
			return err
		}
		p, _ := json.Marshal(map[string]any{"resources": r})
		_, err := orders.Create(ctx, site, workorders.TypeSession, sub, p, "")
		if err != nil {
			t.Fatal(err)
		}
		return nil
	}
	refused := func(err error, want string) {
		t.Helper()
		var ve limits.ValidationError
		if !errors.As(err, &ve) || !strings.Contains(ve.Msg, want) {
			t.Fatalf("want a refusal mentioning %q, got %v", want, err)
		}
	}

	// Defaults: 2 sessions per person per site, no GPUs.
	refused(svc.Admit(ctx, "jane", "a", 0, gpu), "no GPUs")
	for range 2 {
		if err := launch("jane", "a", small); err != nil {
			t.Fatal(err)
		}
	}
	refused(launch("jane", "a", small), "your limit at a: 2 sessions")
	// Another site has its own count.
	if err := launch("jane", "b", small); err != nil {
		t.Fatal(err)
	}

	// Pool-wide limits count every site together.
	if err := svc.Set(ctx, "op", limits.ScopePool, "", "jane@uni.example", limits.Limits{MaxCPU: "6"}); err != nil {
		t.Fatal(err)
	}
	refused(launch("jane", "b", small), "across the pool: 6 CPU")

	// The site's admin lets jane use a GPU there; the pool limit still applies.
	if err := svc.Set(ctx, "admin-b", limits.ScopeSite, "b", "jane", limits.Limits{MaxSessions: n(4), MaxGPUs: n(1)}); err != nil {
		t.Fatal(err)
	}
	refused(svc.Admit(ctx, "jane", "b", 0, gpu), "across the pool")
	if err := svc.Set(ctx, "op", limits.ScopePool, "", "jane", limits.Limits{}); err != nil { // removed
		t.Fatal(err)
	}
	if err := launch("jane", "b", gpu); err != nil {
		t.Fatal(err)
	}
	refused(launch("jane", "b", gpu), "1 GPU at a time")

	// Site totals: everyone together at a site.
	if err := svc.Set(ctx, "admin-b", limits.ScopeSiteTotal, "b", "", limits.Limits{MaxSessions: n(2)}); err != nil {
		t.Fatal(err)
	}
	refused(launch("jane", "b", small), "b is at its limit for everyone")

	// Stopped sessions don't count.
	live, _ := orders.ListSessions(ctx, "jane", 10)
	for _, o := range live {
		if o.Site == "b" {
			if _, err := st.Pool.Exec(ctx, "UPDATE engine.work_orders SET state = 'stopped' WHERE id = $1", o.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := launch("jane", "b", small); err != nil {
		t.Fatalf("after stopping: %v", err)
	}

	// Validation.
	var ve limits.ValidationError
	if err := svc.Set(ctx, "op", limits.ScopePool, "", "", limits.Limits{MaxCPU: "lots"}); !errors.As(err, &ve) {
		t.Fatalf("bad quantity: %v", err)
	}
	if err := svc.Set(ctx, "op", limits.ScopePool, "", "nobody@nowhere.example", limits.Limits{MaxSessions: n(1)}); !errors.As(err, &ve) {
		t.Fatalf("unknown person: %v", err)
	}
	if err := svc.Set(ctx, "admin-a", limits.ScopeSiteTotal, "a", "jane", limits.Limits{MaxSessions: n(1)}); !errors.As(err, &ve) {
		t.Fatalf("site total for one person: %v", err)
	}
	rows, _ := svc.List(ctx, limits.ScopeSite, "b")
	if len(rows) != 1 || rows[0].Who != "jane@uni.example" || *rows[0].MaxGPUs != 1 {
		t.Fatalf("rows: %+v", rows)
	}
}
