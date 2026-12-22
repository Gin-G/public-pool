// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package tunnel

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Gin-G/public-pool/engine/api"
	"github.com/Gin-G/public-pool/engine/hub/store"
	"github.com/Gin-G/public-pool/engine/hub/workorders"
)

// Several hub replicas (ADR-0038). A site's agent keeps one tunnel, to one
// replica. The database says which one holds it; the others open their
// streams through that replica's peer listener.
//
// Whoever can use a peer listener reaches any session without its login, so
// it takes mutual TLS. Each replica makes a key and a certificate when it
// starts, keeps the key in memory only, and publishes the certificate's
// fingerprint in the database. Both sides accept only the fingerprint of a
// replica that is alive: there is no secret to store, send or rotate.

var (
	// replicaBeat is how often a replica says it is alive.
	replicaBeat = 10 * time.Second
	// replicaGone: a replica silent for this long holds no tunnels.
	replicaGone = 30 * time.Second
)

const (
	peerProtocol    = "public-pool-stream"
	peerDialTimeout = 3 * time.Second
	streamTimeout   = 15 * time.Second
)

// Replica is this hub process among the pool's replicas.
type Replica struct {
	store   *store.Store
	log     *slog.Logger
	id      string
	address string
	cert    tls.Certificate
	print   []byte
}

// NewReplica makes this process's identity. address is where the other
// replicas reach its peer listener (its pod IP and port).
func NewReplica(st *store.Store, address string, log *slog.Logger) (*Replica, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "public-pool-hub"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(der)
	return &Replica{store: st, log: log, id: hex.EncodeToString(sum[:8]), address: address, print: sum[:],
		cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}}, nil
}

// Run announces this replica and keeps its claims to reg's tunnels current
// until ctx ends.
func (p *Replica) Run(ctx context.Context, reg *Registry) {
	t := time.NewTicker(replicaBeat)
	defer t.Stop()
	for {
		if err := p.beat(ctx, reg); err != nil && ctx.Err() == nil {
			p.log.Warn("announcing this hub replica", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// announce writes this replica's row; a claim needs it.
func (p *Replica) announce(ctx context.Context) error {
	_, err := p.store.Pool.Exec(ctx, `INSERT INTO engine.hub_replicas (id, address, cert_sha256, seen_at)
		VALUES ($1, $2, $3, now()) ON CONFLICT (id) DO UPDATE SET seen_at = now()`, p.id, p.address, p.print)
	return err
}

func (p *Replica) beat(ctx context.Context, reg *Registry) error {
	ctx, cancel := context.WithTimeout(ctx, replicaBeat)
	defer cancel()
	if err := p.announce(ctx); err != nil {
		return err
	}
	for _, h := range reg.all() {
		if err := p.reclaim(ctx, h); err != nil {
			return err
		}
	}
	_, err := p.store.Pool.Exec(ctx, "DELETE FROM engine.hub_replicas WHERE seen_at < now() - $1::interval", 10*replicaGone)
	return err
}

// reclaim repeats this replica's claim to a tunnel it holds, in case it was
// taken for gone. If the site has opened a later tunnel, to any replica, this
// one is over.
func (p *Replica) reclaim(ctx context.Context, h held) error {
	tag, err := p.store.Pool.Exec(ctx, `INSERT INTO engine.site_tunnels AS t (site_name, replica_id, generation)
		VALUES ($1, $2, $3) ON CONFLICT (site_name) DO UPDATE SET replica_id = EXCLUDED.replica_id, generation = EXCLUDED.generation
		WHERE t.generation <= EXCLUDED.generation`, h.site, p.id, h.generation)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		_ = h.Close()
	} else if h.IsClosed() {
		// It closed while this claimed it again.
		return p.release(ctx, h.site, h.generation)
	}
	return nil
}

// claim records that this replica holds site's newest tunnel.
func (p *Replica) claim(ctx context.Context, site string) (generation int64, err error) {
	if err := p.announce(ctx); err != nil {
		return 0, err
	}
	err = p.store.Pool.QueryRow(ctx, `INSERT INTO engine.site_tunnels AS t (site_name, replica_id, generation)
		VALUES ($1, $2, nextval('engine.tunnel_generation'))
		ON CONFLICT (site_name) DO UPDATE SET replica_id = EXCLUDED.replica_id, generation = EXCLUDED.generation
		WHERE t.generation < EXCLUDED.generation RETURNING generation`, site, p.id).Scan(&generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errors.New("the site has opened a later tunnel")
	}
	return generation, err
}

// release gives up a claim, unless a later tunnel has taken it over.
func (p *Replica) release(ctx context.Context, site string, generation int64) error {
	_, err := p.store.Pool.Exec(ctx, "DELETE FROM engine.site_tunnels WHERE site_name = $1 AND generation = $2", site, generation)
	return err
}

// leave removes this replica and every claim it still has.
func (p *Replica) leave(ctx context.Context) error {
	_, err := p.store.Pool.Exec(ctx, "DELETE FROM engine.hub_replicas WHERE id = $1", p.id)
	return err
}

// connected lists the sites with a tunnel to any live replica.
func (p *Replica) connected(ctx context.Context) ([]string, error) {
	rows, err := p.store.Pool.Query(ctx, `SELECT t.site_name FROM engine.site_tunnels t
		JOIN engine.hub_replicas r ON r.id = t.replica_id WHERE r.seen_at > now() - $1::interval`, replicaGone)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// dial opens a stream through the replica that holds site's tunnel.
func (p *Replica) dial(ctx context.Context, site, route string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, streamTimeout)
	defer cancel()
	var address string
	var print []byte
	err := p.store.Pool.QueryRow(ctx, `SELECT r.address, r.cert_sha256 FROM engine.site_tunnels t
		JOIN engine.hub_replicas r ON r.id = t.replica_id
		WHERE t.site_name = $1 AND r.id <> $2 AND r.seen_at > now() - $3::interval`, site, p.id, replicaGone).Scan(&address, &print)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoTunnel
	}
	if err != nil {
		return nil, err
	}
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: peerDialTimeout}, Config: &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{p.cert},
		// The certificate is its own proof: it must be the one that replica
		// published, whatever names or issuer it carries.
		InsecureSkipVerify: true, //nolint:gosec
		VerifyConnection: func(cs tls.ConnectionState) error {
			if !bytes.Equal(fingerprint(cs), print) {
				return errors.New("not the hub replica that holds this tunnel")
			}
			return nil
		}}}
	c, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		// Gone without saying so: its sites are reconnecting elsewhere.
		return nil, fmt.Errorf("%w: hub replica %s: %v", ErrNoTunnel, address, err)
	}
	deadline, _ := ctx.Deadline()
	_ = c.SetDeadline(deadline)
	br := bufio.NewReader(c)
	resp, err := func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+address+"/v1/sites/"+site+"/routes/"+route, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", peerProtocol)
		if err := req.Write(c); err != nil {
			return nil, err
		}
		return http.ReadResponse(br, req)
	}()
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("hub replica %s: %w", address, err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		c.Close()
		if resp.StatusCode == http.StatusServiceUnavailable {
			return nil, ErrNoTunnel
		}
		return nil, errors.New(strings.TrimSpace(string(msg)))
	}
	_ = c.SetDeadline(time.Time{})
	return &bufConn{Conn: c, r: br}, nil
}

