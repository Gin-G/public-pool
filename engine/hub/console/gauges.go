// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"time"

	"context"
	"fmt"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/Gin-G/public-pool-src/engine/hub/enrollment"
	"github.com/Gin-G/public-pool-src/engine/hub/limits"
	"github.com/Gin-G/public-pool-src/engine/hub/templates"
	"github.com/Gin-G/public-pool-src/engine/hub/workorders"
)

// gauge is one ring on a site tile or site page: what pool sessions use at a
// site against what it can hold. Max is empty when nothing caps it.
type gauge struct {
	Label string // "CPU", "Memory", "GPUs", "Sessions"
	Used  string // for people: "12", "48 GiB"
	Max   string // "" when there is no cap to measure against
	Of    string // what Max is: "nodes" (what the nodes hold) or "limit" (the site's total limit)
	Pct   int    // 0..100, how full the ring is
	Level string // "ok", "warn", "bad", or "none" (no Max)
}

// siteTile is a site on the Pool tab: its name and state, health, and gauges.
type siteTile struct {
	Site   enrollment.Site
	Health string // Ready, Degraded, Unreachable, Unknown
	Nodes  int    // Ready nodes reported (0: not reported)
	Gauges []gauge
	// Problems: the site's failing preflight checks; while there are any it
	// takes no sessions.
	Problems []templates.CheckProblem
	// ForeignKey: the site reports a hub key announcement this hub's key
	// store didn't make (ADR-0031).
	ForeignKey bool
}

// hubKeyView is a site's trust in the hub's signing keys, for the console
// (ADR-0031).
type hubKeyView struct {
	Reported bool // false: an agent that doesn't report it
	Trusted  int
	Pending  []pendingKeyView
	// Foreign: a pending key this hub's key store doesn't hold.
	Foreign bool
}

type pendingKeyView struct {
	Kid                string
	Since, TrustedFrom time.Time
	Ours               bool
}

// hubKeys compares what a site reports with the keys this hub's key store
// (OpenBao) holds: a key announced to the site that the store didn't make
// means someone else signed an endorsement with the hub's key.
func (c *Console) hubKeys(ctx context.Context, caps templates.Caps) hubKeyView {
	var v hubKeyView
	if caps.HubKeys == nil {
		return v
	}
	v.Reported, v.Trusted = true, len(caps.HubKeys.Trusted)
	ours := map[string]bool{}
	if c.cfg.Orders != nil && c.cfg.Orders.Signer != nil {
		if ks, err := c.cfg.Orders.Signer.Keys(ctx); err == nil {
			for _, k := range ks {
				ours[k.Kid] = true
			}
		}
	}
	for _, p := range caps.HubKeys.Pending {
		pv := pendingKeyView{Kid: p.Kid, Since: p.Since, TrustedFrom: p.TrustedFrom, Ours: ours[p.Kid]}
		v.Foreign = v.Foreign || !pv.Ours
		v.Pending = append(v.Pending, pv)
	}
	return v
}

// siteGauges measures what pool sessions use at a site (u) against what its
// nodes hold (capacity, nil when the site doesn't report it), else the site's
// "everyone together" limit (total). Sessions only have the limit.
func siteGauges(u limits.Usage, capacity *templates.NodeCapacity, total limits.Limits) []gauge {
	cpu := gauge{Label: "CPU", Used: cores(u.CPU)}
	mem := gauge{Label: "Memory", Used: memSize(u.Memory)}
	gpu := gauge{Label: "GPUs", Used: strconv.Itoa(u.GPUs)}
	ses := gauge{Label: "Sessions", Used: strconv.Itoa(u.Sessions)}
	if capacity != nil {
		if q, err := resource.ParseQuantity(capacity.CPU); err == nil {
			cpu.measure(u.CPU.AsApproximateFloat64(), q.AsApproximateFloat64(), cores(q), "nodes")
		}
		if q, err := resource.ParseQuantity(capacity.Memory); err == nil {
			mem.measure(u.Memory.AsApproximateFloat64(), q.AsApproximateFloat64(), memSize(q), "nodes")
		}
		if n := capacity.GPUCount(); n > 0 {
			gpu.measure(float64(u.GPUs), float64(n), strconv.Itoa(n), "nodes")
		}
	}
	if cpu.Max == "" && total.MaxCPU != "" {
		if q, err := resource.ParseQuantity(total.MaxCPU); err == nil {
			cpu.measure(u.CPU.AsApproximateFloat64(), q.AsApproximateFloat64(), cores(q), "limit")
		}
	}
	if mem.Max == "" && total.MaxMemory != "" {
		if q, err := resource.ParseQuantity(total.MaxMemory); err == nil {
			mem.measure(u.Memory.AsApproximateFloat64(), q.AsApproximateFloat64(), memSize(q), "limit")
		}
	}
	if gpu.Max == "" && total.MaxGPUs != nil {
		gpu.measure(float64(u.GPUs), float64(*total.MaxGPUs), strconv.Itoa(*total.MaxGPUs), "limit")
	}
	if total.MaxSessions != nil {
		ses.measure(float64(u.Sessions), float64(*total.MaxSessions), strconv.Itoa(*total.MaxSessions), "limit")
	}
	for _, g := range []*gauge{&cpu, &mem, &gpu, &ses} {
		if g.Max == "" {
			g.Level = "none"
		}
	}
	return []gauge{cpu, mem, gpu, ses}
}

