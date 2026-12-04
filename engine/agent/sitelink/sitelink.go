// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package sitelink is what a joined agent does with its hub (ADR-0016):
// publish its offer every minute (also its heartbeat), pull and carry out work
// orders, and keep the tunnel the hub uses to reach sessions.
//
// What an offer contains and what an order means is supplied by a Workloads
// implementation (the product's session backend); this package only moves
// them. Every call is DPoP-signed with the site key, which lives in OpenBao
// and rotates there; the link registers each new version with the hub
// (ADR-0023 §4). Every order is verified (orderauth) before it is handled:
// unsigned or unauthenticated orders are dropped.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package sitelink

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"github.com/Gin-G/public-pool-src/engine/agent/enroll"
	"github.com/Gin-G/public-pool-src/engine/agent/orderauth"
	"github.com/Gin-G/public-pool-src/engine/api"
	"github.com/Gin-G/public-pool-src/engine/keys"
	"github.com/Gin-G/public-pool-src/engine/metrics"
	"github.com/Gin-G/public-pool-src/engine/orderjws"
	"github.com/Gin-G/public-pool-src/engine/proof"
)

// Workloads is the site's side of work orders, provided by the product.
type Workloads interface {
	// Offer is the site's offer (JSON). It must include "phase" (the
	// preflight phase: Ready, Degraded, NotReady).
	Offer(ctx context.Context) (json.RawMessage, error)
	// Handle carries out one order and returns its status. It may take a
	// while (e.g. waiting for a pod to start).
	Handle(ctx context.Context, o api.WorkOrder) api.WorkOrderStatus
	// Resolve gives the in-cluster address ("host:port") behind a route.
	Resolve(ctx context.Context, route string) (string, error)
	// Activity: the browser sent something to route through the tunnel.
	Activity(route string)
	// Reap ends sessions past their idle timeout and finds those that ended
	// on their own, for the link to report (ADR-0033).
	Reap(ctx context.Context) ([]api.EndedSession, error)
}

// Credential is where the link keeps its registered key version and the hub
// keys it trusts (enroll.Credential, in the credential Secret).
type Credential interface {
	Key(ctx context.Context) (keys.Key, error)
	SetKey(ctx context.Context, k keys.Key) error
	HubKeys(ctx context.Context) ([]keys.Key, error)
	SetHubKeys(ctx context.Context, ks []keys.Key) error
	// PendingHubKeys are endorsed hub keys still in their announcement
	// window (ADR-0031), with when this site first saw each.
	PendingHubKeys(ctx context.Context) ([]orderjws.Pending, error)
	SetPendingHubKeys(ctx context.Context, ps []orderjws.Pending) error
}

type Link struct {
	HubURL string // the agent listener, e.g. https://pool-agents.example.org
	Site   string
	// Signer holds the site key (OpenBao Transit); Cred says which version
	// the hub has registered.
	Signer keys.Signer
	Cred   Credential
	// Verify checks every order before it runs (required).
	Verify *orderauth.Verifier
	HTTP   *http.Client
	Work   Workloads
	Log    *slog.Logger

	OfferEvery time.Duration // default 60s
	PullEvery  time.Duration // default 5s
	TrustEvery time.Duration // default 5m: refresh the hub's keys
	// AnnounceWindow: how long a newly endorsed hub key waits, from when
	// this site first sees it, before orders signed by it are accepted
	// (default orderjws.AnnounceWindow, ADR-0031).
	AnnounceWindow time.Duration

	mu       sync.Mutex
	inFlight map[string]bool
	key      keys.Key
	trusted  []keys.Key
	pending  []orderjws.Pending
	trustAt  time.Time
}

