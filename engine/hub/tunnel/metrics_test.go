// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package tunnel_test

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/Gin-G/public-pool-src/engine/agent/sitelink"
	"github.com/Gin-G/public-pool-src/engine/hub/hubmetrics"
	"github.com/Gin-G/public-pool-src/engine/hub/store"
	"github.com/Gin-G/public-pool-src/engine/hub/tunnel"
	"github.com/Gin-G/public-pool-src/engine/hub/workorders"
	"github.com/Gin-G/public-pool-src/engine/metrics"
)

// checkMetrics runs after TestSessionThroughTunnel: what the hub and the
// agent count should match what the test did.
func checkMetrics(t *testing.T, st *store.Store, orders *workorders.Service, reg *tunnel.Registry) {
	t.Helper()
	hub := metrics.NewRegistry("hub", "test")
	hub.MustRegister(store.Collectors()...)
	hub.MustRegister(tunnel.Collectors()...)
	hub.MustRegister(workorders.Collectors()...)
	hub.MustRegister(store.PoolCollector(st), &hubmetrics.Collector{Store: st, Orders: orders, Tunnels: reg, CacheFor: time.Nanosecond})
	agent := metrics.NewRegistry("agent", "test")
	agent.MustRegister(sitelink.Collectors()...)

	want := map[string]float64{
		// Hub: events.
		`public_pool_hub_build_info{goversion=*,version="test"}`:                                         1,
		`public_pool_hub_audit_events_total{action="site.approve",alert="false"}`:                        1,
		`public_pool_hub_audit_events_total{action="workorder.create",alert="false"}`:                    4,
		`public_pool_hub_work_orders_created_total{site="site-a",type="session.v1"}`:                     3,
		`public_pool_hub_work_orders_created_total{site="site-a",type="session-stop.v1"}`:                1,
		`public_pool_hub_work_order_reports_total{site="site-a",state="running",type="session.v1"}`:      2,
		`public_pool_hub_work_order_reports_total{site="site-a",state="stopped",type="session-stop.v1"}`: 1,
		`public_pool_hub_session_start_seconds_count{site="site-a"}`:                                     2,
		`public_pool_hub_tunnel_connections_total{site="site-a"}`:                                        1,
		`public_pool_hub_session_requests_total{outcome="signed_in"}`:                                    4,
		`public_pool_hub_session_requests_total{outcome="link_expired"}`:                                 2,
		`public_pool_hub_session_requests_total{outcome="authorize"}`:                                    6,
		`public_pool_hub_session_requests_total{outcome="not_found"}`:                                    2,
		`public_pool_hub_session_requests_total{outcome="ended"}`:                                        1,
		`public_pool_hub_session_requests_total{outcome="proxied"}`:                                      31,
		`public_pool_hub_session_requests_total{outcome="closed"}`:                                       2,
		`public_pool_hub_session_requests_total{outcome="bad_path"}`:                                     7,
		`public_pool_hub_session_requests_total{outcome="cross_origin"}`:                                 2,
		// Hub: state from the database.
		`public_pool_hub_database_up`:                                                   1,
		`public_pool_hub_sites{state="active"}`:                                         1,
		`public_pool_hub_sites{state="revoked"}`:                                        0,
		`public_pool_hub_site_health{health="Ready",site="site-a"}`:                     1,
		`public_pool_hub_site_tunnel_connected{site="site-a"}`:                          1,
		`public_pool_hub_tunnels_connected`:                                             1,
		`public_pool_hub_sessions{site="site-a",state="stopped",template="jupyterlab"}`: 1,
		`public_pool_hub_sessions{site="site-a",state="running",template="strip"}`:      1,
		`public_pool_hub_work_order_oldest_queued_seconds{site="site-a"}`:               0,
		`public_pool_hub_join_requests_pending`:                                         0,
		`public_pool_hub_invitations_open`:                                              0,
		`public_pool_hub_people`:                                                        1,
		`public_pool_hub_operators`:                                                     0,
		// Agent.
		`public_pool_agent_build_info{goversion=*,version="test"}`:                    1,
		`public_pool_agent_work_orders_total{state="running",type="session.v1"}`:      2,
		`public_pool_agent_work_orders_total{state="stopped",type="session-stop.v1"}`: 1,
		`public_pool_agent_work_orders_refused_total`:                                 2,
		`public_pool_agent_site_key_rotations_total`:                                  1,
		`public_pool_agent_work_orders_in_flight`:                                     0,
		`public_pool_agent_tunnel_up`:                                                 1,
		`public_pool_agent_tunnel_connects_total{result="ok"}`:                        1,
		`public_pool_agent_offer_phase{phase="Ready"}`:                                1,
		`public_pool_agent_offer_phase{phase="NotReady"}`:                             0,
		`public_pool_agent_hub_requests_total{code="200",op="pull"}`:                  -1, // any
		`public_pool_agent_hub_requests_total{code="204",op="offer"}`:                 -1,
		`public_pool_agent_hub_requests_total{code="204",op="status"}`:                5,
	}
	var problems []string
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := gather(t, hub)
		for k, v := range gather(t, agent) {
			got[k] = v
		}
		problems = problems[:0]
		for k, w := range want {
			v, ok := got[k]
			switch {
			case !ok:
				problems = append(problems, "missing "+k)
			case w >= 0 && v != w:
				problems = append(problems, fmt.Sprintf("%s = %v, want %v", k, v, w))
			}
		}
		// Labels never carry people or routes.
		for k := range got {
			if strings.Contains(k, "jane") || strings.Contains(k, "uni.example") {
				problems = append(problems, "a label names a person: "+k)
			}
		}
		if len(problems) == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	sort.Strings(problems)
	for _, p := range problems {
		t.Error(p)
	}
}

// gather flattens reg into "name{label="value",...}" → value. The goversion
// label is written as goversion=* so tests don't depend on the toolchain.
func gather(t *testing.T, reg *prometheus.Registry) map[string]float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, mf := range mfs {
		for _, m := range mf.GetMetric() {
			var labels []string
			for _, l := range m.GetLabel() {
				v := fmt.Sprintf("%q", l.GetValue())
				if l.GetName() == "goversion" {
					v = "*"
				}
				labels = append(labels, l.GetName()+"="+v)
			}
			name := mf.GetName()
			if len(labels) > 0 {
				name += "{" + strings.Join(labels, ",") + "}"
			}
			switch {
			case m.Counter != nil:
				out[name] = m.Counter.GetValue()
			case m.Gauge != nil:
				out[name] = m.Gauge.GetValue()
			case m.Histogram != nil:
				out[strings.Replace(name, mf.GetName(), mf.GetName()+"_count", 1)] = float64(m.Histogram.GetSampleCount())
			}
		}
	}
	return out
}
