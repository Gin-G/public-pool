// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package preflight

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	checkStatus = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "preflight_check",
		Help: "1 for each check's status in the last preflight run (Pass, Fail, Skipped, NotApplicable), by check ID and severity.",
	}, []string{"check", "severity", "status"})
	phase = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "preflight_phase",
		Help: "1 for the site phase from the last preflight run (Ready, Degraded, NotReady), 0 for the others.",
	}, []string{"phase"})
	lastRun = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "preflight_last_run_timestamp_seconds",
		Help: "When the last preflight run started, as a Unix time.",
	})
	runSeconds = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "preflight_duration_seconds",
		Help: "How long the last preflight run took.",
	})
	runs = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "preflight_runs_total",
		Help: "Preflight runs, by result (ok: it produced a report, whatever the checks said; error: it couldn't run).",
	}, []string{"result"})
)

// Collectors returns the preflight metrics. Observe and ObserveError set them.
func Collectors() []prometheus.Collector {
	return []prometheus.Collector{checkStatus, phase, lastRun, runSeconds, runs}
}

// Observe records a finished run.
func Observe(rep *Report, took time.Duration) {
	runs.WithLabelValues("ok").Inc()
	lastRun.Set(float64(rep.StartedAt.UnixMilli()) / 1000)
	runSeconds.Set(took.Seconds())
	checkStatus.Reset()
	for _, r := range rep.Results {
		checkStatus.WithLabelValues(r.ID, string(r.Severity), string(r.Status)).Set(1)
	}
	current := rep.Phase()
	for _, p := range []Phase{PhaseReady, PhaseDegraded, PhaseNotReady} {
		v := 0.0
		if p == current {
			v = 1
		}
		phase.WithLabelValues(string(p)).Set(v)
	}
}

// ObserveError records a run that couldn't produce a report.
func ObserveError() { runs.WithLabelValues("error").Inc() }