// Run runs the offer, work-order, and tunnel loops until ctx ends.
func (l *Link) Run(ctx context.Context) error {
	if l.OfferEvery == 0 {
		l.OfferEvery = time.Minute
	}
	if l.PullEvery == 0 {
		l.PullEvery = 5 * time.Second
	}
	if l.TrustEvery == 0 {
		l.TrustEvery = 5 * time.Minute
	}
	if l.AnnounceWindow == 0 {
		l.AnnounceWindow = orderjws.AnnounceWindow
	}
	if l.Verify == nil || l.Signer == nil || l.Cred == nil {
		return errors.New("sitelink: a signer, a credential and an order verifier are required")
	}
	k, err := l.Cred.Key(ctx)
	if err != nil {
		return fmt.Errorf("the site key: %w", err)
	}
	t, err := l.Cred.HubKeys(ctx)
	if err != nil {
		return err
	}
	p, err := l.Cred.PendingHubKeys(ctx)
	if err != nil {
		return err
	}
	l.mu.Lock()
	l.key, l.trusted, l.pending = k, t, p
	l.mu.Unlock()
	l.refreshTrust(ctx)
	var wg sync.WaitGroup
	for _, loop := range []func(context.Context){l.offers, l.orders, l.tunnel, l.reap} {
		wg.Add(1)
		go func() { defer wg.Done(); loop(ctx) }()
	}
	wg.Wait()
	return nil
}

// currentKey is the registered key version used to sign calls.
func (l *Link) currentKey() keys.Key {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.key
}

// maybeRotate registers OpenBao's newest key version with the hub when it
// has moved on from the registered one (automatic rotation).
func (l *Link) maybeRotate(ctx context.Context) {
	next, err := l.Signer.Current(ctx)
	if err != nil {
		l.Log.Warn("reading the site key from OpenBao", "err", err)
		return
	}
	cur := l.currentKey()
	if next.Kid == cur.Kid {
		return
	}
	if err := enroll.RotateAt(ctx, l.HTTP, l.HubURL, l.Site, l.Signer, cur, l.Signer, next, time.Now()); err != nil {
		l.Log.Warn("registering the rotated site key with the hub; will retry", "err", err)
		return
	}
	if err := l.Cred.SetKey(ctx, next); err != nil {
		l.Log.Error("the hub has the new site key, but saving it failed", "err", err)
	}
	l.mu.Lock()
	l.key = next
	l.mu.Unlock()
	keyRotations.Inc()
	l.Log.Info("site key rotated", "fingerprint", next.Kid)
}

// refreshTrust fetches the hub's key set and moves this site's trust
// forward (ADR-0023 §3, ADR-0031): keys its trusted keys endorse wait out
// the announcement window, from when this site first saw them, before
// orders signed by them are accepted; one the hub stops publishing in that
// time is dropped. With nothing pinned it trusts nothing: it never takes the
// hub's word for its own keys (ADR-0027 §5). Such a site (joined before
// orders were signed) must join again.
func (l *Link) refreshTrust(ctx context.Context) {
	var set orderjws.KeySet
	status, err := l.call(ctx, "hub_keys", http.MethodGet, "/sites/"+l.Site+"/hub-keys", nil, &set)
	if err != nil || status != http.StatusOK {
		l.Log.Warn("fetching the hub's signing keys", "status", status, "err", err)
		return
	}
	l.mu.Lock()
	pinned, pending := l.trusted, l.pending
	l.mu.Unlock()
	if len(pinned) == 0 {
		l.Log.Error("no hub signing keys are pinned for this site (it joined before orders were signed), so it accepts no work orders: uninstall and join again")
		return
	}
	now := time.Now()
	next, nextPending, announced := orderjws.Advance(pinned, pending, set, now, l.AnnounceWindow)
	for _, a := range announced {
		l.Log.Warn("the hub announced a new signing key; this site accepts orders signed by it only from the time shown. "+
			"If your pool's operators didn't rotate the hub's key, the hub may be compromised: tell them, and they withdraw it by no longer publishing it (ADR-0031)",
			"kid", a.Key.Kid, "trustedFrom", a.TrustedFrom(l.AnnounceWindow).UTC().Format(time.RFC3339))
	}
	if !sameKids(pinned, next) {
		if err := l.Cred.SetHubKeys(ctx, next); err != nil {
			l.Log.Warn("saving the hub's signing keys", "err", err)
		}
		l.Log.Info("hub signing keys updated", "trusted", len(next))
	}
	if !samePending(pending, nextPending) {
		if err := l.Cred.SetPendingHubKeys(ctx, nextPending); err != nil {
			l.Log.Warn("saving the hub's announced keys", "err", err)
		}
		if len(nextPending) < len(pending) && len(announced) == 0 && len(next) == len(pinned) {
			l.Log.Warn("the hub withdrew an announced signing key before this site trusted it")
		}
	}
	hubKeysPending.Set(float64(len(nextPending)))
	l.mu.Lock()
	l.trusted, l.pending, l.trustAt = next, nextPending, now
	l.mu.Unlock()
}

