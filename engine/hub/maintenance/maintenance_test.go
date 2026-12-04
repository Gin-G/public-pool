// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package maintenance_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/hub/access"
	"github.com/Gin-G/public-pool-src/engine/hub/enrollment"
	"github.com/Gin-G/public-pool-src/engine/hub/maintenance"
	"github.com/Gin-G/public-pool-src/engine/hub/store"
	"github.com/Gin-G/public-pool-src/engine/hub/store/storetest"
	"github.com/Gin-G/public-pool-src/engine/hub/workorders"
	"github.com/Gin-G/public-pool-src/engine/keys"
	"github.com/Gin-G/public-pool-src/engine/proof"
)

type fixture struct {
	t      *testing.T
	ctx    context.Context
	st     *store.Store
	enroll *enrollment.Service
	orders *workorders.Service
	people *access.Service
	m      *maintenance.Service
	now    time.Time
}

func setup(t *testing.T) *fixture {
	st := storetest.New(t)
	ctx := context.Background()
	if _, err := st.SeedOperators(ctx, []string{"op"}); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, ctx: ctx, st: st, now: time.Now().UTC().Truncate(time.Second),
		enroll: &enrollment.Service{Store: st, DefaultTTL: time.Hour, VerificationURI: "https://pool.test/join"}}
	clock := func() time.Time { return f.now }
	f.orders = &workorders.Service{Store: st, Signer: keys.NewMemory(), Now: clock}
	f.people = &access.Service{Store: st, Sessions: f.orders}
	f.m = &maintenance.Service{Store: st, Orders: f.orders, Now: clock}
	for _, p := range []string{"op", "ann", "bob"} {
		if err := f.enroll.SignedIn(ctx, enrollment.Person{Sub: p, Email: p + "@uni.example", EmailVerified: true}); err != nil {
			t.Fatal(err)
		}
	}
	f.site("alpha", "ann")
	return f
}

