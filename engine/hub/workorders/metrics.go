// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package workorders

import "github.com/prometheus/client_golang/prometheus"

var (
	created = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "hub", Name: "work_orders_created_total",
		Help: "Work orders created, by site and type (session.v1 is a launch, session-stop.v1 a stop).",
	}, []string{"site", "type"})
	reports = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "hub", Name: "work_order_reports_total",
		Help: "Work order statuses reported by sites, by site, type and reported state.",
	}, []string{"site", "type", "state"})
	sessionStart = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: "public_pool", Subsystem: "hub", Name: "session_start_seconds",
		Help:    "Time from a launch to the site reporting the session running, by site.",
		Buckets: []float64{1, 2.5, 5, 10, 20, 30, 60, 120, 300, 600, 1200},
	}, []string{"site"})
)

// Collectors returns the work order metrics (see also hubmetrics, which
// counts sessions by state from the database).
func Collectors() []prometheus.Collector {
	return []prometheus.Collector{created, reports, sessionStart}
}
