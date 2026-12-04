// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package templates

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Gin-G/public-pool-src/engine/hub/store"
)

// A Suggestion is a site admin's proposed change to the catalog: a new
// template, or a new kind, image, title or description for one of the pool's
// own (ADR-0028 §1). The operator sees what would change, then merges it
// (the catalog changes, as if the operator had saved it) or declines it.
type Suggestion struct {
	ID       string `json:"id"`
	Template Template
	// Current: the template as it is now, if it exists (to show the change).
	Current     *Template
	Note        string
	Site        string
	By          string // suggested by (sub)
	ByName      string // email or name, for people
	CreatedAt   time.Time
	State       string // pending, merged, declined
	DecidedBy   string
	DecidedAt   *time.Time
	DecisionMsg string
}

// MaxPendingSuggestions is how many suggestions one person may have waiting.
const MaxPendingSuggestions = 5

// Suggest records a site admin's suggestion (the caller checks the person
// may manage site). The image must be pinned by digest, like any template;
// official templates come with the hub release and can't be changed here.
func (s *Service) Suggest(ctx context.Context, actor, site string, t Template, note string) (Suggestion, error) {
	if err := t.check(); err != nil {
		return Suggestion{}, err
	}
	note = strings.TrimSpace(note)
	if len(note) > 1000 {
		return Suggestion{}, ValidationError{"Keep the note under 1000 characters."}
	}
	var id string
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var official bool
		err := tx.QueryRow(ctx, "SELECT official FROM engine.templates WHERE name = $1", t.Name).Scan(&official)
		if err == nil && official {
			return ValidationError{t.Name + " is an official template: it comes with each hub release, so changes to it go to the Public Pool project, not the catalog."}
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var pending int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM engine.template_suggestions WHERE suggested_by = $1 AND state = 'pending'", actor).Scan(&pending); err != nil {
			return err
		}
		if pending >= MaxPendingSuggestions {
			return ValidationError{"You already have suggestions waiting for the pool operators; wait for them to decide."}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO engine.template_suggestions
			(template_name, kind, image, title, description, note, site_name, suggested_by, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id`,
			t.Name, t.Kind, t.Image, t.Title, t.Description, note, site, actor, s.now()).Scan(&id); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "templates.suggest", site, false, map[string]any{"suggestion": id, "template": t.Name, "image": t.Image})
	})
	if err != nil {
		return Suggestion{}, err
	}
	return s.Suggestion(ctx, id)
}

const suggestionCols = `g.id, g.template_name, g.kind, g.image, g.title, g.description, g.note, g.site_name, g.suggested_by,
	coalesce((SELECT coalesce(nullif(p.email, ''), nullif(p.name, '')) FROM engine.people p WHERE p.sub = g.suggested_by), g.suggested_by),
	g.created_at, g.state,
	coalesce((SELECT coalesce(nullif(p.email, ''), nullif(p.name, '')) FROM engine.people p WHERE p.sub = g.decided_by), coalesce(g.decided_by, '')),
	g.decided_at, g.decision_note`

func (s *Service) scanSuggestions(ctx context.Context, rows pgx.Rows) ([]Suggestion, error) {
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Suggestion, error) {
		var g Suggestion
		err := r.Scan(&g.ID, &g.Template.Name, &g.Template.Kind, &g.Template.Image, &g.Template.Title, &g.Template.Description,
			&g.Note, &g.Site, &g.By, &g.ByName, &g.CreatedAt, &g.State, &g.DecidedBy, &g.DecidedAt, &g.DecisionMsg)
		return g, err
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		if cur, err := s.Get(ctx, out[i].Template.Name); err == nil {
			out[i].Current = &cur
		} else if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}
	return out, nil
}

// Suggestion returns one suggestion.
func (s *Service) Suggestion(ctx context.Context, id string) (Suggestion, error) {
	rows, err := s.Store.Pool.Query(ctx, "SELECT "+suggestionCols+" FROM engine.template_suggestions g WHERE g.id = $1", id)
	if err != nil {
		if isBadUUID(err) {
			return Suggestion{}, ErrNotFound
		}
		return Suggestion{}, err
	}
	out, err := s.scanSuggestions(ctx, rows)
	if err != nil {
		if isBadUUID(err) {
			return Suggestion{}, ErrNotFound
		}
		return Suggestion{}, err
	}
	if len(out) == 0 {
		return Suggestion{}, ErrNotFound
	}
	return out[0], nil
}

// PendingSuggestions lists suggestions waiting for an operator, oldest first.
func (s *Service) PendingSuggestions(ctx context.Context) ([]Suggestion, error) {
	rows, err := s.Store.Pool.Query(ctx, "SELECT "+suggestionCols+" FROM engine.template_suggestions g WHERE g.state = 'pending' ORDER BY g.created_at")
	if err != nil {
		return nil, err
	}
	return s.scanSuggestions(ctx, rows)
}

// SiteSuggestions lists a site's suggestions, newest first.
func (s *Service) SiteSuggestions(ctx context.Context, site string, limit int) ([]Suggestion, error) {
	rows, err := s.Store.Pool.Query(ctx, "SELECT "+suggestionCols+" FROM engine.template_suggestions g WHERE g.site_name = $1 ORDER BY g.created_at DESC LIMIT $2", site, limit)
	if err != nil {
		return nil, err
	}
	return s.scanSuggestions(ctx, rows)
}

// Decide merges or declines a pending suggestion (operators). Merging saves
// the suggested template, a new one turned off (the operator turns it on), or
// the change to an existing one keeping whether it is on; the template is
// checked again then, since the catalog may have changed meanwhile.
func (s *Service) Decide(ctx context.Context, actor, id string, merge bool, note string) error {
	note = strings.TrimSpace(note)
	if len(note) > 1000 {
		return ValidationError{"Keep the note under 1000 characters."}
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		var t Template
		var state, site string
		err := tx.QueryRow(ctx, `SELECT template_name, kind, image, title, description, state, site_name
			FROM engine.template_suggestions WHERE id = $1 FOR UPDATE`, id).Scan(&t.Name, &t.Kind, &t.Image, &t.Title, &t.Description, &state, &site)
		if errors.Is(err, pgx.ErrNoRows) || isBadUUID(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if state != "pending" {
			return ValidationError{"That suggestion was already " + state + "."}
		}
		newState := "declined"
		if merge {
			newState = "merged"
			if err := t.check(); err != nil {
				return err
			}
			var official, enabled bool
			err := tx.QueryRow(ctx, "SELECT official, enabled FROM engine.templates WHERE name = $1 FOR UPDATE", t.Name).Scan(&official, &enabled)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				_, err = tx.Exec(ctx, `INSERT INTO engine.templates (name, kind, image, title, description, enabled, updated_at, updated_by)
					VALUES ($1, $2, $3, $4, $5, false, $6, $7)`, t.Name, t.Kind, t.Image, t.Title, t.Description, s.now(), actor)
			case err != nil:
			case official:
				return ValidationError{t.Name + " is an official template now: it can't be changed in the catalog."}
			default:
				_, err = tx.Exec(ctx, `UPDATE engine.templates SET kind = $2, image = $3, title = $4, description = $5, updated_at = $6, updated_by = $7
					WHERE name = $1`, t.Name, t.Kind, t.Image, t.Title, t.Description, s.now(), actor)
			}
			if err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE engine.template_suggestions SET state = $2, decided_by = $3, decided_at = $4, decision_note = $5
			WHERE id = $1`, id, newState, actor, s.now(), note); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "templates.suggestion."+newState, site, false,
			map[string]any{"suggestion": id, "template": t.Name, "image": t.Image})
	})
}

func isBadUUID(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "22P02"
}