func samePending(a, b []orderjws.Pending) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Key.Kid != b[i].Key.Kid || !a[i].Since.Equal(b[i].Since) {
			return false
		}
	}
	return true
}

func (l *Link) hubKeysReport() api.HubKeyTrust {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := api.HubKeyTrust{Trusted: []string{}, Pending: []api.PendingHubKey{}}
	for _, k := range l.trusted {
		r.Trusted = append(r.Trusted, k.Kid)
	}
	for _, p := range l.pending {
		r.Pending = append(r.Pending, api.PendingHubKey{Kid: p.Key.Kid, Since: p.Since.UTC(), TrustedFrom: p.TrustedFrom(l.AnnounceWindow).UTC()})
	}
	return r
}

// withHubKeys adds the site's hub-key report to its offer.
func withHubKeys(offer json.RawMessage, r api.HubKeyTrust) json.RawMessage {
	var o map[string]any
	if json.Unmarshal(offer, &o) != nil || o == nil {
		return offer
	}
	o["hubKeys"] = r
	b, err := json.Marshal(o)
	if err != nil {
		return offer
	}
	return b
}

func (l *Link) trust() []keys.Key {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.trusted
}

func sameKids(a, b []keys.Key) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Kid != b[i].Kid {
			return false
		}
	}
	return true
}

// verify checks an order, refreshing the hub's keys once if it's signed by
// one this site doesn't know yet.
func (l *Link) verify(ctx context.Context, o api.WorkOrder) (api.WorkOrder, error) {
	v, err := l.Verify.Verify(ctx, o, l.trust())
	if errors.Is(err, orderauth.ErrUnknownKey) {
		l.refreshTrust(ctx)
		v, err = l.Verify.Verify(ctx, o, l.trust())
	}
	if errors.Is(err, orderauth.ErrUnknownKey) {
		l.mu.Lock()
		pending := l.pending
		l.mu.Unlock()
		for _, p := range pending {
			if _, _, _, perr := keys.VerifyJWS(o.Signed, []keys.Key{p.Key}); perr == nil {
				return v, fmt.Errorf("signed by a hub key announced %s, which this site accepts only from %s (ADR-0031)",
					p.Since.UTC().Format(time.RFC3339), p.TrustedFrom(l.AnnounceWindow).UTC().Format(time.RFC3339))
			}
		}
	}
	return v, err
}

func (l *Link) offers(ctx context.Context) {
	for {
		l.maybeRotate(ctx)
		offer, err := l.Work.Offer(ctx)
		if err == nil {
			offer = withHubKeys(offer, l.hubKeysReport())
		}
		if err != nil {
			l.Log.Warn("building the offer", "err", err)
		} else if status, err := l.call(ctx, "offer", http.MethodPut, "/sites/"+l.Site+"/offer", offer, nil); err != nil || status != http.StatusNoContent {
			l.Log.Warn("publishing the offer", "status", status, "err", err)
		} else {
			offerPublished.SetToCurrentTime()
			observePhase(offer)
		}
		if !sleep(ctx, l.OfferEvery) {
			return
		}
	}
}

