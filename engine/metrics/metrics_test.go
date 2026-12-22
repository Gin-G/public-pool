// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestHTTP(t *testing.T) {
	reg := NewRegistry("hub", "v1.2.3")
	m := NewHTTP(reg, "hub")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /sites/{site}", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	mux.HandleFunc("GET /stream", func(w http.ResponseWriter, r *http.Request) {
		// Streaming and hijacking must still work through the wrapper.
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush: %v", err)
		}
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
		buf.Flush()
	})
	mux.Handle("GET /metrics", Handler(reg))
	session := func(r *http.Request) string {
		if r.Host == "sessions.test" {
			return "session"
		}
		return ""
	}
	srv := httptest.NewServer(m.Wrap("public", mux, session))
	defer srv.Close()

	get := func(path, host string) int {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		if host != "" {
			req.Host = host
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	get("/sites/a", "")
	get("/sites/b", "")
	get("/nope", "")
	get("/nope", "sessions.test")
	get("/stream", "")

	for labels, want := range map[[4]string]float64{
		{"public", "/sites/{site}", "GET", "200"}: 2,
		{"public", "unmatched", "GET", "404"}:     1,
		{"public", "session", "GET", "404"}:       1,
	} {
		if got := testutil.ToFloat64(m.requests.WithLabelValues(labels[:]...)); got != want {
			t.Errorf("requests%v = %v, want %v", labels, got, want)
		}
	}
	if n := testutil.CollectAndCount(m.requests); n != 4 {
		t.Errorf("%d request series, want 4 (no IDs in labels)", n)
	}

	// The exposition has the build info and the runtime metrics.
	resp, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var found []string
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		for _, p := range []string{`public_pool_hub_build_info{goversion="go`, "go_goroutines ", "process_start_time_seconds ",
			`public_pool_hub_http_request_duration_seconds_count{listener="public",method="GET",route="/sites/{site}"} 2`} {
			if strings.HasPrefix(line, p) {
				found = append(found, p)
			}
		}
	}
	if len(found) != 4 {
		t.Errorf("exposition is missing some of the expected series; found %q", found)
	}
}

func TestLabels(t *testing.T) {
	if Method("PROPFIND") != "other" || Method("GET") != "GET" {
		t.Error("Method")
	}
	if Code(0) != "error" || Code(204) != "204" {
		t.Error("Code")
	}
}
