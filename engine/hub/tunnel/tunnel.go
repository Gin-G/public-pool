// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package tunnel is the hub side of the agent-initiated reverse tunnel
// (ADR-0003, ADR-0016): each site's agent keeps one outbound WebSocket to the
// hub, multiplexed with yamux; the hub opens a stream per connection to a
// session and the agent connects it to the session's Service.
//
// Stream protocol (hub → agent): the hub writes "route <id>\n"; the agent
// answers "ok\n" and then carries raw bytes, or "err <reason>\n" and closes.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package tunnel

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"github.com/Gin-G/public-pool-src/engine/api"
)

// ErrNoTunnel: the site's agent isn't connected.
var ErrNoTunnel = errors.New("the site isn't connected")

// Registry holds each site's tunnel.
type Registry struct {
	Log *slog.Logger

	mu    sync.Mutex
	sites map[string]*yamux.Session
}

func (g *Registry) set(site string, s *yamux.Session) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sites == nil {
		g.sites = map[string]*yamux.Session{}
	}
	if old := g.sites[site]; old != nil && old != s {
		_ = old.Close() // a reconnecting agent replaces its old tunnel
	}
	g.sites[site] = s
}

func (g *Registry) drop(site string, s *yamux.Session) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sites[site] == s {
		delete(g.sites, site)
	}
}

// ConnectedSites lists the sites whose agent has a live tunnel.
func (g *Registry) ConnectedSites() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for site, s := range g.sites {
		if !s.IsClosed() {
			out = append(out, site)
		}
	}
	return out
}

// Connected reports whether a site's agent has a live tunnel.
func (g *Registry) Connected(site string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.sites[site]
	return s != nil && !s.IsClosed()
}

// Dial opens a stream to a route at a site.
func (g *Registry) Dial(ctx context.Context, site, route string) (net.Conn, error) {
	g.mu.Lock()
	s := g.sites[site]
	g.mu.Unlock()
	if s == nil || s.IsClosed() {
		streams.WithLabelValues(site, "no_tunnel").Inc()
		return nil, ErrNoTunnel
	}
	c, err := s.OpenStream()
	if err != nil {
		streams.WithLabelValues(site, "no_tunnel").Inc()
		return nil, fmt.Errorf("%w: %v", ErrNoTunnel, err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	} else {
		_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	}
	if _, err := fmt.Fprintf(c, "route %s\n", route); err != nil {
		c.Close()
		streams.WithLabelValues(site, "error").Inc()
		return nil, err
	}
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	if err != nil {
		c.Close()
		streams.WithLabelValues(site, "error").Inc()
		return nil, err
	}
	if line = strings.TrimSpace(line); line != "ok" {
		c.Close()
		streams.WithLabelValues(site, "refused").Inc()
		return nil, errors.New(strings.TrimPrefix(line, "err "))
	}
	_ = c.SetDeadline(time.Time{})
	streams.WithLabelValues(site, "ok").Inc()
	streamsOpen.Inc()
	return &bufConn{Conn: c, r: br}, nil
}

// bufConn reads what the handshake's buffered reader already holds first.
type bufConn struct {
	net.Conn
	r      *bufio.Reader
	closed sync.Once
}

func (b *bufConn) Read(p []byte) (int, error) { return b.r.Read(p) }

func (b *bufConn) Close() error {
	b.closed.Do(streamsOpen.Dec)
	return b.Conn.Close()
}

// SiteAuth authenticates the agent of one site (enrollment.AgentAPI.SiteFromProof).
type SiteAuth func(w http.ResponseWriter, r *http.Request, site string) bool

// AgentHandler serves openTunnel on the agent listener.
type AgentHandler struct {
	Reg  *Registry
	Auth SiteAuth
}

func (h *AgentHandler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+api.BasePath+"/sites/{site}/tunnel", h.open)
}

func (h *AgentHandler) open(w http.ResponseWriter, r *http.Request) {
	site := r.PathValue("site")
	if !h.Auth(w, r, site) {
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{})
	if err != nil {
		return
	}
	ws.SetReadLimit(-1)
	// The tunnel outlives this request's context; it ends when the agent goes.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = nil
	cfg.Logger = nil
	cfg.EnableKeepAlive = true
	cfg.KeepAliveInterval = 20 * time.Second
	sess, err := yamux.Client(conn, quietConfig(cfg))
	if err != nil {
		_ = ws.Close(websocket.StatusInternalError, "yamux")
		return
	}
	h.Reg.set(site, sess)
	connections.WithLabelValues(site).Inc()
	if h.Reg.Log != nil {
		h.Reg.Log.Info("tunnel connected", "site", site)
	}
	<-sess.CloseChan()
	h.Reg.drop(site, sess)
	if h.Reg.Log != nil {
		h.Reg.Log.Info("tunnel closed", "site", site)
	}
}

// quietConfig keeps yamux from logging to stderr.
func quietConfig(c *yamux.Config) *yamux.Config {
	c.LogOutput = discard{}
	return c
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