func (l *Link) orders(ctx context.Context) {
	for {
		var orders []api.WorkOrder
		status, err := l.call(ctx, "pull", http.MethodPost, "/sites/"+l.Site+"/workorders:pull", nil, &orders)
		if err != nil || status != http.StatusOK {
			l.Log.Warn("pulling work orders", "status", status, "err", err)
		}
		l.mu.Lock()
		stale := time.Since(l.trustAt) > l.TrustEvery
		l.mu.Unlock()
		if stale {
			l.refreshTrust(ctx)
		}
		for _, delivered := range orders {
			if !l.start(delivered.ID) {
				continue
			}
			go func(delivered api.WorkOrder) {
				defer l.done(delivered.ID)
				// Only signed, authenticated orders run; the agent acts on the
				// signed claims, not on what came alongside them.
				o, err := l.verify(ctx, delivered)
				if errors.Is(err, orderauth.ErrReplay) {
					return
				}
				if err != nil {
					ordersRefused.Inc()
					l.Log.Warn("refused a work order", "id", delivered.ID, "err", err)
					st := api.WorkOrderStatus{State: "failed", Reason: "Unverified", Message: "this site refused the order: " + err.Error()}
					if pe := (*orderauth.PolicyError)(nil); errors.As(err, &pe) {
						st.Reason = pe.Reason // the site's policy, not a bad order
					}
					b, _ := json.Marshal(st)
					_, _ = l.call(ctx, "status", http.MethodPost, "/sites/"+l.Site+"/workorders/"+delivered.ID+"/status", b, nil)
					return
				}
				l.Log.Info("work order", "id", o.ID, "type", o.Type)
				typ := orderType(o.Type)
				ordersInFlight.Inc()
				start := time.Now()
				st := l.Work.Handle(ctx, o)
				ordersInFlight.Dec()
				orderResults.WithLabelValues(typ, orderState(st.State)).Inc()
				orderDuration.WithLabelValues(typ, orderState(st.State)).Observe(time.Since(start).Seconds())
				for attempt := 0; attempt < 5; attempt++ {
					b, _ := json.Marshal(st)
					status, err := l.call(ctx, "status", http.MethodPost, "/sites/"+l.Site+"/workorders/"+o.ID+"/status", b, nil)
					if err == nil && status == http.StatusNoContent {
						break
					}
					if err == nil && status == http.StatusConflict {
						// The hub already has it as ended: final, nothing to retry.
						l.Log.Info("work order already ended at the hub", "id", o.ID, "state", st.State)
						break
					}
					l.Log.Warn("reporting work order status", "id", o.ID, "status", status, "err", err)
					if attempt == 4 {
						statusLost.Inc()
					}
					if !sleep(ctx, 5*time.Second) {
						return
					}
				}
			}(delivered)
		}
		if !sleep(ctx, l.PullEvery) {
			return
		}
	}
}

func (l *Link) start(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inFlight == nil {
		l.inFlight = map[string]bool{}
	}
	if l.inFlight[id] {
		return false
	}
	l.inFlight[id] = true
	return true
}

func (l *Link) done(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.inFlight, id)
}

// tunnel keeps one tunnel to the hub, reconnecting with backoff.
func (l *Link) tunnel(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := l.serveTunnel(ctx)
		tunnelUp.Set(0)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		l.Log.Warn("tunnel to the hub closed; reconnecting", "err", err, "in", backoff)
		if !sleep(ctx, backoff) {
			return
		}
		backoff = min(backoff*2, time.Minute)
	}
}

func (l *Link) serveTunnel(ctx context.Context) error {
	target := strings.TrimSuffix(l.HubURL, "/") + api.BasePath + "/sites/" + l.Site + "/tunnel"
	p, err := proof.SignWith(ctx, l.Signer, l.currentKey(), http.MethodGet, target, time.Now())
	if err != nil {
		return err
	}
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	ws, _, err := websocket.Dial(dctx, target, &websocket.DialOptions{
		HTTPClient: l.HTTP, HTTPHeader: http.Header{proof.Header: []string{p}},
	})
	cancel()
	if err != nil {
		tunnelConnects.WithLabelValues("error").Inc()
		return fmt.Errorf("connect: %w", err)
	}
	ws.SetReadLimit(-1)
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	cfg.KeepAliveInterval = 20 * time.Second
	sess, err := yamux.Server(conn, cfg)
	if err != nil {
		conn.Close()
		tunnelConnects.WithLabelValues("error").Inc()
		return err
	}
	defer sess.Close()
	tunnelConnects.WithLabelValues("ok").Inc()
	tunnelUp.Set(1)
	l.Log.Info("tunnel to the hub is up")
	for {
		stream, err := sess.Accept()
		if err != nil {
			return err
		}
		go l.serveStream(ctx, stream)
	}
}

