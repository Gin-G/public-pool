// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package netguard

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// TestChartDeniedRanges: the admission fence checks every session policy
// keeps AlwaysDenied closed, from its own copy of the list in the chart
// (ADR-0028 §2). The two must be identical.
func TestChartDeniedRanges(t *testing.T) {
	b, err := os.ReadFile("../../charts/public-pool/templates/_helpers.tpl")
	if err != nil {
		t.Fatal(err)
	}
	_, block, ok := strings.Cut(string(b), `{{- define "public-pool.alwaysDeniedCIDRs" -}}`)
	block, _, ok2 := strings.Cut(block, "{{- end -}}")
	if !ok || !ok2 {
		t.Fatal("public-pool.alwaysDeniedCIDRs not found in _helpers.tpl")
	}
	var chart []string
	for _, l := range strings.Split(block, "\n") {
		if c, found := strings.CutPrefix(strings.TrimSpace(l), "- "); found {
			chart = append(chart, c)
		}
	}
	if !slices.Equal(chart, AlwaysDenied) {
		t.Fatalf("chart _helpers.tpl alwaysDeniedCIDRs:\n%v\nnetguard.AlwaysDenied:\n%v", chart, AlwaysDenied)
	}
}
