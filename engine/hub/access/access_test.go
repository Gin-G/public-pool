// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package access_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Gin-G/public-pool/engine/api"
	"github.com/Gin-G/public-pool/engine/hub/access"
	"github.com/Gin-G/public-pool/engine/hub/enrollment"
	"github.com/Gin-G/public-pool/engine/hub/store/storetest"
	"github.com/Gin-G/public-pool/engine/hub/workorders"
	"github.com/Gin-G/public-pool/engine/keys"
	"github.com/Gin-G/public-pool/engine/proof"
)

type fixture struct {
	t      *testing.T
	ctx    context.Context
	enroll *enrollment.Service
	orders *workorders.Service
	svc    *access.Service
}

func setup(t *testing.T) *fixture {
	st := storetest.New(t)
	ctx := context.Background()
	if _, err := st.SeedOperators(ctx, []string{"op"}); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, ctx: ctx,
		enroll: &enrollment.Service{Store: st, DefaultTTL: time.Hour, VerificationURI: "https://pool.test/join"},
		orders: &workorders.Service{Store: st, Signer: keys.NewMemory()}}
	f.svc = &access.Service{Store: st, Sessions: f.orders}
	for _, p := range []string{"op", "ann", "bob", "dan"} {
		f.signIn(p, p+"@uni.example")
	}
	f.site("alpha", "ann")
	return f
}

func (f *fixture) signIn(sub, email string) {
	f.t.Helper()
	if err := f.enroll.SignedIn(f.ctx, enrollment.Person{Sub: sub, Email: email, EmailVerified: true}); err != nil {
		f.t.Fatal(err)
	}
}

