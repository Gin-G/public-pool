// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package templates

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jackc/pgx/v5"

	engineconfig "github.com/Gin-G/public-pool-src/engine/config"
	"github.com/Gin-G/public-pool-src/engine/hub/store"
)

// --- sizes (ADR-0021) ------------------------------------------------------------

// SiteSizes are the sizes a site runs: the ones its admins defined in the
// hub (custom), else the ones from its chart (its offer). Sizes over the
// site's current limits are left out.
func (s *Service) SiteSizes(ctx context.Context, site string, caps Caps) ([]engineconfig.Flavor, bool, error) {
	rows, err := s.Store.Pool.Query(ctx, "SELECT spec FROM engine.site_sizes WHERE site_name = $1 ORDER BY position, name", site)
	if err != nil {
		return nil, false, err
	}
	specs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (engineconfig.Flavor, error) {
		var raw []byte
		var f engineconfig.Flavor
		if err := r.Scan(&raw); err != nil {
			return f, err
		}
		return f, json.Unmarshal(raw, &f)
	})
	if err != nil {
		return nil, false, err
	}
	if len(specs) == 0 {
		return caps.Flavors, false, nil
	}
	out := []engineconfig.Flavor{}
	for _, f := range specs {
		if caps.Limits.Check(f) == nil {
			out = append(out, f)
		}
	}
	return out, true, nil
}

// SiteSizeRows are a site's sizes as defined in the hub, including any over
// the site's current limits (with why), for the site's page.
type SiteSize struct {
	engineconfig.Flavor
	Problem string // why the site won't run it now ("" if fine)
}

func (s *Service) SiteSizeRows(ctx context.Context, site string, caps Caps) ([]SiteSize, bool, error) {
	rows, err := s.Store.Pool.Query(ctx, "SELECT spec FROM engine.site_sizes WHERE site_name = $1 ORDER BY position, name", site)
	if err != nil {
		return nil, false, err
	}
	var out []SiteSize
	for rows.Next() {
		var raw []byte
		var f engineconfig.Flavor
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			return nil, false, err
		}
		if err := json.Unmarshal(raw, &f); err != nil {
			rows.Close()
			return nil, false, err
		}
		row := SiteSize{Flavor: f}
		if err := caps.Limits.Check(f); err != nil {
			row.Problem = err.Error()
		}
		out = append(out, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(out) > 0 {
		return out, true, nil
	}
	for _, f := range caps.Flavors {
		out = append(out, SiteSize{Flavor: f})
	}
	return out, false, nil
}

// customize copies the site's chart sizes into the hub the first time its
// admins change sizes, so editing one size doesn't drop the others.
func (s *Service) customize(ctx context.Context, tx pgx.Tx, actor, site string, caps Caps) error {
	var n int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM engine.site_sizes WHERE site_name = $1", site).Scan(&n); err != nil || n > 0 {
		return err
	}
	for i, f := range caps.Flavors {
		b, _ := json.Marshal(f)
		if _, err := tx.Exec(ctx, `INSERT INTO engine.site_sizes (site_name, name, spec, position, updated_at, updated_by)
			VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING`, site, f.Name, b, i, s.now(), actor); err != nil {
			return err
		}
	}
	return nil
}

// SaveSize adds or replaces one size at a site. It must fit the site's limits.
func (s *Service) SaveSize(ctx context.Context, actor, site string, f engineconfig.Flavor, caps Caps) error {
	if err := caps.Limits.Check(f); err != nil {
		return ValidationError{strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + "."}
	}
	if f.GPU.Count == 0 {
		f.GPU.ResourceName = ""
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if err := s.customize(ctx, tx, actor, site, caps); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO engine.site_sizes (site_name, name, spec, position, updated_at, updated_by)
			VALUES ($1, $2, $3, (SELECT coalesce(max(position), -1) + 1 FROM engine.site_sizes WHERE site_name = $1), $4, $5)
			ON CONFLICT (site_name, name) DO UPDATE SET spec = $3, updated_at = $4, updated_by = $5`, site, f.Name, b, s.now(), actor); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "sizes.save", site, false, map[string]any{"size": f.Name, "cpu": f.CPU, "memory": f.Memory, "gpus": f.GPU.Count})
	})
}

// DeleteSize removes one size at a site. A site keeps at least one size.
func (s *Service) DeleteSize(ctx context.Context, actor, site, name string, caps Caps) error {
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if err := s.customize(ctx, tx, actor, site, caps); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM engine.site_sizes WHERE site_name = $1", site).Scan(&n); err != nil {
			return err
		}
		if n <= 1 {
			return ValidationError{"A site needs at least one size."}
		}
		tag, err := tx.Exec(ctx, "DELETE FROM engine.site_sizes WHERE site_name = $1 AND name = $2", site, name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return store.Audit(ctx, tx, actor, "sizes.delete", site, false, map[string]any{"size": name})
	})
}
