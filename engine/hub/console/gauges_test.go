// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/Gin-G/public-pool-src/engine/hub/limits"
	"github.com/Gin-G/public-pool-src/engine/hub/templates"
)

func TestSiteGauges(t *testing.T) {
	use := limits.Usage{Sessions: 3, CPU: resource.MustParse("6"), Memory: resource.MustParse("24Gi"), GPUs: 1}
	two, four := 2, 4

	// Measured against the nodes; sessions against the site's total limit.
	g := siteGauges(use, &templates.NodeCapacity{Nodes: 2, CPU: "64", Memory: "263849472Ki", GPUs: map[string]int{"nvidia.com/gpu": 2}},
		limits.Limits{MaxSessions: &four, MaxCPU: "8"})
	want := []gauge{
		{Label: "CPU", Used: "6", Max: "64", Of: "nodes", Pct: 9, Level: "ok"},
		{Label: "Memory", Used: "24 GiB", Max: "251.6 GiB", Of: "nodes", Pct: 10, Level: "ok"},
		{Label: "GPUs", Used: "1", Max: "2", Of: "nodes", Pct: 50, Level: "ok"},
		{Label: "Sessions", Used: "3", Max: "4", Of: "limit", Pct: 75, Level: "warn"},
	}
	for i := range want {
		if g[i] != want[i] {
			t.Errorf("with nodes: %+v, want %+v", g[i], want[i])
		}
	}

	// No nodes reported: the site's total limits, where set; else no cap.
	g = siteGauges(use, nil, limits.Limits{MaxCPU: "6", MaxGPUs: &two})
	want = []gauge{
		{Label: "CPU", Used: "6", Max: "6", Of: "limit", Pct: 100, Level: "bad"},
		{Label: "Memory", Used: "24 GiB", Level: "none"},
		{Label: "GPUs", Used: "1", Max: "2", Of: "limit", Pct: 50, Level: "ok"},
		{Label: "Sessions", Used: "3", Level: "none"},
	}
	for i := range want {
		if g[i] != want[i] {
			t.Errorf("without nodes: %+v, want %+v", g[i], want[i])
		}
	}

	// Over the cap fills the ring; a little use still shows.
	g = siteGauges(limits.Usage{CPU: resource.MustParse("100m"), GPUs: 3}, &templates.NodeCapacity{CPU: "64", GPUs: map[string]int{"g": 2}}, limits.Limits{})
	if g[0].Pct != 1 || g[2].Pct != 100 || g[2].Level != "bad" {
		t.Errorf("sliver and overflow: %+v %+v", g[0], g[2])
	}
	if memSize(resource.MustParse("512Mi")) != "512 MiB" || cores(resource.MustParse("2500m")) != "2.5" {
		t.Error("quantity formatting")
	}
}
