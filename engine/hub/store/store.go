// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package store is the hub's Postgres connection, schema migrations, and the
// small cross-cutting tables (operators, audit, proof replay cache). Domain
// packages (enrollment, console) own their own queries.
//
// Migrations are embedded, forward-only, and applied at startup under an
// advisory lock so several hub replicas can start at once (ADR-0011).
//
// Boundary: engine package; must never import product/... (ADR-0001).
package store

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Gin-G/public-pool/engine/incluster"
)

//go:embed migrations/*.sql
var migrations embed.FS

// migrationLock is an arbitrary constant for pg_advisory_lock.
const migrationLock = 0x50504f4f4c // "PPOOL"

type Store struct {
	Pool *pgxpool.Pool

	launch chan struct{} // see Launching
}

// Open connects and pings, retrying until ctx ends (the database may still be starting).
func Open(ctx context.Context, uri string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(uri)
	if err != nil {
		return nil, fmt.Errorf("database URI: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	for {
		err = pool.Ping(ctx)
		if err == nil {
			return &Store{Pool: pool, launch: make(chan struct{}, 1)}, nil
		}
		select {
		case <-ctx.Done():
			pool.Close()
			return nil, fmt.Errorf("database not reachable: %w", err)
		case <-time.After(2 * time.Second):
		}
	}
}

func (s *Store) Close() { s.Pool.Close() }

// Migrate applies pending migrations in order. Each runs in its own transaction.
func (s *Store) Migrate(ctx context.Context) (applied []string, err error) {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrationLock); err != nil {
		return nil, err
	}
	defer conn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", migrationLock) //nolint:errcheck

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS public.public_pool_migrations (
		version int PRIMARY KEY, name text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return nil, err
	}
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	for _, path := range names {
		name := strings.TrimPrefix(path, "migrations/")
		version, err := strconv.Atoi(strings.SplitN(name, "_", 2)[0])
		if err != nil {
			return applied, fmt.Errorf("migration %s: name must start with a number", name)
		}
		var done bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM public.public_pool_migrations WHERE version = $1)", version).Scan(&done); err != nil {
			return applied, err
		}
		if done {
			continue
		}
		sql, err := migrations.ReadFile(path)
		if err != nil {
			return applied, err
		}
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "INSERT INTO public.public_pool_migrations (version, name) VALUES ($1, $2)", version, name)
			return err
		})
		if err != nil {
			return applied, fmt.Errorf("migration %s: %w", name, err)
		}
		applied = append(applied, name)
	}
	return applied, nil
}

// Querier is satisfied by the pool and by a transaction.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Launching runs fn while no other launch runs in this process. A launch waits
// for a database lock while holding a connection, and needs a second one for
// its limits check once it has the lock. If launches queued for the lock
// itself, enough of them would hold every connection and none could finish.
// Stopping sessions takes the same lock, so it goes through here too.
// Across replicas, the database lock is still what serializes launches.
func (s *Store) Launching(ctx context.Context, fn func() error) error {
	select {
	case s.launch <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.launch }()
	return fn()
}

// InTx runs fn in a transaction, committing if it returns nil. fn must use tx
// for its queries, not the pool: taking a second connection while holding one
// can use the pool up (see Launching for the one exception).
func (s *Store) InTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.Pool, fn)
}

// Audit appends an audit record.
func Audit(ctx context.Context, q Querier, actor, action, target string, alert bool, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	d, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, "INSERT INTO engine.audit (actor, action, target, alert, detail) VALUES ($1, $2, $3, $4, $5)",
		actor, action, target, alert, d)
	if err == nil {
		auditEvents.WithLabelValues(action, strconv.FormatBool(alert)).Inc()
	}
	return err
}

type AuditRecord struct {
	ID        int64
	At        time.Time
	Actor     string // as recorded: an OIDC subject, or e.g. a site or "system"
	ActorName string // the actor's email or name when it's a known person, else Actor
	Action    string
	Target    string
	Alert     bool
	Detail    map[string]any
}

// RecentAudit returns the newest records first.
func (s *Store) RecentAudit(ctx context.Context, limit int, alertsOnly bool) ([]AuditRecord, error) {
	return s.AuditPage(ctx, AuditQuery{Limit: limit, AlertsOnly: alertsOnly})
}

// AuditQuery selects a page of the audit log, newest first.
type AuditQuery struct {
	Limit      int
	Before     int64  // only records with id < Before (0: from the newest)
	Target     string // only this target (usually a site name); "" for all
	AlertsOnly bool
}

// AuditPage returns audit records newest first, with ActorName resolved.
func (s *Store) AuditPage(ctx context.Context, q AuditQuery) ([]AuditRecord, error) {
	rows, err := s.Pool.Query(ctx, `SELECT a.id, a.at, a.actor,
		coalesce(nullif(p.email, ''), nullif(p.name, ''), a.actor), a.action, a.target, a.alert, a.detail
		FROM engine.audit a LEFT JOIN engine.people p ON p.sub = a.actor
		WHERE (a.alert OR NOT $2) AND ($3 = 0 OR a.id < $3) AND ($4 = '' OR a.target = $4)
		ORDER BY a.id DESC LIMIT $1`, q.Limit, q.AlertsOnly, q.Before, q.Target)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AuditRecord, error) {
		var a AuditRecord
		err := r.Scan(&a.ID, &a.At, &a.Actor, &a.ActorName, &a.Action, &a.Target, &a.Alert, &a.Detail)
		return a, err
	})
}

