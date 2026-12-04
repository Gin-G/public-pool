// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package limits_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Gin-G/public-pool-src/engine/hub/limits"
	"github.com/Gin-G/public-pool-src/engine/hub/store/storetest"
)

// ADR-0033: a site's own timeouts, else the pool's, else the hub chart's;
// never longer than the site's own chart caps.
func TestSessionTimeouts(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	svc := &limits.Service{Store: st, TimeoutDefaults: limits.TimeoutDefaults{Idle: 2 * time.Hour, MaxLifetime: 7 * 24 * time.Hour}}
	dur := func(d time.Duration) *time.Duration { return &d }
	eff := func(site string, capIdle, capMax time.Duration) limits.EffectiveTimeout {
		t.Helper()
		e, err := svc.EffectiveTimeouts(ctx, site, capIdle, capMax)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}

	// Nothing set: the hub chart's defaults.
	if e := eff("alpha", 0, 0); e.Idle != 2*time.Hour || e.IdleFrom != "hub" || e.MaxLifetime != 7*24*time.Hour {
		t.Fatalf("defaults: %+v", e)
	}
	// The pool's operators set a default: every site inherits it.
	if err := svc.SetTimeouts(ctx, "op", "", limits.Timeouts{Idle: dur(time.Hour), MaxLifetime: dur(0)}); err != nil {
		t.Fatal(err)
	}
	if e := eff("alpha", 0, 0); e.Idle != time.Hour || e.IdleFrom != "pool" || e.MaxLifetime != 0 || e.MaxLifetimeFrom != "pool" {
		t.Fatalf("pool default: %+v", e)
	}
	// alpha's admins set their own idle timeout; the wall time still comes
	// from the pool (no limit).
	if err := svc.SetTimeouts(ctx, "ann", "alpha", limits.Timeouts{Idle: dur(4 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if e := eff("alpha", 0, 0); e.Idle != 4*time.Hour || e.IdleFrom != "site" || e.MaxLifetime != 0 {
		t.Fatalf("site's own: %+v", e)
	}
	if e := eff("beta", 0, 0); e.Idle != time.Hour {
		t.Fatalf("another site still inherits: %+v", e)
	}
	// The site's chart caps both, whatever the hub says (no limit included).
	if e := eff("alpha", 30*time.Minute, 24*time.Hour); e.Idle != 30*time.Minute || e.IdleFrom != "site cap" || e.MaxLifetime != 24*time.Hour || e.MaxLifetimeFrom != "site cap" {
		t.Fatalf("caps: %+v", e)
	}
	// Clearing alpha's row: it inherits again.
	if err := svc.SetTimeouts(ctx, "ann", "alpha", limits.Timeouts{}); err != nil {
		t.Fatal(err)
	}
	if e := eff("alpha", 0, 0); e.IdleFrom != "pool" {
		t.Fatalf("cleared: %+v", e)
	}
	// Out of bounds.
	var ve limits.ValidationError
	for _, bad := range []limits.Timeouts{{Idle: dur(time.Minute)}, {MaxLifetime: dur(5 * time.Minute)}, {MaxLifetime: dur(400 * 24 * time.Hour)}} {
		if err := svc.SetTimeouts(ctx, "op", "", bad); !errors.As(err, &ve) {
			t.Errorf("accepted %+v: %v", bad, err)
		}
	}
}