// site joins a site the real way; admin confirms it and becomes its site admin.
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
	r, err := f.people.Roles(f.ctx, sub)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func (f *fixture) cordoned(site string) bool {
	f.t.Helper()
	offers, err := f.orders.Offers(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, o := range offers {
		if o.Site == site {
			return o.Cordoned
		}
	}
	f.t.Fatalf("no offer row for %s", site)
	return false
}

// launch queues a session at site for owner and has the site pick it up.
func (f *fixture) launch(site, owner string) (workorders.WorkOrder, error) {
	o, err := f.orders.Create(f.ctx, site, workorders.TypeSession, owner, json.RawMessage(`{}`), "")
	if err != nil {
		return o, err
	}
	_, err = f.orders.Pull(f.ctx, site, 10)
	return o, err
}

func refused(err error) bool {
	var ve maintenance.ValidationError
	return errors.As(err, &ve)
}

// New sessions go only to a site whose latest preflight is Ready; stops
// still go out.
func TestLaunchNeedsReadySite(t *testing.T) {
	f := setup(t)
	s, err := f.launch("alpha", "ann")
	if err != nil {
		t.Fatal(err)
	}
	for _, offer := range []string{`{"phase":"Degraded"}`, `{"phase":"NotReady"}`, `{}`} {
		if err := f.orders.PublishOffer(f.ctx, "alpha", json.RawMessage(offer)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.launch("alpha", "ann"); !errors.Is(err, workorders.ErrNotReady) {
			t.Fatalf("launch with offer %s: %v", offer, err)
		}
	}
	if _, err := f.orders.Create(f.ctx, "alpha", workorders.TypeSessionStop, "ann", json.RawMessage(`{}`), s.ID); err != nil {
		t.Fatalf("stop at a degraded site: %v", err)
	}
}

func TestCordonWindow(t *testing.T) {
	f := setup(t)
	if _, err := f.launch("alpha", "ann"); err != nil {
		t.Fatal(err)
	}
	// Scheduled for later: shown, but not cordoned yet.
	later := f.now.Add(30 * time.Minute)
	w, err := f.m.Schedule(f.ctx, "ann", f.roles("ann"), maintenance.NewWindow{Site: "alpha", Message: "upgrade", Action: maintenance.ActionCordon, StartsAt: later})
	if err != nil {
		t.Fatal(err)
	}
	if f.cordoned("alpha") {
		t.Fatal("cordoned before the window starts")
	}
	if ns, _ := f.m.Notices(f.ctx, []string{"alpha"}, false); len(ns) != 1 || ns[0].ID != w.ID {
		t.Fatalf("notices = %+v", ns)
	}
	if ns, _ := f.m.Notices(f.ctx, []string{"beta"}, false); len(ns) != 0 {
		t.Fatalf("someone without alpha sees its notice: %+v", ns)
	}
	// Its start comes: no new sessions; stop orders still go.
	f.now = later.Add(time.Second)
	if !f.cordoned("alpha") {
		t.Fatal("not cordoned once the window started")
	}
	if _, err := f.launch("alpha", "ann"); !errors.Is(err, workorders.ErrCordoned) {
		t.Fatalf("launch while cordoned: %v", err)
	}
	if n, err := f.orders.StopAll(f.ctx, "ann", "ann", "alpha", "test"); err != nil || n != 1 {
		t.Fatalf("stop while cordoned: %d %v", n, err)
	}
	// Ending it uncordons.
	if err := f.m.End(f.ctx, "ann", f.roles("ann"), w.ID); err != nil {
		t.Fatal(err)
	}
	if f.cordoned("alpha") {
		t.Fatal("still cordoned after the window ended")
	}
	if _, err := f.launch("alpha", "ann"); err != nil {
		t.Fatalf("launch after the window: %v", err)
	}
}

func TestWho(t *testing.T) {
	f := setup(t)
	// bob has no role at alpha.
	if _, err := f.m.Schedule(f.ctx, "bob", f.roles("bob"), maintenance.NewWindow{Site: "alpha", Message: "x", Action: maintenance.ActionCordon}); !errors.Is(err, maintenance.ErrNotFound) {
		t.Fatalf("bob scheduled at alpha: %v", err)
	}
	// Pool-wide: operators only, and notices only.
	if _, err := f.m.Schedule(f.ctx, "ann", f.roles("ann"), maintenance.NewWindow{Message: "x", Action: maintenance.ActionNotice}); !errors.Is(err, maintenance.ErrNotFound) {
		t.Fatalf("site admin posted a pool notice: %v", err)
	}
	if _, err := f.m.Schedule(f.ctx, "op", f.roles("op"), maintenance.NewWindow{Message: "x", Action: maintenance.ActionDrain}); !refused(err) {
		t.Fatalf("pool-wide drain: %v", err)
	}
	pool, err := f.m.Schedule(f.ctx, "op", f.roles("op"), maintenance.NewWindow{Message: "hub upgrade", Action: maintenance.ActionNotice})
	if err != nil {
		t.Fatal(err)
	}
	if ns, _ := f.m.Notices(f.ctx, nil, false); len(ns) != 1 || ns[0].ID != pool.ID {
		t.Fatalf("pool notice not shown to everyone: %+v", ns)
	}
	// A site admin can't end what an operator set.
	w, err := f.m.Schedule(f.ctx, "op", f.roles("op"), maintenance.NewWindow{Site: "alpha", Message: "x", Action: maintenance.ActionCordon})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.m.End(f.ctx, "ann", f.roles("ann"), w.ID); !refused(err) {
		t.Fatalf("site admin ended an operator's window: %v", err)
	}
	if err := f.m.End(f.ctx, "op", f.roles("op"), w.ID); err != nil {
		t.Fatal(err)
	}
	// Validation.
	for _, in := range []maintenance.NewWindow{
		{Site: "alpha", Message: " ", Action: maintenance.ActionNotice},
		{Site: "alpha", Message: "x", Action: "reboot"},
		{Site: "alpha", Message: "x", Action: maintenance.ActionNotice, StartsAt: f.now.Add(-time.Hour)},
		{Site: "alpha", Message: "x", Action: maintenance.ActionNotice, EndsAt: &f.now},
	} {
		if _, err := f.m.Schedule(f.ctx, "ann", f.roles("ann"), in); !refused(err) {
			t.Errorf("%+v accepted: %v", in, err)
		}
	}
}

func TestDrainAndTimes(t *testing.T) {
	f := setup(t)
	s, err := f.launch("alpha", "ann")
	if err != nil {
		t.Fatal(err)
	}
	end := f.now.Add(time.Hour)
	if _, err := f.m.Schedule(f.ctx, "op", f.roles("op"), maintenance.NewWindow{Site: "alpha", Message: "power work", Action: maintenance.ActionDrain, EndsAt: &end}); err != nil {
		t.Fatal(err)
	}
	if err := f.m.Tick(f.ctx); err != nil {
		t.Fatal(err)
	}
	// The running session got a signed stop order.
	var stops int
	if err := f.st.Pool.QueryRow(f.ctx, "SELECT count(*) FROM engine.work_orders WHERE stops = $1 AND signed <> ''", s.ID).Scan(&stops); err != nil || stops != 1 {
		t.Fatalf("stop orders for the session: %d %v", stops, err)
	}
	// A second tick doesn't stop it twice.
	if err := f.m.Tick(f.ctx); err != nil {
		t.Fatal(err)
	}
	_ = f.st.Pool.QueryRow(f.ctx, "SELECT count(*) FROM engine.work_orders WHERE stops = $1", s.ID).Scan(&stops)
	if stops != 1 {
		t.Fatalf("stop orders after a second tick: %d", stops)
	}
	// The end passes: the window ends, the site takes sessions again.
	f.now = end.Add(time.Second)
	if err := f.m.Tick(f.ctx); err != nil {
		t.Fatal(err)
	}
	ws, _ := f.m.List(f.ctx, "alpha", 10)
	if len(ws) != 1 || ws[0].EndedAt == nil {
		t.Fatalf("window not ended: %+v", ws)
	}
	if f.cordoned("alpha") {
		t.Fatal("cordoned after the end")
	}
}

func TestRemoveAndDelete(t *testing.T) {
	f := setup(t)
	if _, err := f.launch("alpha", "ann"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.Remove(f.ctx, "bob", f.roles("bob"), "alpha", false); !errors.Is(err, maintenance.ErrNotFound) {
		t.Fatalf("bob removed alpha: %v", err)
	}
	if _, err := f.m.Remove(f.ctx, "ann", f.roles("ann"), "alpha", false); !refused(err) {
		t.Fatalf("removed with a live session: %v", err)
	}
	if err := f.m.Delete(f.ctx, "op", f.roles("op"), "alpha"); !refused(err) {
		t.Fatalf("deleted an active site: %v", err)
	}
	n, err := f.m.Remove(f.ctx, "ann", f.roles("ann"), "alpha", true)
	if err != nil || n != 1 {
		t.Fatalf("forced remove: %d %v", n, err)
	}
	var state string
	_ = f.st.Pool.QueryRow(f.ctx, "SELECT state FROM engine.sites WHERE name = 'alpha'").Scan(&state)
	if state != "left" {
		t.Fatalf("state = %q", state)
	}
	if live, _ := f.orders.LiveAt(f.ctx, "alpha"); live != 0 {
		t.Fatalf("live sessions after remove: %d", live)
	}
	// Nobody may launch there, and it's not offered.
	if r := f.roles("ann"); len(r.LaunchSites()) != 0 || len(r.AdminSites) != 0 {
		t.Fatalf("roles at a site that left: %+v", r)
	}
	if offers, _ := f.orders.Offers(f.ctx); len(offers) != 0 {
		t.Fatalf("offers include a site that left: %+v", offers)
	}
	if err := f.orders.PublishOffer(f.ctx, "alpha", json.RawMessage(`{}`)); !errors.Is(err, workorders.ErrSiteState) {
		t.Fatalf("offer from a site that left: %v", err)
	}
	// Site admins can't delete; operators can.
	if err := f.m.Delete(f.ctx, "ann", f.roles("ann"), "alpha"); !errors.Is(err, maintenance.ErrNotFound) {
		t.Fatalf("site admin deleted: %v", err)
	}
	if err := f.m.Delete(f.ctx, "op", f.roles("op"), "alpha"); err != nil {
		t.Fatal(err)
	}
	var count int
	_ = f.st.Pool.QueryRow(f.ctx, "SELECT count(*) FROM engine.sites WHERE name = 'alpha'").Scan(&count)
	if count != 0 {
		t.Fatal("site row still there")
	}
	_ = f.st.Pool.QueryRow(f.ctx, "SELECT count(*) FROM engine.audit WHERE target = 'alpha' AND action IN ('site.remove', 'site.delete')").Scan(&count)
	if count != 2 {
		t.Fatalf("audit records = %d", count)
	}
	// The name can join again.
	f.site("alpha", "ann")
}

func TestRejoinAfterLeaving(t *testing.T) {
	f := setup(t)
	if _, err := f.m.Remove(f.ctx, "ann", f.roles("ann"), "alpha", false); err != nil {
		t.Fatal(err)
	}
	// Without deleting: a new invitation and approval reuse the name.
	f.site("alpha", "ann")
	if r := f.roles("ann"); len(r.AdminSites) != 1 {
		t.Fatalf("ann after rejoining: %+v", r)
	}
}

// ADR-0027: a signed order (a launch's carries the owner's ID token) is kept
// only while queued; expired sign-ins keep no ID token.
func TestSpentOrdersKeepNoToken(t *testing.T) {
	f := setup(t)
	signed := func(id string) string {
		var s string
		if err := f.st.Pool.QueryRow(f.ctx, "SELECT signed FROM engine.work_orders WHERE id = $1", id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	queued, err := f.orders.Create(f.ctx, "alpha", workorders.TypeSession, "ann", json.RawMessage(`{}`), "", workorders.WithIDToken("header.claims.sig"))
	if err != nil {
		t.Fatal(err)
	}
	if signed(queued.ID) == "" {
		t.Fatal("a queued order needs its signature")
	}
	delivered, err := f.orders.Pull(f.ctx, "alpha", 10)
	if err != nil || len(delivered) != 1 || delivered[0].Signed == "" {
		t.Fatalf("the site still gets the signed order: %v %+v", err, delivered)
	}
	if signed(queued.ID) != "" {
		t.Fatal("delivered order kept its signed copy")
	}
	// Any other way out of 'queued' wipes it too, even a direct UPDATE.
	late, _ := f.orders.Create(f.ctx, "alpha", workorders.TypeSession, "bob", json.RawMessage(`{}`), "", workorders.WithIDToken("h.c.s"))
	if _, err := f.st.Pool.Exec(f.ctx, "UPDATE engine.work_orders SET state = 'stopped' WHERE id = $1", late.ID); err != nil {
		t.Fatal(err)
	}
	if signed(late.ID) != "" {
		t.Fatal("stopped order kept its signed copy")
	}
	// An order no site picks up is failed by the sweep, at any site.
	stale, _ := f.orders.Create(f.ctx, "alpha", workorders.TypeSession, "bob", json.RawMessage(`{}`), "", workorders.WithIDToken("h.c.s"))
	f.now = f.now.Add(10 * time.Minute)
	if err := f.orders.Sweep(f.ctx); err != nil {
		t.Fatal(err)
	}
	if o, _ := f.orders.Get(f.ctx, stale.ID); o.State != workorders.StateFailed || o.Signed != "" {
		t.Fatalf("stale order: %s %q", o.State, o.Signed)
	}

	// Sign-ins: an expired ID token is blanked, an idle login deleted.
	now := time.Now().UTC()
	for _, s := range []struct {
		id       byte
		lastSeen time.Time
		idExp    time.Time
	}{{1, now, now.Add(-time.Minute)}, {2, now.Add(-2 * time.Hour), now.Add(time.Hour)}, {3, now, now.Add(time.Hour)}} {
		if _, err := f.st.Pool.Exec(f.ctx, `INSERT INTO engine.web_sessions (id_hash, sub, csrf, login_at, last_seen, expires_at, id_token, id_token_expires_at)
			VALUES ($1, 'ann', 'x', $2, $3, $4, 'tok', $5)`, []byte{s.id}, now.Add(-3*time.Hour), s.lastSeen, now.Add(5*time.Hour), s.idExp); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.st.Sweep(f.ctx, now, time.Hour); err != nil {
		t.Fatal(err)
	}
	got := map[byte]string{}
	rows, _ := f.st.Pool.Query(f.ctx, "SELECT id_hash, id_token FROM engine.web_sessions")
	for rows.Next() {
		var id []byte
		var tok string
		_ = rows.Scan(&id, &tok)
		got[id[0]] = tok
	}
	if tok, ok := got[1]; !ok || tok != "" {
		t.Errorf("expired ID token kept: %v", got)
	}
	if _, ok := got[2]; ok {
		t.Errorf("idle login kept: %v", got)
	}
	if got[3] != "tok" {
		t.Errorf("live login lost its token: %v", got)
	}
}
