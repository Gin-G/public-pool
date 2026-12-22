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

	"github.com/Gin-G/public-pool/engine/api"
)

// ErrNoTunnel: the site's agent isn't connected.
var ErrNoTunnel = errors.New("the site isn't connected")

// Registry holds the tunnels open to this hub process.
type Registry struct {
	Log *slog.Logger
	// Replica, if set, reaches tunnels that other hub replicas hold (ADR-0038).
	Replica *Replica

	mu       sync.Mutex
	sites    map[string]held
	draining bool
}

// held is one site's tunnel. generation orders a site's tunnels across
// replicas (0 without a Replica).
type held struct {
	*yamux.Session
	site       string
	generation int64
}

// attach makes sess the site's tunnel, here and for the other replicas.
func (g *Registry) attach(ctx context.Context, site string, sess *yamux.Session) (held, error) {
	h := held{Session: sess, site: site}
	if g.Replica != nil {
		ctx, cancel := context.WithTimeout(ctx, streamTimeout)
		defer cancel()
		var err error
		if h.generation, err = g.Replica.claim(ctx, site); err != nil {
			return h, err
		}
	}
	g.set(h)
	return h, nil
}

func (g *Registry) set(h held) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sites == nil {
		g.sites = map[string]held{}
	}
	if old, ok := g.sites[h.site]; ok && old.Session != h.Session {
		if old.generation > h.generation {
			_ = h.Close() // two opened at once, and this is the older one
			return
		}
		_ = old.Close() // a reconnecting agent replaces its old tunnel
	}
	g.sites[h.site] = h
	if g.draining {
		_ = h.Close()
	}
}

func (g *Registry) drop(h held) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sites[h.site].Session == h.Session {
		delete(g.sites, h.site)
	}
}

// all lists the live tunnels.
func (g *Registry) all() []held {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []held
	for _, h := range g.sites {
		if !h.IsClosed() {
			out = append(out, h)
		}
	}
	return out
}

// ConnectedSites lists the sites whose agent has a live tunnel to this
// replica.
func (g *Registry) ConnectedSites() []string {
	var out []string
	for _, h := range g.all() {
		out = append(out, h.site)
	}
	return out
}

// Reachable lists the sites a session can be opened at: those with a live
// tunnel to this replica or, with a Replica, to any.
func (g *Registry) Reachable(ctx context.Context) ([]string, error) {
	out := g.ConnectedSites()
	if g.Replica == nil {
		return out, nil
	}
	more, err := g.Replica.connected(ctx)
	return append(out, more...), err
}

// Drain closes every tunnel and refuses new ones, so that agents reconnect
// to another replica while this one stops.
func (g *Registry) Drain(ctx context.Context) error {
	g.mu.Lock()
	g.draining = true
	g.mu.Unlock()
	for _, h := range g.all() {
		_ = h.Close()
	}
	if g.Replica == nil {
		return nil
	}
	return g.Replica.leave(ctx)
}

func (g *Registry) isDraining() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.draining
}

// Dial opens a stream to a route at a site, through this replica's tunnel
// or else the replica that holds it.
func (g *Registry) Dial(ctx context.Context, site, route string) (net.Conn, error) {
	c, err := g.dialLocal(ctx, site, route)
	if g.Replica == nil || !errors.Is(err, ErrNoTunnel) {
		return c, err
	}
	c, err = g.Replica.dial(ctx, site, route)
	switch {
	case err == nil:
		forwarded.WithLabelValues(site, "ok").Inc()
	case errors.Is(err, ErrNoTunnel):
		forwarded.WithLabelValues(site, "no_tunnel").Inc()
	default:
		forwarded.WithLabelValues(site, "error").Inc()
	}
	return c, err
}

// dialLocal opens a stream through a tunnel this replica holds.
func (g *Registry) dialLocal(ctx context.Context, site, route string) (net.Conn, error) {
	g.mu.Lock()
	h, ok := g.sites[site]
	g.mu.Unlock()
	if !ok || h.IsClosed() {
		if g.Replica == nil {
			streams.WithLabelValues(site, "no_tunnel").Inc()
		}
		return nil, ErrNoTunnel
	}
	c, err := h.OpenStream()
	if err != nil {
		streams.WithLabelValues(site, "no_tunnel").Inc()
		return nil, fmt.Errorf("%w: %v", ErrNoTunnel, err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	} else {
		_ = c.SetDeadline(time.Now().Add(streamTimeout))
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
	return &bufConn{Conn: c, r: br, onClose: streamsOpen.Dec}, nil
}

// bufConn reads what the handshake's buffered reader already holds first.
type bufConn struct {
	net.Conn
	r       *bufio.Reader
	closed  sync.Once
	onClose func()
}

func (b *bufConn) Read(p []byte) (int, error) { return b.r.Read(p) }

func (b *bufConn) Close() error {
	if b.onClose != nil {
		b.closed.Do(b.onClose)
	}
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
	if h.Reg.isDraining() {
		http.Error(w, "this hub replica is stopping: connect again", http.StatusServiceUnavailable)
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
	t, err := h.Reg.attach(ctx, site, sess)
	if err != nil {
		h.Reg.Log.Warn("claiming a site's tunnel", "site", site, "err", err)
		_ = sess.Close() // the agent tries again
		return
	}
	connections.WithLabelValues(site).Inc()
	if h.Reg.Log != nil {
		h.Reg.Log.Info("tunnel connected", "site", site)
	}
	<-sess.CloseChan()
	h.Reg.drop(t)
	if rep := h.Reg.Replica; rep != nil {
		rctx, stop := context.WithTimeout(ctx, streamTimeout)
		if err := rep.release(rctx, site, t.generation); err != nil {
			h.Reg.Log.Warn("giving up a site's tunnel", "site", site, "err", err)
		}
		stop()
	}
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
