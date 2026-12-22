// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package store_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gin-G/public-pool/engine/hub/store/storetest"
)

func TestAllow(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	allow := func(key string, burst int, every time.Duration) bool {
		t.Helper()
		ok, err := st.Allow(ctx, "test", key, burst, every)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	// Exactly the burst, however many ask at once.
	var n atomic.Int64
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, err := st.Allow(ctx, "test", "busy", 5, time.Hour); err == nil && ok {
				n.Add(1)
			}
		}()
	}
	wg.Wait()
	if n.Load() != 5 {
		t.Fatalf("%d got through a burst of 5", n.Load())
	}
	if !allow("someone else", 5, time.Hour) {
		t.Fatal("one key's limit applied to another")
	}
	// It refills.
	if !allow("quick", 1, 200*time.Millisecond) || allow("quick", 1, 200*time.Millisecond) {
		t.Fatal("burst of 1")
	}
	time.Sleep(250 * time.Millisecond)
	if !allow("quick", 1, 200*time.Millisecond) {
		t.Fatal("didn't refill")
	}

	// A flood of keys can't reset anyone's limit: while the scope is full of
	// busy ones, new ones wait.
	if _, err := st.Pool.Exec(ctx, `INSERT INTO engine.rate_limits (scope, key, full_at)
		SELECT 'test', 'net-' || i, now() + interval '1 hour' FROM generate_series(1, 10000) i`); err != nil {
		t.Fatal(err)
	}
	if allow("newcomer", 5, time.Hour) {
		t.Fatal("a full scope admitted a new key")
	}
	if ok, err := st.Allow(ctx, "other", "newcomer", 5, time.Hour); err != nil || !ok {
		t.Fatalf("another scope: %v %v", ok, err)
	}
	if _, err := st.Pool.Exec(ctx, "UPDATE engine.rate_limits SET full_at = now() - interval '1 second' WHERE key LIKE 'net-%'"); err != nil {
		t.Fatal(err)
	}
	if !allow("newcomer", 5, time.Hour) {
		t.Fatal("idle keys still count")
	}
	if err := st.Sweep(ctx, time.Now(), 0); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := st.Pool.QueryRow(ctx, "SELECT count(*) FROM engine.rate_limits WHERE key LIKE 'net-%'").Scan(&left); err != nil || left != 0 {
		t.Fatalf("idle keys left after a sweep: %d %v", left, err)
	}
}
