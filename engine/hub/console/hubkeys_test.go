// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/hub/limits"
	"github.com/Gin-G/public-pool-src/engine/hub/templates"
	"github.com/Gin-G/public-pool-src/engine/hub/workorders"
	"github.com/Gin-G/public-pool-src/engine/keys"
)

// ADR-0031: a site reports the hub keys announced to it; one this hub's key
// store didn't make is shown as a compromise, on the site's page and its
// tile, while the hub's own rotation is shown plainly.
func TestForeignHubKey(t *testing.T) {
	e := newEnv(t)
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	e.signIn("ann-sub", "ann@uni.example", time.Minute)
	e.activeSite("alpha", "ann-sub")
	hub := keys.NewMemory()
	e.c.cfg.Orders = &workorders.Service{Store: e.svc.Store, Signer: hub}
	cur, _ := hub.Current(context.Background())
	thief, _ := keys.NewMemory().Current(context.Background())

	report := func(pending ...string) {
		t.Helper()
		r := api.HubKeyTrust{Trusted: []string{"old"}}
		now := time.Now()
		for _, kid := range pending {
			r.Pending = append(r.Pending, api.PendingHubKey{Kid: kid, Since: now, TrustedFrom: now.Add(7 * 24 * time.Hour)})
		}
		b, _ := json.Marshal(map[string]any{"phase": "Ready", "hubKeys": r})
		if _, err := e.svc.Store.Pool.Exec(context.Background(), "UPDATE engine.sites SET offer = $1, last_seen = now() WHERE name = 'alpha'", b); err != nil {
			t.Fatal(err)
		}
	}

	report(cur.Kid)
	page := op.get("/sites/alpha").Body.String()
	if !strings.Contains(page, "New key") || strings.Contains(page, "store didn") {
		t.Fatal("the hub's own rotation is shown as routine")
	}
	if strings.Contains(op.get("/").Body.String(), "unknown hub key") {
		t.Fatal("a routine rotation flagged on the tile")
	}

	report(cur.Kid, thief.Kid)
	page = op.get("/sites/alpha").Body.String()
	if !strings.Contains(page, "store didn") || !strings.Contains(page, thief.Kid) {
		t.Fatal("a key the hub's store didn't make isn't flagged on the site page")
	}
	if !strings.Contains(op.get("/").Body.String(), "unknown hub key") {
		t.Fatal("a foreign key isn't flagged on the operator's tile")
	}
}

// ADR-0032: a site that pins its own version of a template's image runs
// it, and the console says so, on the site's page and the operators'
// Templates tab; with pinnedOnly, templates it doesn't pin aren't offered.
func TestSiteImagePins(t *testing.T) {
	e := newEnv(t)
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	e.signIn("ann-sub", "ann@uni.example", time.Minute)
	e.activeSite("alpha", "ann-sub")
	if err := e.c.cfg.Templates.SyncOfficial(context.Background(), templates.Official); err != nil {
		t.Fatal(err)
	}
	tpls, err := e.c.cfg.Templates.List(context.Background())
	if err != nil || len(tpls) == 0 {
		t.Fatalf("catalog: %v", err)
	}
	var jl string
	for _, tp := range tpls {
		if tp.Kind == "jupyterlab" {
			jl = tp.Image
		}
	}
	repo := jl[:strings.IndexAny(jl, ":@")]
	pin := repo + ":older@sha256:" + strings.Repeat("5", 64)
	offer := func(pinnedOnly bool) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"phase": "Ready", "kinds": []string{"jupyterlab", "terminal"},
			"allowedRegistries": []string{"quay.io", "docker.io"}, "flavors": []map[string]string{{"name": "small", "cpu": "1", "memory": "1Gi"}},
			"imagePins": []string{pin}, "pinnedOnly": pinnedOnly})
		if _, err := e.svc.Store.Pool.Exec(context.Background(), "UPDATE engine.sites SET offer = $1, last_seen = now() WHERE name = 'alpha'", b); err != nil {
			t.Fatal(err)
		}
	}
	offer(false)
	page := op.get("/sites/alpha?tab=apps").Body.String()
	if !strings.Contains(page, "runs its own version") || !strings.Contains(page, pin) {
		t.Fatal("the site page doesn't show the site's own version")
	}
	if tab := op.get("/?tab=templates").Body.String(); !strings.Contains(tab, "Another version at alpha") {
		t.Fatal("the Templates tab doesn't flag the site's version")
	}
	offer(true)
	if page := op.get("/sites/alpha?tab=apps").Body.String(); !strings.Contains(page, "pins none for") {
		t.Fatal("with pinnedOnly, an unpinned template isn't shown as blocked")
	}
}

// ADR-0033: operators set the pool's session timeouts and a site's admins
// their site's, in the console; a site shows where each value comes from.
func TestTimeoutPages(t *testing.T) {
	e := newEnv(t)
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	ann := e.signIn("ann-sub", "ann@uni.example", time.Minute)
	bob := e.signIn("bob-sub", "bob@uni.example", time.Minute)
	e.activeSite("alpha", "ann-sub")
	e.c.cfg.Limits.TimeoutDefaults = limits.TimeoutDefaults{Idle: 2 * time.Hour, MaxLifetime: 7 * 24 * time.Hour}

	if body := op.get("/?tab=limits").Body.String(); !strings.Contains(body, "Session timeouts") || !strings.Contains(body, "built-in default") {
		t.Fatalf("the operators' Limits tab shows the timeouts: %s", body[max(0, len(body)-1500):])
	}
	if w := ann.post("/timeouts", url.Values{"idle": {"1h"}}); w.Code != http.StatusForbidden {
		t.Fatalf("a site admin set the pool's timeouts: %d", w.Code)
	}
	if loc := op.post("/timeouts", url.Values{"idle": {"1h"}, "max_lifetime": {"3d"}}).Header().Get("Location"); !strings.Contains(loc, "flash=") {
		t.Fatalf("pool timeouts: %s", loc)
	}
	page := ann.get("/sites/alpha?tab=limits").Body.String()
	if !strings.Contains(page, "<strong>1h</strong> <span class=\"hint\">the pool") || !strings.Contains(page, "<strong>3d</strong>") {
		t.Fatal("the site inherits the pool's timeouts")
	}
	if loc := ann.post("/sites/alpha/timeouts", url.Values{"idle": {"30m"}}).Header().Get("Location"); !strings.Contains(loc, "flash=") {
		t.Fatalf("site timeouts: %s", loc)
	}
	if page := ann.get("/sites/alpha?tab=limits").Body.String(); !strings.Contains(page, "<strong>30m</strong> <span class=\"hint\">set for this site") {
		t.Fatal("the site's own idle timeout")
	}
	if loc := ann.post("/sites/alpha/timeouts", url.Values{"idle": {"soon"}}).Header().Get("Location"); !strings.Contains(loc, "error=") {
		t.Fatalf("a nonsense timeout: %s", loc)
	}
	if w := bob.post("/sites/alpha/timeouts", url.Values{"idle": {"1m"}}); w.Code != http.StatusNotFound {
		t.Fatalf("someone else set alpha's timeouts: %d", w.Code)
	}
}
