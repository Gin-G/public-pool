// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package storetest gives tests a freshly migrated database.
//
// Tests that need Postgres are skipped unless RP_TEST_DATABASE_URL is set, e.g.
//
//	docker run -d --name rp-test-pg -e POSTGRES_PASSWORD=test -e POSTGRES_DB=rp \
//	  -p 127.0.0.1:55433:5432 docker.io/library/postgres:18.6
//	RP_TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:55433/rp go test ./engine/hub/...
//
// The database is wiped: never point it at anything real.
package storetest

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/Gin-G/public-pool-src/engine/hub/store"
)

func New(t *testing.T) *store.Store {
	t.Helper()
	uri := os.Getenv("RP_TEST_DATABASE_URL")
	if uri == "" {
		t.Skip("RP_TEST_DATABASE_URL not set; skipping Postgres test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := store.Open(ctx, uri)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if _, err := s.Pool.Exec(ctx, "DROP SCHEMA IF EXISTS engine CASCADE; DROP TABLE IF EXISTS public.public_pool_migrations"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return s
}

// ReadyOffer records a Ready offer for site, as its agent would after a
// passing preflight: the hub queues new sessions only at Ready sites.
func ReadyOffer(t *testing.T, s *store.Store, site string) {
	t.Helper()
	if _, err := s.Pool.Exec(context.Background(),
		`UPDATE engine.sites SET offer = '{"phase":"Ready"}', last_seen = now() WHERE name = $1`, site); err != nil {
		t.Fatal(err)
	}
}
