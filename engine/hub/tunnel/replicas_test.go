// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/Gin-G/public-pool/engine/hub/store"
	"github.com/Gin-G/public-pool/engine/hub/store/storetest"
)

const testRoute = "aaaaaaaaaaaaaaaa"

// replica starts one hub replica on the shared database.
func replica(t *testing.T, st *store.Store) *Registry {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := NewReplica(st, l.Addr().String(), log)
	if err != nil {
		t.Fatal(err)
	}
	reg := &Registry{Log: log, Replica: rep}
	srv := rep.Server("", reg)
	go func() { _ = srv.ServeTLS(l, "", "") }()
	t.Cleanup(func() { srv.Close() })
	if err := rep.beat(context.Background(), reg); err != nil {
		t.Fatal(err)
	}
	return reg
}

// agent opens site's tunnel to reg. It says who it is and then echoes; it
// has no session on routes starting with "b".
func agent(t *testing.T, reg *Registry, site, name string) *yamux.Session {
	t.Helper()
	hubSide, siteSide := net.Pipe()
	hub, err := yamux.Client(hubSide, quietConfig(yamux.DefaultConfig()))
	if err != nil {
		t.Fatal(err)
	}
	far, err := yamux.Server(siteSide, quietConfig(yamux.DefaultConfig()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close(); far.Close() })
	go func() {
		for {
			c, err := far.AcceptStream()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				if strings.HasPrefix(line, "route b") {
					fmt.Fprint(c, "err no such session\n")
					return
				}
				fmt.Fprintf(c, "ok\nhello from %s\n", name)
				_, _ = io.Copy(c, br)
			}()
		}
	}()
	if _, err := reg.attach(context.Background(), site, hub); err != nil {
		t.Fatal(err)
	}
	return hub
}

func talk(t *testing.T, reg *Registry, site string) string {
	t.Helper()
	c, err := reg.Dial(context.Background(), site, testRoute)
	if err != nil {
		t.Fatalf("dial %s: %v", site, err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(c)
	hello, err := br.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", 300_000) + "\n"
	go func() { _, _ = io.WriteString(c, big) }()
	if back, err := br.ReadString('\n'); err != nil || back != big {
		t.Fatalf("echo: %d bytes, %v", len(back), err)
	}
	return strings.TrimSpace(hello)
}

func TestReplicasShareTunnels(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	a, b := replica(t, st), replica(t, st)
	first := agent(t, a, "alpha", "one")

	// Either replica reaches the site; only one holds its tunnel.
	for name, reg := range map[string]*Registry{"holder": a, "other": b} {
		if got := talk(t, reg, "alpha"); got != "hello from one" {
			t.Fatalf("%s: %q", name, got)
		}
		if sites, err := reg.Reachable(ctx); err != nil || !slices.Contains(sites, "alpha") {
			t.Fatalf("%s: reachable %v %v", name, sites, err)
		}
	}
	if len(b.ConnectedSites()) != 0 {
		t.Fatal("the other replica claims a tunnel it doesn't hold")
	}
	// The site's refusal comes through as it is; an unknown site is no tunnel.
	if _, err := b.Dial(ctx, "alpha", "bbbbbbbbbbbbbbbb"); err == nil || err.Error() != "no such session" {
		t.Fatalf("refusal: %v", err)
	}
	if _, err := b.Dial(ctx, "beta", testRoute); !errors.Is(err, ErrNoTunnel) {
		t.Fatalf("unknown site: %v", err)
	}

	// The agent reconnects, to the other replica: that one wins, and the
	// first lets its dead tunnel go.
	second := agent(t, b, "alpha", "two")
	if got := talk(t, b, "alpha"); got != "hello from two" {
		t.Fatalf("after a reconnect: %q", got)
	}
	if err := a.Replica.beat(ctx, a); err != nil {
		t.Fatal(err)
	}
	if !first.IsClosed() || second.IsClosed() {
		t.Fatal("the older tunnel should have closed, and only that one")
	}
	if got := talk(t, a, "alpha"); got != "hello from two" {
		t.Fatalf("the first replica after losing the tunnel: %q", got)
	}

	// A replica that went silent holds nothing, and takes its claim back if
	// it was only slow.
	if _, err := st.Pool.Exec(ctx, "UPDATE engine.hub_replicas SET seen_at = now() - interval '1 minute' WHERE id = $1", b.Replica.id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Dial(ctx, "alpha", testRoute); !errors.Is(err, ErrNoTunnel) {
		t.Fatalf("a silent replica: %v", err)
	}
	if _, err := st.Pool.Exec(ctx, "DELETE FROM engine.hub_replicas WHERE id = $1", b.Replica.id); err != nil {
		t.Fatal(err)
	}
	if err := b.Replica.beat(ctx, b); err != nil {
		t.Fatal(err)
	}
	if got := talk(t, a, "alpha"); got != "hello from two" {
		t.Fatalf("after the replica came back: %q", got)
	}

	// A tunnel that closes just as it is claimed again leaves no claim behind.
	third := agent(t, a, "gamma", "three")
	h := a.all()[0]
	third.Close()
	a.sites["gamma"] = h
	if err := a.Replica.release(ctx, "gamma", h.generation); err != nil {
		t.Fatal(err)
	}
	if err := a.Replica.reclaim(ctx, h); err != nil {
		t.Fatal(err)
	}
	if sites, err := b.Reachable(ctx); err != nil || slices.Contains(sites, "gamma") {
		t.Fatalf("a closed tunnel is still claimed: %v %v", sites, err)
	}

	// A stopping replica closes its tunnels and takes no more.
	if err := b.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if !second.IsClosed() || !b.isDraining() {
		t.Fatal("drain left a tunnel open")
	}
	if sites, err := a.Reachable(ctx); err != nil || len(sites) != 0 {
		t.Fatalf("reachable after a drain: %v %v", sites, err)
	}
}

// The peer listener opens sessions without their login, so only a live
// replica may use it, and a replica talks only to the one it looked up.
func TestPeerListenerRefusesOthers(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	a, b := replica(t, st), replica(t, st)
	agent(t, a, "alpha", "one")

	stranger, err := NewReplica(st, "127.0.0.1:1", a.Log) // never announced
	if err != nil {
		t.Fatal(err)
	}
	try := func(certs ...tls.Certificate) error {
		c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, Certificates: certs}}}
		req, _ := http.NewRequest("GET", "https://"+a.Replica.address+"/v1/sites/alpha/routes/"+testRoute, nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", peerProtocol)
		resp, err := c.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if err := try(); err == nil {
		t.Fatal("no certificate, and it answered")
	}
	if err := try(stranger.cert); err == nil {
		t.Fatal("a stranger's certificate, and it answered")
	}
	if err := try(b.Replica.cert); err != nil {
		t.Fatalf("a real replica: %v", err)
	}
	if _, err := st.Pool.Exec(ctx, "DELETE FROM engine.hub_replicas WHERE id = $1", b.Replica.id); err != nil {
		t.Fatal(err)
	}
	if err := try(b.Replica.cert); err == nil {
		t.Fatal("a replica that is gone, and it answered")
	}

	// Something else now answers at the holder's address (its IP was reused).
	if _, err := st.Pool.Exec(ctx, "UPDATE engine.hub_replicas SET cert_sha256 = '\\x00' WHERE id = $1", a.Replica.id); err != nil {
		t.Fatal(err)
	}
	if err := b.Replica.announce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Dial(ctx, "alpha", testRoute); !errors.Is(err, ErrNoTunnel) {
		t.Fatalf("an impostor at the holder's address: %v", err)
	}
}
