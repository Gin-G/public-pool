// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package tunnel

import "github.com/prometheus/client_golang/prometheus"

var (
	connections = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "hub", Name: "tunnel_connections_total",
		Help: "Tunnels opened by site agents (a reconnect counts again).",
	}, []string{"site"})
	streams = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "hub", Name: "tunnel_streams_total",
		Help: "Connections to sessions through a site's tunnel, by result: ok, no_tunnel (the site isn't connected), refused (the agent couldn't reach the session), error.",
	}, []string{"site", "result"})
	forwarded = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "hub", Name: "tunnel_forwarded_total",
		Help: "Connections to sessions this hub replica opened through the replica that holds the site's tunnel, by result: ok, no_tunnel (no replica holds one), error.",
	}, []string{"site", "result"})
	streamsOpen = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "public_pool", Subsystem: "hub", Name: "tunnel_streams_open",
		Help: "Connections to sessions open through tunnels now.",
	})
	proxied = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "hub", Name: "session_requests_total",
		Help: "Requests to the sessions host, by outcome: proxied, closed (an open connection closed because its owner signed out or their login ended), signed_in, link_expired, not_signed_in, not_found, ended, unreachable, no_tunnel, cross_origin, bad_path, error.",
	}, []string{"outcome"})
)

// Collectors returns the tunnel and session proxy metrics.
func Collectors() []prometheus.Collector {
	return []prometheus.Collector{connections, streams, forwarded, streamsOpen, proxied}
}