func fingerprint(cs tls.ConnectionState) []byte {
	if len(cs.PeerCertificates) == 0 {
		return nil
	}
	sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
	return sum[:]
}

// Server is the peer listener. It only ever uses this replica's own
// tunnels, so a stream is never passed on twice.
func (p *Replica) Server(addr string, reg *Registry) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/sites/{site}/routes/{route}", func(w http.ResponseWriter, r *http.Request) { p.serve(w, r, reg) })
	return &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 16 << 10,
		ErrorLog: slog.NewLogLogger(p.log.Handler(), slog.LevelDebug),
		TLSConfig: &tls.Config{
			MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{p.cert}, NextProtos: []string{"http/1.1"},
			ClientAuth: tls.RequireAnyClientCert, SessionTicketsDisabled: true,
			VerifyConnection: p.checkPeer,
		},
		// HTTP/1.1 only: a stream takes the connection over.
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){}}
}

// checkPeer accepts only another live replica's certificate.
func (p *Replica) checkPeer(cs tls.ConnectionState) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var ok bool
	if err := p.store.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM engine.hub_replicas
		WHERE cert_sha256 = $1 AND seen_at > now() - $2::interval)`, fingerprint(cs), replicaGone).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return errors.New("not a hub replica")
	}
	return nil
}

func (p *Replica) serve(w http.ResponseWriter, r *http.Request, reg *Registry) {
	site, route := r.PathValue("site"), r.PathValue("route")
	if r.Header.Get("Upgrade") != peerProtocol || !api.ValidSiteName(site) || !workorders.ValidRouteID(route) {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s, err := reg.dialLocal(r.Context(), site, route)
	if errors.Is(err, ErrNoTunnel) {
		http.Error(w, "no tunnel", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer s.Close()
	c, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "can't take the connection over", http.StatusInternalServerError)
		return
	}
	defer c.Close()
	_ = c.SetDeadline(time.Time{})
	if _, err := io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: "+peerProtocol+"\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(s, rw); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, s); done <- struct{}{} }()
	<-done // either side closing ends the stream
}
