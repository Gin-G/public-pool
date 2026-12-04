// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"github.com/prometheus/client_golang/prometheus"
)

// auditEvents counts audit records by action. Every decision the hub records
// (sign-ins, invitations, approvals, access changes, work orders, ...) is an
// audit record, so this is the hub's event counter. A record written in a
// transaction that then rolls back is still counted (rare: errors only).
var auditEvents = prometheus.NewCounterVec(prometheus.CounterOpts{
	Namespace: "public_pool", Subsystem: "hub", Name: "audit_events_total",
	Help: "Audit records written, by action and whether the record is an alert.",
}, []string{"action", "alert"})

// Collectors returns the store's event metrics (audit events).
func Collectors() []prometheus.Collector {
	return []prometheus.Collector{auditEvents}
}

// PoolCollector reports st's connection pool statistics.
func PoolCollector(st *Store) prometheus.Collector { return poolCollector{st} }

var (
	poolConns = prometheus.NewDesc("public_pool_hub_db_connections",
		"Database connections in the hub's pool, by state.", []string{"state"}, nil)
	poolMax = prometheus.NewDesc("public_pool_hub_db_max_connections",
		"Most connections the hub's pool may open.", nil, nil)
	poolAcquires = prometheus.NewDesc("public_pool_hub_db_acquires_total",
		"Connections acquired from the pool.", nil, nil)
	poolEmptyAcquires = prometheus.NewDesc("public_pool_hub_db_empty_acquires_total",
		"Acquires that had to wait for a connection (none idle).", nil, nil)
	poolAcquireWait = prometheus.NewDesc("public_pool_hub_db_acquire_wait_seconds_total",
		"Time spent waiting to acquire a connection.", nil, nil)
	poolCanceled = prometheus.NewDesc("public_pool_hub_db_canceled_acquires_total",
		"Acquires canceled (by their context) before getting a connection.", nil, nil)
)

// poolCollector reads pgxpool's own statistics (no queries).
type poolCollector struct{ st *Store }

func (c poolCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{poolConns, poolMax, poolAcquires, poolEmptyAcquires, poolAcquireWait, poolCanceled} {
		ch <- d
	}
}

func (c poolCollector) Collect(ch chan<- prometheus.Metric) {
	s := c.st.Pool.Stat()
	ch <- prometheus.MustNewConstMetric(poolConns, prometheus.GaugeValue, float64(s.AcquiredConns()), "acquired")
	ch <- prometheus.MustNewConstMetric(poolConns, prometheus.GaugeValue, float64(s.IdleConns()), "idle")
	ch <- prometheus.MustNewConstMetric(poolConns, prometheus.GaugeValue, float64(s.ConstructingConns()), "constructing")
	ch <- prometheus.MustNewConstMetric(poolMax, prometheus.GaugeValue, float64(s.MaxConns()))
	ch <- prometheus.MustNewConstMetric(poolAcquires, prometheus.CounterValue, float64(s.AcquireCount()))
	ch <- prometheus.MustNewConstMetric(poolEmptyAcquires, prometheus.CounterValue, float64(s.EmptyAcquireCount()))
	ch <- prometheus.MustNewConstMetric(poolAcquireWait, prometheus.CounterValue, s.AcquireDuration().Seconds())
	ch <- prometheus.MustNewConstMetric(poolCanceled, prometheus.CounterValue, float64(s.CanceledAcquireCount()))
}
