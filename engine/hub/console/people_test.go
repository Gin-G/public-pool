// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/hub/store/storetest"
	"github.com/Gin-G/public-pool-src/engine/proof"
)

// activeSite enrolls and approves a site with admin as its first site admin.
func (e *env) activeSite(name, admin string) {
	e.t.Helper()
	ctx := context.Background()
	key, _ := proof.NewKey()
	jwk := proof.PublicJWK(key)
	fp, _ := proof.Thumbprint(jwk)
	inv, err := e.svc.CreateInvitation(ctx, "op-sub", name, admin, 0, "")
	if err != nil {
		e.t.Fatal(err)
	}
	dev, err := e.svc.StartDevice(ctx, api.DeviceEnrollmentRequest{SiteName: name, PublicKey: jwk}, fp, "test")
	if err != nil {
		e.t.Fatal(err)
	}
	q, err := e.svc.ConfirmDevice(ctx, admin, dev.UserCode, inv.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.svc.Approve(ctx, "op-sub", q.ID, ""); err != nil {
		e.t.Fatal(err)
	}
	storetest.ReadyOffer(e.t, e.svc.Store, name)
}

func TestManageAccess(t *testing.T) {
	e := newEnv(t)
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	ann := e.signIn("ann-sub", "ann@uni.example", time.Minute)
	e.signIn("bob-sub", "bob@uni.example", time.Minute)
	e.activeSite("alpha", "ann-sub")
	e.activeSite("beta", "ann-sub")

	// Adding someone who hasn't signed in, with sites: they get to launch
	// there at their first sign-in.
	tab := op.get("/?tab=people").Body.String()
	if !strings.Contains(tab, `name="site" value="alpha"`) || !strings.Contains(tab, "<th>Role</th>") {
		t.Fatal("the Add form offers the active sites, and People has a Role column")
	}
	w := op.post("/people", url.Values{"who": {"cat@uni.example"}, "site": {"alpha", "beta"}, "return": {"/?tab=people"}})
	if loc := w.Header().Get("Location"); !strings.Contains(loc, "flash=") || strings.Contains(loc, "error=") {
		t.Fatalf("add with sites: %s", loc)
	}
	cat := e.signIn("cat-sub", "cat@uni.example", time.Minute)
	// (The OIDC callback claims pending access at sign-in; signIn skips it.)
	if err := e.c.access.Claim(context.Background(), cat.sub, "cat@uni.example", true); err != nil {
		t.Fatal(err)
	}
	if roles, _ := e.c.access.Roles(context.Background(), cat.sub); !slices.Contains(roles.LaunchSites(), "alpha") || !slices.Contains(roles.LaunchSites(), "beta") || roles.MayManageSite("alpha") {
		t.Fatalf("cat may launch at alpha and beta, and manage neither: %+v", roles)
	}

	// The People list: one role each, and one Manage access button.
	tab = op.get("/?tab=people").Body.String()
	for _, want := range []string{`<span class="kind invited">hub operator</span>`, `<span class="kind request">site admin</span>`, `<span class="kind local">member</span>`, `href="/people/access?sub=bob-sub"`} {
		if !strings.Contains(tab, want) {
			t.Errorf("People tab lacks %s", want)
		}
	}
	if strings.Contains(tab, "Make member") || strings.Contains(tab, "Suspend</button>") {
		t.Error("the People list has only Manage access buttons")
	}

	// Manage access: bob becomes a site user at alpha, then admin, then user, then nothing.
	page := op.get("/people/access?sub=bob-sub")
	if page.Code != 200 || !strings.Contains(page.Body.String(), `aria-label="Access at alpha"`) {
		t.Fatalf("manage page: %d", page.Code)
	}
	set := func(role string) string {
		w := op.post("/people/site-role", url.Values{"sub": {"bob-sub"}, "site": {"alpha"}, "role": {role}})
		if !strings.HasPrefix(w.Header().Get("Location"), "/people/access?sub=bob-sub&") {
			t.Fatalf("set %q: %d %s", role, w.Code, w.Header().Get("Location"))
		}
		p, _ := e.c.access.GetPerson(context.Background(), "bob-sub")
		return p.SiteRole("alpha")
	}
	for _, step := range []struct{ to, want string }{{"user", "user"}, {"admin", "admin"}, {"user", "user"}, {"", ""}} {
		if got := set(step.to); got != step.want {
			t.Fatalf("set %q: bob is %q at alpha", step.to, got)
		}
	}
	// Hub role actions come back to the page.
	w = op.post("/people/operator", url.Values{"sub": {"bob-sub"}, "on": {"1"}, "return": {"/people/access?sub=bob-sub"}})
	if !strings.HasPrefix(w.Header().Get("Location"), "/people/access?sub=bob-sub&flash=") {
		t.Fatalf("make operator: %s", w.Header().Get("Location"))
	}

	// Only operators.
	if w := ann.get("/people/access?sub=bob-sub"); w.Code != 302 || w.Header().Get("Location") != "/my" {
		t.Fatalf("ann manage page: %d", w.Code)
	}
	if w := ann.post("/people/site-role", url.Values{"sub": {"bob-sub"}, "site": {"alpha"}, "role": {"user"}}); w.Code != 403 {
		t.Fatalf("ann set role: %d", w.Code)
	}
}

// A site that isn't Ready says so on its page, with the failing checks.
func TestSitePageShowsFailingChecks(t *testing.T) {
	e := newEnv(t)
	ann := e.signIn("ann-sub", "ann@uni.example", time.Minute)
	e.activeSite("alpha", "ann-sub")
	if _, err := e.svc.Store.Pool.Exec(context.Background(), `UPDATE engine.sites SET last_seen = now(), offer = $1 WHERE name = 'alpha'`,
		`{"phase":"Degraded","problems":[{"id":"PF-NETPOL-ENFORCED","result":"fail","reason":"NotEnforced"},{"id":"PF-INGRESS-CLASS","result":"warn","reason":"NotFound"}]}`); err != nil {
		t.Fatal(err)
	}
	page := ann.get("/sites/alpha").Body.String()
	for _, want := range []string{"No sessions launch here until every gating and blocking preflight check passes", "<code>PF-NETPOL-ENFORCED</code> fail: NotEnforced"} {
		if !strings.Contains(page, want) {
			t.Errorf("site page lacks %q", want)
		}
	}
	if strings.Contains(page, "PF-INGRESS-CLASS") {
		t.Error("a warning is listed as a failing check")
	}
}