func (g *gauge) measure(used, max float64, label, of string) {
	g.Max, g.Of = label, of
	switch {
	case max <= 0 && used > 0:
		g.Pct = 100
	case max <= 0:
		g.Pct = 0
	default:
		g.Pct = int(used/max*100 + 0.5)
	}
	if used > 0 && g.Pct == 0 {
		g.Pct = 1 // something is running: show a sliver
	}
	g.Pct = min(g.Pct, 100)
	switch {
	case g.Pct >= 90:
		g.Level = "bad"
	case g.Pct >= 70:
		g.Level = "warn"
	default:
		g.Level = "ok"
	}
}

// cores shows a CPU quantity in cores: "64", "2.5".
func cores(q resource.Quantity) string {
	return trim(q.AsApproximateFloat64())
}

// memSize shows a memory quantity in binary units: "512 MiB", "251.5 GiB".
func memSize(q resource.Quantity) string {
	v := q.AsApproximateFloat64()
	if v == 0 {
		return "0"
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	return trim(v) + " " + units[i]
}

// trim: at most one decimal place, none when it's whole.
func trim(v float64) string {
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0")
}

// siteTiles builds the Pool tab's tiles: each site's health, and what its
// sessions use against what its nodes hold (else its total limits).
func (c *Console) siteTiles(ctx context.Context, sites []enrollment.Site) ([]siteTile, error) {
	usage, err := c.cfg.Limits.BySite(ctx)
	if err != nil {
		return nil, err
	}
	health, err := c.healths(ctx)
	if err != nil {
		return nil, err
	}
	tiles := make([]siteTile, 0, len(sites))
	for _, site := range sites {
		t, err := c.siteTile(ctx, site, usage[site.Name], health[site.Name])
		if err != nil {
			return nil, err
		}
		tiles = append(tiles, t)
	}
	return tiles, nil
}

func (c *Console) siteTile(ctx context.Context, site enrollment.Site, u limits.Usage, health string) (siteTile, error) {
	t := siteTile{Site: site, Health: health}
	if t.Health == "" {
		t.Health = workorders.HealthUnknown
	}
	caps, err := c.siteCaps(ctx, site.Name)
	if err != nil {
		return t, err
	}
	total, err := c.siteTotal(ctx, site.Name)
	if err != nil {
		return t, err
	}
	if caps.Capacity != nil {
		t.Nodes = caps.Capacity.Nodes
	}
	t.Problems = caps.Problems
	t.ForeignKey = c.hubKeys(ctx, caps).Foreign
	t.Gauges = siteGauges(u, caps.Capacity, total)
	return t, nil
}

// siteTotal is the site's "everyone together" limit (empty: none set).
func (c *Console) siteTotal(ctx context.Context, site string) (limits.Limits, error) {
	rows, err := c.cfg.Limits.List(ctx, limits.ScopeSiteTotal, site)
	if err != nil || len(rows) == 0 {
		return limits.Limits{}, err
	}
	return rows[0].Limits, nil
}

// healths is each site's health from its last offer and heartbeat.
func (c *Console) healths(ctx context.Context) (map[string]string, error) {
	orders := c.cfg.Orders
	if orders == nil {
		orders = &workorders.Service{Store: c.store}
	}
	offers, err := orders.Offers(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, o := range offers {
		out[o.Site] = o.Health
	}
	return out, nil
}