// serveStream reads "route <id>", connects to that session, and pipes bytes.
func (l *Link) serveStream(ctx context.Context, stream net.Conn) {
	defer stream.Close()
	_ = stream.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(stream)
	line, err := br.ReadString('\n')
	if err != nil {
		return
	}
	_ = stream.SetReadDeadline(time.Time{})
	route, ok := strings.CutPrefix(strings.TrimSpace(line), "route ")
	if !ok {
		tunnelStreams.WithLabelValues("bad_request").Inc()
		fmt.Fprint(stream, "err bad request\n")
		return
	}
	addr, err := l.Work.Resolve(ctx, route)
	if err != nil {
		tunnelStreams.WithLabelValues("unknown_route").Inc()
		fmt.Fprintf(stream, "err %s\n", oneLine(err.Error()))
		return
	}
	d := net.Dialer{Timeout: 10 * time.Second}
	up, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		tunnelStreams.WithLabelValues("unreachable").Inc()
		fmt.Fprintf(stream, "err %s\n", oneLine(err.Error()))
		return
	}
	defer up.Close()
	if _, err := io.WriteString(stream, "ok\n"); err != nil {
		return
	}
	tunnelStreams.WithLabelValues("ok").Inc()
	tunnelStreamsOpen.Inc()
	defer tunnelStreamsOpen.Dec()
	done := make(chan struct{}, 2)
	// What the browser sends counts as activity (ADR-0033): marked at most
	// once a second.
	from := &activeReader{r: br, mark: func() { l.Work.Activity(route) }}
	go func() { _, _ = io.Copy(up, from); closeWrite(up); done <- struct{}{} }()
	go func() { _, _ = io.Copy(stream, up); done <- struct{}{} }()
	<-done
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

func oneLine(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "\r", " ") }

// call sends a DPoP-signed request to the agent listener. op names the call
// in metrics (offer, pull, status).
func (l *Link) call(ctx context.Context, op, method, path string, body []byte, out any) (status int, err error) {
	start := time.Now()
	defer func() {
		if ctx.Err() == nil {
			hubRequests.WithLabelValues(op, metrics.Code(status)).Inc()
			hubDuration.WithLabelValues(op).Observe(time.Since(start).Seconds())
		}
	}()
	target := strings.TrimSuffix(l.HubURL, "/") + api.BasePath + path
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	p, err := proof.SignWith(ctx, l.Signer, l.currentKey(), method, target, time.Now())
	if err != nil {
		return 0, err
	}
	req.Header.Set(proof.Header, p)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := l.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// ReapEvery is how often the agent looks for idle and ended sessions.
var ReapEvery = 30 * time.Second

// reap ends idle sessions and reports them, and sessions that ended on
// their own, to the hub (ADR-0033).
func (l *Link) reap(ctx context.Context) {
	for {
		ended, err := l.Work.Reap(ctx)
		if err != nil {
			l.Log.Warn("looking for idle and ended sessions", "err", err)
		}
		for _, e := range ended {
			l.Log.Info("session ended here", "id", e.OrderID, "reason", e.Status.Reason)
			sessionsReaped.WithLabelValues(e.Status.Reason).Inc()
			l.report(ctx, e.OrderID, e.Status)
		}
		if !sleep(ctx, ReapEvery) {
			return
		}
	}
}

// report sends an order's status to the hub, retrying a few times; a 409
// (already ended there) is final.
func (l *Link) report(ctx context.Context, id string, st api.WorkOrderStatus) {
	for attempt := 0; attempt < 5; attempt++ {
		b, _ := json.Marshal(st)
		status, err := l.call(ctx, "status", http.MethodPost, "/sites/"+l.Site+"/workorders/"+id+"/status", b, nil)
		if err == nil && (status == http.StatusNoContent || status == http.StatusConflict) {
			return
		}
		l.Log.Warn("reporting work order status", "id", id, "status", status, "err", err)
		if attempt == 4 {
			statusLost.Inc()
		}
		if !sleep(ctx, 5*time.Second) {
			return
		}
	}
}

// activeReader calls mark when data passes, at most once a second.
type activeReader struct {
	r    io.Reader
	mark func()
	last time.Time
}

func (a *activeReader) Read(b []byte) (int, error) {
	n, err := a.r.Read(b)
	if n > 0 && time.Since(a.last) > time.Second {
		a.last = time.Now()
		a.mark()
	}
	return n, err
}
