// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package preflight

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestObserve(t *testing.T) {
	rep := &Report{StartedAt: time.Unix(1700000000, 0), Results: []Result{
		{ID: "a", Severity: Blocking, Outcome: Outcome{Status: StatusPass}},
		{ID: "b", Severity: Gating, Outcome: Outcome{Status: StatusFail}},
	}}
	Observe(rep, 2*time.Second)
	if v := testutil.ToFloat64(checkStatus.WithLabelValues("b", "Gating", "Fail")); v != 1 {
		t.Errorf("check b = %v", v)
	}
	if v := testutil.ToFloat64(phase.WithLabelValues(string(rep.Phase()))); v != 1 {
		t.Errorf("phase %s = %v", rep.Phase(), v)
	}
	if v := testutil.ToFloat64(lastRun); v != 1700000000 {
		t.Errorf("last run = %v", v)
	}
	// A later run replaces the check series: checks that no longer run go away.
	Observe(&Report{StartedAt: time.Now(), Results: []Result{{ID: "a", Severity: Blocking, Outcome: Outcome{Status: StatusPass}}}}, time.Second)
	if n := testutil.CollectAndCount(checkStatus); n != 1 {
		t.Errorf("%d check series after the second run, want 1", n)
	}
	if v := testutil.ToFloat64(phase.WithLabelValues("Ready")); v != 1 {
		t.Errorf("Ready = %v", v)
	}
}
