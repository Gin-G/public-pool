// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package access_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Gin-G/public-pool/engine/hub/access"
	"github.com/Gin-G/public-pool/engine/hub/templates"
	"github.com/Gin-G/public-pool/engine/hub/workorders"
)

// "Yes, this user can use VS Code with 2 CPU and 8 GB; no, this user can't
// run Steam" (ADR-0037).
func TestApprovals(t *testing.T) {
	f := setup(t)
	may := func(sub, template, size string) bool { return f.roles(sub).MayLaunch("alpha", template, size) }
	vscode := access.Approval{Template: "vscode", Size: "small"}

	// Admins and operators launch anything; a new site user nothing.
	if !may("ann", "steam", "large") || !may("op", "steam", "large") {
		t.Fatal("site admins, and operators by default, may launch anything")
	}
	if _, err := f.svc.Grant(f.ctx, "op", f.roles("op"), "alpha", "bob", access.RoleUser); err != nil {
		t.Fatal(err)
	}
	if !f.mayLaunch("bob", "alpha") || may("bob", "vscode", "small") {
		t.Fatal("a site user has access to the site, and nothing approved")
	}

	// Only the site's admins approve: not an operator, not bob.
	if _, err := f.svc.Grant(f.ctx, "op", f.roles("op"), "alpha", "bob", access.RoleUser, vscode); !refused(err) {
		t.Fatalf("an operator approving: %v", err)
	}
	if err := f.svc.SetApprovals(f.ctx, "op", f.roles("op"), "alpha", "bob", access.Everything); !refused(err) {
		t.Fatalf("an operator setting approvals: %v", err)
	}
	if err := f.svc.SetApprovals(f.ctx, "bob", f.roles("bob"), "alpha", "bob", access.Everything); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("bob approving himself: %v", err)
	}
	if _, err := f.svc.Grant(f.ctx, "ann", f.roles("ann"), "alpha", "bob", access.RoleUser, vscode); err != nil {
		t.Fatal(err)
	}
	if !may("bob", "vscode", "small") || may("bob", "vscode", "large") || may("bob", "steam", "small") {
		t.Fatalf("bob: %+v", f.roles("bob").Approvals)
	}

	// Any size of one app; a size of any app; bad names and strangers refused.
	set := func(list ...access.Approval) {
		t.Helper()
		if err := f.svc.SetApprovals(f.ctx, "ann", f.roles("ann"), "alpha", "bob", list); err != nil {
			t.Fatal(err)
		}
	}
	set(access.Approval{Template: "vscode", Size: access.Any}, vscode, access.Approval{Template: access.Any, Size: "small"})
	if !may("bob", "vscode", "large") || !may("bob", "steam", "small") || may("bob", "steam", "large") {
		t.Fatalf("wildcards: %+v", f.roles("bob").Approvals)
	}
	if got := access.Summary(f.roles("bob").Approvals["alpha"]); got != "every app (small); vscode (any size)" {
		t.Fatalf("summary: %q", got)
	}
	if err := f.svc.SetApprovals(f.ctx, "ann", f.roles("ann"), "alpha", "bob", []access.Approval{{Template: "a b", Size: "small"}}); !refused(err) {
		t.Fatalf("bad name: %v", err)
	}
	if err := f.svc.SetApprovals(f.ctx, "ann", f.roles("ann"), "alpha", "dan", nil); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("someone who isn't a site user: %v", err)
	}

	// Narrowing stops only the sessions no longer covered.
	launch := func(template, size string) string {
		t.Helper()
		o, err := f.orders.Create(f.ctx, "alpha", workorders.TypeSession, "bob",
			json.RawMessage(fmt.Sprintf(`{"template":{"name":%q},"flavor":%q}`, template, size)), "")
		if err != nil {
			t.Fatal(err)
		}
		return o.ID
	}
	state := func(id string) string { o, _ := f.orders.Get(f.ctx, id); return o.State }
	kept, steam, large := launch("vscode", "small"), launch("steam", "small"), launch("vscode", "large")
	set(vscode)
	if state(kept) != workorders.StateQueued || state(steam) != workorders.StateStopped || state(large) != workorders.StateStopped {
		t.Fatalf("after narrowing: kept %s, steam %s, large %s", state(kept), state(steam), state(large))
	}

	// Removing him drops the approvals; coming back starts with none.
	if err := f.svc.Revoke(f.ctx, "ann", f.roles("ann"), "alpha", "bob", access.RoleUser); err != nil {
		t.Fatal(err)
	}
	if state(kept) != workorders.StateStopped {
		t.Fatal("removal stops the rest")
	}
	if _, err := f.svc.Grant(f.ctx, "ann", f.roles("ann"), "alpha", "bob", access.RoleUser); err != nil {
		t.Fatal(err)
	}
	if may("bob", "vscode", "small") {
		t.Fatal("approvals came back with the role")
	}

	// A demoted admin is a site user with nothing approved.
	if _, err := f.svc.Grant(f.ctx, "ann", f.roles("ann"), "alpha", "dan", access.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Revoke(f.ctx, "ann", f.roles("ann"), "alpha", "dan", access.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if !f.mayLaunch("dan", "alpha") || may("dan", "vscode", "small") {
		t.Fatal("a demoted admin keeps the site, not everything on it")
	}
}

// Approvals given to an email wait for its first sign-in, and an operator
// adding the same person again doesn't change them.
func TestPendingApprovals(t *testing.T) {
	f := setup(t)
	want := access.Approval{Template: "vscode", Size: "small"}
	if _, err := f.svc.Grant(f.ctx, "ann", f.roles("ann"), "alpha", "cara@uni.example", access.RoleUser, want); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Grant(f.ctx, "op", f.roles("op"), "alpha", "cara@uni.example", access.RoleUser); err != nil {
		t.Fatal(err)
	}
	p, err := f.svc.ListPending(f.ctx, "alpha")
	if err != nil || len(p) != 1 || !slices.Equal(p[0].Approvals, []access.Approval{want}) {
		t.Fatalf("pending: %+v %v", p, err)
	}
	f.signIn("cara", "cara@uni.example")
	if err := f.svc.Claim(f.ctx, "cara", "cara@uni.example", true); err != nil {
		t.Fatal(err)
	}
	if r := f.roles("cara"); !r.MayLaunch("alpha", "vscode", "small") || r.MayLaunch("alpha", "vscode", "large") {
		t.Fatalf("cara: %+v", r)
	}
}

// Deleting a console template drops its approvals and requests, so another
// one of the same name starts with none.
func TestDeletedTemplateDropsApprovals(t *testing.T) {
	f := setup(t)
	cat := &templates.Service{Store: f.orders.Store, Now: func() time.Time { return time.Now().UTC() }}
	raw, _ := json.Marshal(map[string]any{"phase": "Ready", "kinds": []string{"web"}, "console": map[string]any{"enabled": true}, "allowedRegistries": []string{"*"}})
	caps := templates.ParseCaps(raw)
	app := templates.Template{Name: "game", Kind: "web", Title: "Game", Image: "ghcr.io/x/game:1", Port: 8080}
	if err := cat.SaveConsole(f.ctx, "ann", "alpha", app, caps, true); err != nil {
		t.Fatal(err)
	}
	both := []access.Approval{{Template: "game", Size: "small"}, {Template: "vscode", Size: "small"}}
	for _, who := range []string{"bob", "cara@uni.example"} {
		if _, err := f.svc.Grant(f.ctx, "ann", f.roles("ann"), "alpha", who, access.RoleUser, both...); err != nil {
			t.Fatal(err)
		}
	}
	q, err := f.svc.RequestAccess(f.ctx, "dan", "alpha", "game", "small", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := cat.DeleteConsole(f.ctx, "ann", "alpha", "game"); err != nil {
		t.Fatal(err)
	}
	if r := f.roles("bob"); r.MayLaunch("alpha", "game", "small") || !r.MayLaunch("alpha", "vscode", "small") {
		t.Fatalf("bob after the delete: %+v", r.Approvals)
	}
	if p, _ := f.svc.ListPending(f.ctx, "alpha"); len(p) != 1 || !slices.Equal(p[0].Approvals, both[1:]) {
		t.Fatalf("pending after the delete: %+v", p)
	}
	if q, _ = f.svc.GetRequest(f.ctx, q.ID); q.State != "declined" {
		t.Fatalf("request after the delete: %+v", q)
	}
}