// PeopleNames maps each subject in subs that belongs to a known person to
// their email, else their name. Unknown subjects are left out.
func (s *Store) PeopleNames(ctx context.Context, subs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(subs) == 0 {
		return out, nil
	}
	rows, err := s.Pool.Query(ctx, `SELECT sub, coalesce(nullif(email, ''), nullif(name, ''), sub) FROM engine.people WHERE sub = ANY($1)`, subs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sub, name string
		if err := rows.Scan(&sub, &name); err != nil {
			return nil, err
		}
		out[sub] = name
	}
	return out, rows.Err()
}

// SeedOperators inserts subs as operators only if there are none yet: the
// bootstrap list is used once, on an empty database (values.yaml
// engine.hub.bootstrapOperators). Returns how many were added.
func (s *Store) SeedOperators(ctx context.Context, subs []string) (int, error) {
	added := 0
	err := s.InTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "LOCK TABLE engine.operators IN EXCLUSIVE MODE"); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM engine.operators").Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
		for _, sub := range subs {
			if sub == "" {
				continue
			}
			if _, err := tx.Exec(ctx, "INSERT INTO engine.operators (sub, added_by) VALUES ($1, 'bootstrap') ON CONFLICT DO NOTHING", sub); err != nil {
				return err
			}
			added++
		}
		if added > 0 {
			return Audit(ctx, tx, "bootstrap", "operators.seed", "", false, map[string]any{"count": added})
		}
		return nil
	})
	return added, err
}

// OperatorCount is how many pool operators exist.
func (s *Store) OperatorCount(ctx context.Context) (int, error) {
	var n int
	err := s.Pool.QueryRow(ctx, "SELECT count(*) FROM engine.operators").Scan(&n)
	return n, err
}

func (s *Store) IsOperator(ctx context.Context, sub string) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM engine.operators WHERE sub = $1)", sub).Scan(&ok)
	return ok, err
}

// ErrReplay means the proof JTI was already used.
var ErrReplay = errors.New("proof replayed")

// UseJTI records a proof JTI, failing with ErrReplay if it was seen before.
// Entries are kept for ttl (longer than the proof's allowed clock skew window).
func (s *Store) UseJTI(ctx context.Context, jti string, now time.Time, ttl time.Duration) error {
	tag, err := s.Pool.Exec(ctx, "INSERT INTO engine.proof_jtis (jti, expires_at) VALUES ($1, $2) ON CONFLICT DO NOTHING", jti, now.Add(ttl))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrReplay
	}
	return nil
}

// Sweep deletes expired replay-cache entries, console sessions that expired
// or idled out (idle: the console's idle timeout; 0 skips that), the ID
// tokens of sign-ins whose token expired, idle rate limits, and device codes
// nobody confirmed (kept a day after expiry for the audit trail).
func (s *Store) Sweep(ctx context.Context, now time.Time, idle time.Duration) error {
	if _, err := s.Pool.Exec(ctx, "DELETE FROM engine.proof_jtis WHERE expires_at < $1", now); err != nil {
		return err
	}
	if _, err := s.Pool.Exec(ctx, "DELETE FROM engine.web_sessions WHERE expires_at < $1", now); err != nil {
		return err
	}
	if idle > 0 {
		if _, err := s.Pool.Exec(ctx, "DELETE FROM engine.web_sessions WHERE last_seen < $1", now.Add(-idle)); err != nil {
			return err
		}
	}
	if _, err := s.Pool.Exec(ctx, "UPDATE engine.web_sessions SET id_token = '' WHERE id_token <> '' AND id_token_expires_at < $1", now); err != nil {
		return err
	}
	if _, err := s.Pool.Exec(ctx, "DELETE FROM engine.rate_limits WHERE full_at < now()"); err != nil {
		return err
	}
	_, err := s.Pool.Exec(ctx, "DELETE FROM engine.device_enrollments WHERE confirmed_at IS NULL AND expires_at < $1", now.Add(-24*time.Hour))
	return err
}

// CheckTransport refuses a database URI that would talk to a server outside
// the cluster without verified TLS (ADR-0027 §3). In-cluster Services
// (<service>.<namespace>.svc, or <service>.<namespace> for one of
// namespaces) may use plain or unverified TLS: only admins reach them.
// Outside, every host and fallback must use TLS that verifies the server
// (sslmode=verify-full or verify-ca), never falling back to plain text.
func CheckTransport(uri string, namespaces ...string) error {
	cfg, err := pgconn.ParseConfig(uri)
	if err != nil {
		return fmt.Errorf("database URI: %w", err)
	}
	hosts := []struct {
		host string
		tls  bool
		ok   bool
	}{{cfg.Host, cfg.TLSConfig != nil, cfg.TLSConfig != nil && !cfg.TLSConfig.InsecureSkipVerify}}
	for _, f := range cfg.Fallbacks {
		hosts = append(hosts, struct {
			host string
			tls  bool
			ok   bool
		}{f.Host, f.TLSConfig != nil, f.TLSConfig != nil && !f.TLSConfig.InsecureSkipVerify})
	}
	for _, h := range hosts {
		if strings.HasPrefix(h.host, "/") || incluster.HostIn(h.host, namespaces...) {
			continue // a Unix socket, or a Service in this cluster
		}
		if !h.ok {
			return fmt.Errorf("database %s is outside the cluster: use sslmode=verify-full (with sslrootcert if needed), never plain or unverified TLS", h.host)
		}
	}
	return nil
}
