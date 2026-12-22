// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package workorders_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Gin-G/public-pool/engine/api"
	"github.com/Gin-G/public-pool/engine/hub/enrollment"
	"github.com/Gin-G/public-pool/engine/hub/store"
	"github.com/Gin-G/public-pool/engine/hub/store/storetest"
	"github.com/Gin-G/public-pool/engine/hub/workorders"
	"github.com/Gin-G/public-pool/engine/keys"
	"github.com/Gin-G/public-pool/engine/proof"
)

// joined returns a work-order service with one active, Ready site "alpha".
func joined(t *testing.T) (context.Context, *workorders.Service) {
	t.Helper()
	st := storetest.New(t)
	ctx := context.Background()
	if _, err := st.SeedOperators(ctx, []string{"op"}); err != nil {
		t.Fatal(err)
	}
	en := &enrollment.Service{Store: st, DefaultTTL: time.Hour, VerificationURI: "https://pool.test/join"}
	for _, p := range []string{"op", "ann"} {
		if err := en.SignedIn(ctx, enrollment.Person{Sub: p, Email: p + "@uni.example", EmailVerified: true}); err != nil {
			t.Fatal(err)
		}
	}
	key, _ := proof.NewKey()
	jwk := proof.PublicJWK(key)
	fp, _ := proof.Thumbprint(jwk)
	inv, err := en.CreateInvitation(ctx, "op", "alpha", "ann", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	dev, err := en.StartDevice(ctx, api.DeviceEnrollmentRequest{SiteName: "alpha", PublicKey: jwk}, fp, "test")
	if err != nil {
		t.Fatal(err)
	}
	q, err := en.ConfirmDevice(ctx, "ann", dev.UserCode, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := en.Approve(ctx, "op", q.ID, ""); err != nil {
		t.Fatal(err)
	}
	storetest.ReadyOffer(t, st, "alpha")
	return ctx, &workorders.Service{Store: st, Signer: keys.NewMemory()}
}

// TestEndedStaysEnded: a site can only move an order forward, never report
// on one it wasn't handed, and never bring an ended session back, which
// would count against the person's limits everywhere (ADR-0028 §4).
func TestEndedStaysEnded(t *testing.T) {
	ctx, svc := joined(t)
	report := func(id, state string) error {
		return svc.Report(ctx, "alpha", id, workorders.Status{State: state})
	}
	o, err := svc.Create(ctx, "alpha", workorders.TypeSession, "ann", json.RawMessage(`{"interface":"jupyterlab"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := report(o.ID, workorders.StateRunning); !errors.Is(err, workorders.ErrNotDelivered) {
		t.Fatalf("report on a queued order: %v", err)
	}
	if _, err := svc.Pull(ctx, "alpha", 10); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{workorders.StateRunning, workorders.StateRunning, workorders.StateStopped} {
		if err := report(o.ID, s); err != nil {
			t.Fatalf("report %s: %v", s, err)
		}
	}
	for _, s := range []string{workorders.StateRunning, workorders.StateFailed, workorders.StateStopped} {
		if err := report(o.ID, s); !errors.Is(err, workorders.ErrEnded) {
			t.Fatalf("report %s on a stopped order: %v", s, err)
		}
	}
	// Whatever path writes it, the database refuses too (migration 0017).
	if _, err := svc.Store.Pool.Exec(ctx, "UPDATE engine.work_orders SET state = 'running' WHERE id = $1", o.ID); err == nil {
		t.Fatal("the database let an ended order run again")
	}
	if _, err := svc.Store.Pool.Exec(ctx, `UPDATE engine.work_orders SET status = '{"state":"running"}' WHERE id = $1`, o.ID); err == nil {
		t.Fatal("the database let an ended order's status change")
	}
	// No stop for an ended session.
	if _, err := svc.Create(ctx, "alpha", workorders.TypeSessionStop, "ann", json.RawMessage(`{}`), o.ID); !errors.Is(err, workorders.ErrEnded) {
		t.Fatalf("stop an ended session: %v", err)
	}

	// A running session: one stop at a time; never back from running.
	o2, err := svc.Create(ctx, "alpha", workorders.TypeSession, "ann", json.RawMessage(`{"interface":"terminal"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Pull(ctx, "alpha", 10); err != nil {
		t.Fatal(err)
	}
	if err := report(o2.ID, workorders.StateRunning); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Store.Pool.Exec(ctx, "UPDATE engine.work_orders SET state = 'queued' WHERE id = $1", o2.ID); err == nil {
		t.Fatal("the database let a running order go back to queued")
	}
	stop, err := svc.Create(ctx, "alpha", workorders.TypeSessionStop, "ann", json.RawMessage(`{}`), o2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, "alpha", workorders.TypeSessionStop, "ann", json.RawMessage(`{}`), o2.ID); !errors.Is(err, workorders.ErrEnded) {
		t.Fatalf("a second stop while one is pending: %v", err)
	}
	if _, err := svc.Pull(ctx, "alpha", 10); err != nil {
		t.Fatal(err)
	}
	if err := report(stop.ID, workorders.StateStopped); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(ctx, o2.ID)
	if err != nil || got.State != workorders.StateStopped {
		t.Fatalf("the stop didn't end the session: %+v %v", got, err)
	}
}

// TestMalformedOffers: an offer whose fields don't have the types the hub
// and portal read is refused, so one site can't break the launch page for
// everyone (ADR-0028 §6).
func TestMalformedOffers(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"phase":"Ready","problems":[{"id":"PF-X","result":"fail","reason":"R"}],"capacity":{"nodes":2,"cpu":"8","memory":"32Gi","gpus":{"nvidia.com/gpu":1}},"extra":[1]}`: true,
		`{}`:                          true,
		`{"problems":["x"]}`:          false,
		`{"capacity":[]}`:             false,
		`{"capacity":{"gpus":["a"]}}`: false,
		`{"flavors":{"a":1}}`:         false,
		`{"phase":7}`:                 false,
		`[1]`:                         false,
		`"Ready"`:                     false,
		`null`:                        false,
	} {
		if got := workorders.ValidOffer(json.RawMessage(raw)); got != want {
			t.Errorf("%s: valid %v, want %v", raw, got, want)
		}
	}
	ctx, svc := joined(t)
	if err := svc.PublishOffer(ctx, "alpha", json.RawMessage(`{"problems":["x"]}`)); !errors.Is(err, workorders.ErrBadRequest) {
		t.Fatalf("malformed offer published: %v", err)
	}
}

// TestAdmitSerialized: two hub replicas launching for the same person at
// once both check the limit; only one launch may get through when the limit
// is one session. The check and the insert happen under one database lock,
// not a lock in one process. There are more launches than database
// connections: launches waiting for the lock must not hold every connection,
// or the one that has it can't finish its check.
func TestAdmitSerialized(t *testing.T) {
	ctx, first := joined(t)
	// Another replica, with its own connections.
	db, err := store.Open(ctx, first.Store.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	second := &workorders.Service{Store: db, Signer: first.Signer}
	launches := 2*int(first.Store.Pool.Config().MaxConns) + 4
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	errFull := errors.New("full")
	admit := func(pool *pgxpool.Pool) func(context.Context) error {
		return func(ctx context.Context) error {
			var n int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM engine.work_orders
			WHERE owner_sub = 'ann' AND type = 'session.v1' AND state IN ('queued', 'delivered', 'running')`).Scan(&n); err != nil {
				return err
			}
			time.Sleep(50 * time.Millisecond) // widen the window a race would need
			if n >= 1 {
				return errFull
			}
			return nil
		}
	}
	results := make(chan error, launches)
	for i := range launches {
		svc := []*workorders.Service{first, second}[i%2]
		go func() {
			_, err := svc.Create(ctx, "alpha", workorders.TypeSession, "ann", json.RawMessage(`{}`), "", workorders.WithAdmit(admit(svc.Store.Pool)))
			results <- err
		}()
	}
	created := 0
	for range launches {
		switch err := <-results; {
		case err == nil:
			created++
		case !errors.Is(err, errFull):
			t.Fatalf("launch: %v", err)
		}
	}
	if created != 1 {
		t.Fatalf("%d launches got under a limit of one", created)
	}
}

// TestStopSignsNoCallerPayload: a stop order's signed payload names the
// stopped session's route, from the hub's records, whatever the caller sent.
func TestStopSignsNoCallerPayload(t *testing.T) {
	ctx, svc := joined(t)
	o, err := svc.Create(ctx, "alpha", workorders.TypeSession, "ann", json.RawMessage(`{}`), "")
	if err != nil {
		t.Fatal(err)
	}
	stop, err := svc.Create(ctx, "alpha", workorders.TypeSessionStop, "ann", json.RawMessage(`{"routeId":"someone-elses","template":{"image":"evil"}}`), o.ID)
	if err != nil {
		t.Fatal(err)
	}
	var p map[string]any
	if json.Unmarshal(stop.Payload, &p) != nil || len(p) != 1 || p["routeId"] != o.RouteID || o.RouteID == "" {
		t.Fatalf("stop payload: %s (route %q)", stop.Payload, o.RouteID)
	}
}
