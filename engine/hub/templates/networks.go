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
	"github.com/Gin-G/public-pool-src/engine/netguard"
)

// SiteNetwork is an allowed network set in the hub for a site (ADR-0023),
// with why the site won't use it now ("" if fine).
type SiteNetwork struct {
	engineconfig.AllowedNetwork
	Problem string
}

// checkNetwork: valid, and inside the ranges the site lets the hub open.
func checkNetwork(n engineconfig.AllowedNetwork, caps Caps) error {
	if err := netguard.Validate(n); err != nil {
		return err
	}
	if !netguard.Within(n.CIDR, caps.HubAllowedWithin) {
		if len(caps.HubAllowedWithin) == 0 {
			return ValidationError{"This site doesn't let the hub open networks (platform.networkPolicy.sessions.hubAllowedWithin is empty in its chart)."}
		}
		return ValidationError{n.CIDR + " is outside the ranges this site lets the hub open: " + strings.Join(caps.HubAllowedWithin, ", ") + "."}
	}
	return nil
}

// SiteNetworks returns a site's hub-set networks, each with its problem.
func (s *Service) SiteNetworks(ctx context.Context, site string, caps Caps) ([]SiteNetwork, error) {
	rows, err := s.Store.Pool.Query(ctx, "SELECT spec FROM engine.site_networks WHERE site_name = $1 ORDER BY name", site)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SiteNetwork
	for rows.Next() {
		var raw []byte
		var n engineconfig.AllowedNetwork
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &n); err != nil {
			return nil, err
		}
		row := SiteNetwork{AllowedNetwork: n}
		if err := checkNetwork(n, caps); err != nil {
			row.Problem = err.Error()
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// LaunchNetworks are the hub-set networks a session at site gets: only those
// the site's current offer still allows.
func (s *Service) LaunchNetworks(ctx context.Context, site string, caps Caps) ([]engineconfig.AllowedNetwork, error) {
	rows, err := s.SiteNetworks(ctx, site, caps)
	if err != nil {
		return nil, err
	}
	var out []engineconfig.AllowedNetwork
	for _, r := range rows {
		if r.Problem == "" {
			out = append(out, r.AllowedNetwork)
		}
	}
	return out, nil
}

// SaveNetwork adds or replaces one allowed network at a site.
func (s *Service) SaveNetwork(ctx context.Context, actor, site string, n engineconfig.AllowedNetwork, caps Caps) error {
	if err := checkNetwork(n, caps); err != nil {
		if _, ok := err.(ValidationError); ok {
			return err
		}
		msg := err.Error()
		return ValidationError{strings.ToUpper(msg[:1]) + msg[1:] + "."}
	}
	b, err := json.Marshal(n)
	if err != nil {
		return err
	}
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO engine.site_networks (site_name, name, spec, updated_at, updated_by)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (site_name, name) DO UPDATE SET spec = $3, updated_at = $4, updated_by = $5`, site, n.Name, b, s.now(), actor); err != nil {
			return err
		}
		return store.Audit(ctx, tx, actor, "networks.save", site, false, map[string]any{"network": n.Name, "cidr": n.CIDR, "ports": n.Ports})
	})
}

// DeleteNetwork removes one allowed network at a site.
func (s *Service) DeleteNetwork(ctx context.Context, actor, site, name string) error {
	return s.Store.InTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "DELETE FROM engine.site_networks WHERE site_name = $1 AND name = $2", site, name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return store.Audit(ctx, tx, actor, "networks.delete", site, false, map[string]any{"network": name})
	})
}
