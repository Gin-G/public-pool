// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package homestore keeps each person's settings files at the hub
// (ADR-0039). Only the person themselves reads or changes them.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package homestore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/Gin-G/public-pool/engine/homefiles"
	"github.com/Gin-G/public-pool/engine/hub/store"
)

// ValidationError is a refusal to show the person as it is.
type ValidationError struct{ Msg string }

func (e ValidationError) Error() string { return e.Msg }

type Service struct{ Store *store.Store }

// List returns sub's files, by path.
func (s *Service) List(ctx context.Context, sub string) ([]homefiles.File, error) {
	return list(ctx, s.Store.Pool, sub)
}

func list(ctx context.Context, q store.Querier, sub string) ([]homefiles.File, error) {
	rows, err := q.Query(ctx, "SELECT path, content FROM engine.home_files WHERE sub = $1 ORDER BY path", sub)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (homefiles.File, error) {
		var f homefiles.File
		return f, r.Scan(&f.Path, &f.Content)
	})
}

// Save adds or replaces one of sub's files. create refuses to replace one.
func (s *Service) Save(ctx context.Context, sub string, f homefiles.File, create bool) error {
	f.Content = homefiles.Clean(f.Content)
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		// One change at a time per person: the limits are on all their files.
		if err := tx.QueryRow(ctx, "SELECT sub FROM engine.people WHERE sub = $1 FOR UPDATE", sub).Scan(new(string)); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ValidationError{"Sign in again first."}
			}
			return err
		}
		all, err := list(ctx, tx, sub)
		if err != nil {
			return err
		}
		found := false
		for i := range all {
			if all[i].Path == f.Path {
				if create {
					return ValidationError{f.Path + " exists already. Open it to change it."}
				}
				all[i], found = f, true
			}
		}
		if !found {
			all = append(all, f)
		}
		if err := homefiles.Check(all); err != nil {
			return ValidationError{"Not saved: " + err.Error() + "."}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO engine.home_files (sub, path, content, updated_at) VALUES ($1, $2, $3, now())
			ON CONFLICT (sub, path) DO UPDATE SET content = EXCLUDED.content, updated_at = now()`, sub, f.Path, f.Content); err != nil {
			return err
		}
		return store.Audit(ctx, tx, sub, "home-file.save", "", false, map[string]any{"path": f.Path, "bytes": len(f.Content)})
	})
}

// Delete removes one of sub's files.
func (s *Service) Delete(ctx context.Context, sub, path string) error {
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "DELETE FROM engine.home_files WHERE sub = $1 AND path = $2", sub, path)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return store.Audit(ctx, tx, sub, "home-file.delete", "", false, map[string]any{"path": path})
	})
}
