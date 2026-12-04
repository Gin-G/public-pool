// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package metrics is the Prometheus plumbing shared by the engine's
// processes (install/docs/metrics.md): one registry per process with the Go runtime,
// process and build-info metrics, the /metrics handler, and HTTP
// instrumentation for the listeners.
//
// Metric names start with public_pool_<component>_ (hub, agent). Labels
// never carry people (subjects, emails), tokens or routes: only bounded
// values such as site names, states and route patterns.
package metrics

import (
	"net/http"
	"runtime"
	"strconv"
	"strings"

	"github.com/felixge/httpsnoop"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// NewRegistry returns a registry with the Go runtime and process collectors
// and public_pool_<component>_build_info.
func NewRegistry(component, version string) *prometheus.Registry {
	reg := prometheus.NewRegistry()
	build := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "public_pool", Subsystem: component, Name: "build_info",
		Help:        "Always 1; the labels say which build is running.",
		ConstLabels: prometheus.Labels{"version": version, "goversion": runtime.Version()},
	})
	build.Set(1)
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}), build)
	return reg
}

// Handler serves reg in the Prometheus exposition formats. A collector that
// fails is reported in the scrape's errors, and the rest is still served.
func Handler(reg *prometheus.Registry) http.Handler {
	return promhttp.HandlerFor(reg, promhttp.HandlerOpts{ErrorHandling: promhttp.ContinueOnError, Registry: reg})
}

// HTTP counts and times the requests a process serves.
type HTTP struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	inFlight *prometheus.GaugeVec
}

// NewHTTP registers public_pool_<component>_http_* on reg.
func NewHTTP(reg prometheus.Registerer, component string) *HTTP {
	m := &HTTP{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "public_pool", Subsystem: component, Name: "http_requests_total",
			Help: "HTTP requests served, by listener, route pattern, method and status code.",
		}, []string{"listener", "route", "method", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: "public_pool", Subsystem: component, Name: "http_request_duration_seconds",
			Help:    "Time to serve an HTTP request (not counting WebSocket upgrades), by listener and route pattern.",
			Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30},
		}, []string{"listener", "route", "method"}),
		inFlight: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "public_pool", Subsystem: component, Name: "http_requests_in_flight",
			Help: "HTTP requests being served now, including open WebSockets and session streams.",
		}, []string{"listener"}),
	}
	reg.MustRegister(m.requests, m.duration, m.inFlight)
	return m
}

// Wrap instruments h, served on listener. The route label is the
// http.ServeMux pattern that matched (without its method), so it never
// contains IDs. Requests no pattern matched take route(r) when route is set
// and returns non-empty (e.g. "session" for the sessions host), else
// "unmatched".
func (m *HTTP) Wrap(listener string, h http.Handler, route func(*http.Request) string) http.Handler {
	if m == nil {
		return h
	}
	inFlight := m.inFlight.WithLabelValues(listener)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inFlight.Inc()
		defer inFlight.Dec()
		// ServeMux sets r.Pattern on this same request when it routes it.
		got := httpsnoop.CaptureMetrics(h, w, r)
		pattern := r.Pattern
		if _, p, ok := strings.Cut(pattern, " "); ok {
			pattern = p
		}
		if pattern == "" && route != nil {
			pattern = route(r)
		}
		if pattern == "" {
			pattern = "unmatched"
		}
		method := Method(r.Method)
		m.requests.WithLabelValues(listener, pattern, method, strconv.Itoa(got.Code)).Inc()
		if r.Header.Get("Upgrade") == "" {
			m.duration.WithLabelValues(listener, pattern, method).Observe(got.Duration.Seconds())
		}
	})
}

// Method maps r.Method to a bounded label value.
func Method(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions:
		return m
	}
	return "other"
}

// Code is a status code as a label; 0 (no response) is "error".
func Code(status int) string {
	if status == 0 {
		return "error"
	}
	return strconv.Itoa(status)
}