// site joins a site the real way; admin confirms it and becomes its first site admin.
func (f *fixture) site(name, admin string) {
	f.t.Helper()
	key, _ := proof.NewKey()
	jwk := proof.PublicJWK(key)
	fp, _ := proof.Thumbprint(jwk)
	inv, err := f.enroll.CreateInvitation(f.ctx, "op", name, admin, 0, "")
	if err != nil {
		f.t.Fatal(err)
	}
	dev, err := f.enroll.StartDevice(f.ctx, api.DeviceEnrollmentRequest{SiteName: name, PublicKey: jwk}, fp, "test")
	if err != nil {
		f.t.Fatal(err)
	}
	q, err := f.enroll.ConfirmDevice(f.ctx, admin, dev.UserCode, inv.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.enroll.Approve(f.ctx, "op", q.ID, ""); err != nil {
		f.t.Fatal(err)
	}
	storetest.ReadyOffer(f.t, f.enroll.Store, name)
}

func (f *fixture) roles(sub string) access.Roles {
	f.t.Helper()
	r, err := f.svc.Roles(f.ctx, sub)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func (f *fixture) mayLaunch(sub, site string) bool {
	return slices.Contains(f.roles(sub).LaunchSites(), site)
}

func (f *fixture) maySignIn(sub, email string) bool {
	f.t.Helper()
	ok, err := f.enroll.MaySignIn(f.ctx, sub, email, true)
	if err != nil {
		f.t.Fatal(err)
	}
	return ok
}

func refused(err error) bool {
	var ve access.ValidationError
	return errors.As(err, &ve)
}

func TestSiteAccess(t *testing.T) {
	f := setup(t)

	// The confirming person is the site's admin; operators launch everywhere by default.
	if !f.mayLaunch("ann", "alpha") || !f.mayLaunch("op", "alpha") || f.mayLaunch("bob", "alpha") {
		t.Fatalf("launch: ann=%v op=%v bob=%v", f.mayLaunch("ann", "alpha"), f.mayLaunch("op", "alpha"), f.mayLaunch("bob", "alpha"))
	}
	if f.maySignIn("bob", "bob@uni.example") {
		t.Fatal("bob has no reason to be let in yet")
	}
	// Someone who's neither an operator nor the site's admin can't grant.
	if _, err := f.svc.Grant(f.ctx, "bob", f.roles("bob"), "alpha", "bob", access.RoleUser); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("bob granting himself: %v", err)
	}

	// An operator grants bob; he may launch and sign in.
	if _, err := f.svc.Grant(f.ctx, "op", f.roles("op"), "alpha", "bob@uni.example", access.RoleUser); err != nil {
		t.Fatal(err)
	}
	if !f.mayLaunch("bob", "alpha") || !f.maySignIn("bob", "") {
		t.Fatal("bob should launch at alpha and sign in")
	}

	// The site's veto: ann removes bob; the operator can't add him back; ann can.
	if err := f.svc.Revoke(f.ctx, "ann", f.roles("ann"), "alpha", "bob", access.RoleUser); err != nil {
		t.Fatal(err)
	}
	if f.mayLaunch("bob", "alpha") {
		t.Fatal("bob still launches after removal")
	}
	if _, err := f.svc.Grant(f.ctx, "op", f.roles("op"), "alpha", "bob", access.RoleUser); !refused(err) {
		t.Fatalf("operator re-adding someone a site admin removed: %v", err)
	}
	if d, _ := f.svc.SiteDenials(f.ctx, "alpha"); len(d) != 1 || d[0].Sub != "bob" {
		t.Fatalf("denials: %+v", d)
	}
	if _, err := f.svc.Grant(f.ctx, "ann", f.roles("ann"), "alpha", "bob", access.RoleUser); err != nil {
		t.Fatal(err)
	}
	if d, _ := f.svc.SiteDenials(f.ctx, "alpha"); len(d) != 0 || !f.mayLaunch("bob", "alpha") {
		t.Fatal("a site admin adding him back lifts the denial")
	}

	// The veto covers operators too: ann removes op, who can't add himself back.
	if err := f.svc.Revoke(f.ctx, "ann", f.roles("ann"), "alpha", "op", access.RoleUser); err != nil {
		t.Fatal(err)
	}
	if f.mayLaunch("op", "alpha") {
		t.Fatal("op still launches at alpha after its admin removed him")
	}
	if _, err := f.svc.Grant(f.ctx, "op", f.roles("op"), "alpha", "op", access.RoleUser); !refused(err) {
		t.Fatalf("operator re-adding himself after the veto: %v", err)
	}
	if _, err := f.svc.Grant(f.ctx, "ann", f.roles("ann"), "alpha", "op", access.RoleUser); err != nil || !f.mayLaunch("op", "alpha") {
		t.Fatalf("ann adding op back: %v", err)
	}

	// The last site admin: ann can't remove herself; an operator can demote her (she stays a user).
	if err := f.svc.Revoke(f.ctx, "ann", f.roles("ann"), "alpha", "ann", access.RoleAdmin); !refused(err) {
		t.Fatalf("removing the last admin: %v", err)
	}
	if err := f.svc.Revoke(f.ctx, "ann", f.roles("ann"), "alpha", "ann", access.RoleUser); !refused(err) {
		t.Fatalf("leaving as the last admin: %v", err)
	}
	if err := f.svc.Revoke(f.ctx, "op", f.roles("op"), "alpha", "ann", access.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if r := f.roles("ann"); r.IsAdmin("alpha") || !f.mayLaunch("ann", "alpha") {
		t.Fatalf("ann after demotion: %+v", r)
	}
	if _, err := f.svc.Grant(f.ctx, "op", f.roles("op"), "alpha", "ann", access.RoleAdmin); err != nil {
		t.Fatal(err)
	}

	// Access for an email nobody has signed in with yet: it lets them in and
	// becomes a role when they sign in with that verified email.
	res, err := f.svc.Grant(f.ctx, "ann", f.roles("ann"), "alpha", "Cara@Uni.example", access.RoleUser)
	if err != nil || !res.Pending() {
		t.Fatalf("pending grant: %+v %v", res, err)
	}
	if !f.maySignIn("cara", "cara@uni.example") {
		t.Fatal("pending access should let cara sign in")
	}
	if ok, _ := f.enroll.MaySignIn(f.ctx, "cara", "cara@uni.example", false); ok {
		t.Fatal("an unverified email must not claim access")
	}
	f.signIn("cara", "cara@uni.example")
	if err := f.svc.Claim(f.ctx, "cara", "cara@uni.example", true); err != nil {
		t.Fatal(err)
	}
	if !f.mayLaunch("cara", "alpha") {
		t.Fatal("cara's access wasn't claimed")
	}
	if p, _ := f.svc.ListPending(f.ctx, ""); len(p) != 0 {
		t.Fatalf("pending left after claim: %+v", p)
	}

	// Access requests: dan (a member) asks; ann approves.
	if _, err := f.svc.AddMember(f.ctx, "op", "dan@uni.example"); err != nil {
		t.Fatal(err)
	}
	if !f.maySignIn("dan", "") {
		t.Fatal("members may sign in")
	}
	q, err := f.svc.RequestAccess(f.ctx, "dan", "alpha", "vscode", "small", "climate runs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RequestAccess(f.ctx, "dan", "alpha", "vscode", "small", ""); !refused(err) {
		t.Fatalf("second pending request: %v", err)
	}
	if _, err := f.svc.DecideRequest(f.ctx, "bob", f.roles("bob"), q.ID, true, ""); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("a site user deciding: %v", err)
	}
	// Approving is the site's call: an operator who isn't its admin can't.
	if _, err := f.svc.DecideRequest(f.ctx, "op", f.roles("op"), q.ID, true, ""); !refused(err) || f.mayLaunch("dan", "alpha") {
		t.Fatalf("an operator approving: %v", err)
	}
	if got, err := f.svc.DecideRequest(f.ctx, "ann", f.roles("ann"), q.ID, true, "welcome"); err != nil || got.State != "approved" {
		t.Fatalf("approve: %+v %v", got, err)
	}
	if !f.mayLaunch("dan", "alpha") {
		t.Fatal("approved request should grant site user")
	}
	if r := f.roles("dan"); !r.MayLaunch("alpha", "vscode", "small") || r.MayLaunch("alpha", "vscode", "large") || r.MayLaunch("alpha", "steam", "small") {
		t.Fatalf("dan gets exactly what he asked for: %+v", r)
	}
	if _, err := f.svc.RequestAccess(f.ctx, "dan", "alpha", "vscode", "small", ""); !refused(err) {
		t.Fatalf("asking again for what he has: %v", err)
	}
	if _, err := f.svc.RequestAccess(f.ctx, "dan", "alpha", "steam", "large", ""); err != nil {
		t.Fatalf("asking for more: %v", err)
	}
}

func TestOperatorsAndSuspension(t *testing.T) {
	f := setup(t)

	if err := f.svc.SetOperator(f.ctx, "op", "op", false); !refused(err) {
		t.Fatalf("demoting the last operator: %v", err)
	}
	if err := f.svc.SetOperator(f.ctx, "op", "bob", true); err != nil || !f.roles("bob").Operator {
		t.Fatalf("promote bob: %v", err)
	}
	if err := f.svc.SetOperator(f.ctx, "bob", "op", false); err != nil || f.roles("op").Operator {
		t.Fatalf("demote op: %v", err)
	}
	if err := f.svc.Suspend(f.ctx, "op", "bob"); !refused(err) {
		t.Fatalf("suspending an operator: %v", err)
	}
	if err := f.svc.Suspend(f.ctx, "bob", "bob"); !refused(err) {
		t.Fatalf("suspending yourself: %v", err)
	}

	// A running session for ann at alpha, and one not yet picked up.
	running, err := f.orders.Create(f.ctx, "alpha", workorders.TypeSession, "ann", json.RawMessage(`{"interface":"jupyterlab"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.orders.Pull(f.ctx, "alpha", 10); err != nil {
		t.Fatal(err)
	}
	if err := f.orders.Report(f.ctx, "alpha", running.ID, workorders.Status{State: workorders.StateRunning}); err != nil {
		t.Fatal(err)
	}
	queued, err := f.orders.Create(f.ctx, "alpha", workorders.TypeSession, "ann", json.RawMessage(`{"interface":"terminal"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	web := sha256.Sum256([]byte("ann's console login"))
	now := time.Now().UTC()
	if _, err := f.orders.Store.Pool.Exec(f.ctx, `INSERT INTO engine.web_sessions (id_hash, sub, csrf, login_at, last_seen, expires_at)
		VALUES ($1, 'ann', 'x', $2, $2, $3)`, web[:], now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	code, err := f.orders.IssueCode(f.ctx, running.RouteID, "ann", web[:], workorders.HashState("state"))
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := f.orders.ExchangeCode(f.ctx, running.RouteID, code, "state")
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := f.orders.CheckRouteSession(f.ctx, running.RouteID, cookie); !ok {
		t.Fatal("the browser session should work before the suspension")
	}

	// Suspending ann (bob is an operator now) ends everything at once.
	if err := f.svc.Suspend(f.ctx, "bob", "ann"); err != nil {
		t.Fatal(err)
	}
	r := f.roles("ann")
	if !r.Suspended || len(r.LaunchSites()) != 0 || f.maySignIn("ann", "") {
		t.Fatalf("suspended ann: %+v", r)
	}
	if ok, _ := f.orders.CheckRouteSession(f.ctx, running.RouteID, cookie); ok {
		t.Fatal("the browser session on the session host must end at once")
	}
	if q, _ := f.orders.Get(f.ctx, queued.ID); q.State != workorders.StateStopped {
		t.Fatalf("queued session: %s", q.State)
	}
	stops, _ := f.orders.Pull(f.ctx, "alpha", 10)
	if len(stops) != 1 || stops[0].Type != workorders.TypeSessionStop {
		t.Fatalf("the site should get one stop order: %+v", stops)
	}
	// Suspending twice doesn't stop twice.
	if n, err := f.orders.StopAll(f.ctx, "bob", "ann", "", "again"); err != nil || n != 1 {
		t.Fatalf("StopAll again: %d %v", n, err)
	}
	if more, _ := f.orders.Pull(f.ctx, "alpha", 10); len(more) != 0 {
		t.Fatalf("a second stop order was queued: %+v", more)
	}
	if _, err := f.svc.Grant(f.ctx, "bob", f.roles("bob"), "alpha", "ann", access.RoleUser); !refused(err) {
		t.Fatalf("granting a suspended person: %v", err)
	}

	// Restore: roles come back as they were.
	if err := f.svc.Restore(f.ctx, "bob", "ann"); err != nil {
		t.Fatal(err)
	}
	if r := f.roles("ann"); r.Suspended || !r.IsAdmin("alpha") {
		t.Fatalf("restored ann: %+v", r)
	}

	// Remove access: every role goes; under invited sign-in she's out.
	if err := f.svc.RemoveAccess(f.ctx, "bob", "ann"); err != nil {
		t.Fatal(err)
	}
	if r := f.roles("ann"); r.IsAdmin("alpha") || len(r.LaunchSites()) != 0 || f.maySignIn("ann", "") {
		t.Fatalf("ann after remove: %+v", r)
	}
}
