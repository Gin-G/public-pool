// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package sitelink

import (
	"encoding/json"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	hubRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "hub_requests_total",
		Help: "Calls to the hub's agent listener, by call (offer, pull, status) and status code (error: no response).",
	}, []string{"op", "code"})
	hubDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "hub_request_duration_seconds",
		Help:    "Time for a call to the hub's agent listener, by call.",
		Buckets: []float64{.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30},
	}, []string{"op"})
	offerPublished = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "offer_published_timestamp_seconds",
		Help: "When the hub last accepted this site's offer (its heartbeat), as a Unix time.",
	})
	hubKeysPending = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "hub_keys_pending",
		Help: "Hub signing keys announced to this site and still in their announcement window (ADR-0031). Alert on any rise your pool's operators didn't plan: a compromised hub announces its own key.",
	})
	sessionsReaped = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "sessions_ended_total",
		Help: "Sessions this site ended on its own or found ended (ADR-0033), by reason: IdleTimeout, MaxLifetime, Exited.",
	}, []string{"reason"})
	offerPhase = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "offer_phase",
		Help: "1 for the phase in the site's last published offer (Ready, Degraded, NotReady), 0 for the others.",
	}, []string{"phase"})

	tunnelUp = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "tunnel_up",
		Help: "1 while the tunnel to the hub is open.",
	})
	tunnelConnects = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "tunnel_connects_total",
		Help: "Attempts to open the tunnel to the hub, by result (ok, error).",
	}, []string{"result"})
	tunnelStreams = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "tunnel_streams_total",
		Help: "Connections the hub asked for through the tunnel, by result: ok, unknown_route (no such session here), unreachable (the session didn't answer), bad_request.",
	}, []string{"result"})
	tunnelStreamsOpen = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "tunnel_streams_open",
		Help: "Connections to sessions open through the tunnel now.",
	})

	ordersInFlight = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "work_orders_in_flight",
		Help: "Work orders being carried out now.",
	})
	orderResults = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "work_orders_total",
		Help: "Work orders carried out, by type and resulting state (running, stopped, failed).",
	}, []string{"type", "state"})
	orderDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "work_order_duration_seconds",
		Help:    "Time to carry out a work order (for a launch: until the session is ready or has failed), by type and resulting state.",
		Buckets: []float64{.5, 1, 2.5, 5, 10, 20, 30, 60, 120, 300, 600},
	}, []string{"type", "state"})
	statusLost = prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "work_order_status_lost_total",
		Help: "Work order statuses the hub never received (every retry failed).",
	})
	ordersRefused = prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "work_orders_refused_total",
		Help: "Work orders dropped before running: unsigned, signed by an untrusted key, for another site, expired, or without a valid sign-in (ADR-0023).",
	})
	keyRotations = prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "site_key_rotations_total",
		Help: "Site key versions registered with the hub after OpenBao rotated the key.",
	})
)

var phases = []string{"Ready", "Degraded", "NotReady"}

// Collectors returns the agent's link metrics.
func Collectors() []prometheus.Collector {
	return []prometheus.Collector{hubRequests, hubDuration, offerPublished, offerPhase, hubKeysPending, sessionsReaped,
		tunnelUp, tunnelConnects, tunnelStreams, tunnelStreamsOpen,
		ordersInFlight, orderResults, orderDuration, statusLost, ordersRefused, keyRotations}
}

func observePhase(offer json.RawMessage) {
	var o struct {
		Phase string `json:"phase"`
	}
	_ = json.Unmarshal(offer, &o)
	for _, p := range phases {
		v := 0.0
		if p == o.Phase {
			v = 1
		}
		offerPhase.WithLabelValues(p).Set(v)
	}
}

// orderType and orderState keep labels to known values.
func orderType(t string) string {
	switch t {
	case "session.v1", "session-stop.v1":
		return t
	}
	return "other"
}

func orderState(s string) string {
	switch s {
	case "running", "stopped", "failed":
		return s
	}
	return "other"
}
