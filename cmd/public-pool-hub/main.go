// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Command public-pool-hub serves the engine API (engine/api/openapi.yaml)
// and the pool operator console.
//
// Implemented: invitations, join requests, approval (docs/site-enrollment.md).
// Listeners (ADR-0012):
//
//	public    :8080  operator console (later: product API, portal)
//	agent     :8081  enrollment (later: tokens, work orders, offers, tunnel)
//	internal  :8082  health, readiness and the internal API (the product
//	                 services only); never exposed outside the cluster
//	peers     :8083  the other hub replicas only, over mutual TLS: streams to
//	                 sites whose tunnel this one holds (ADR-0038)
//	metrics   :9090  Prometheus metrics (/metrics, docs/metrics.md), apart
//	                 from the internal API so a NetworkPolicy can let
//	                 Prometheus scrape without reaching it (ADR-0028 §5)
//
// Configuration: the chart-rendered values file (--values) plus secrets read
// from files (PP_DATABASE_URI_FILE, PP_OIDC_CLIENT_ID_FILE,
// PP_OIDC_CLIENT_SECRET_FILE, PP_SMTP_USERNAME_FILE, PP_SMTP_PASSWORD_FILE),
// else from the variables without _FILE (ADR-0028 §6).
//
// Product services (Python/FastAPI) run as a separate component and will call
// the engine as role hub-internal (ADR-0006).
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/prometheus/client_golang/prometheus"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/Gin-G/public-pool/engine/config"
	"github.com/Gin-G/public-pool/engine/httpclient"
	"github.com/Gin-G/public-pool/engine/hub/access"
	"github.com/Gin-G/public-pool/engine/hub/console"
	"github.com/Gin-G/public-pool/engine/hub/dnsrecords"
	"github.com/Gin-G/public-pool/engine/hub/enrollment"
	"github.com/Gin-G/public-pool/engine/hub/hubmetrics"
	"github.com/Gin-G/public-pool/engine/hub/internalapi"
	"github.com/Gin-G/public-pool/engine/hub/limits"
	"github.com/Gin-G/public-pool/engine/hub/mail"
	"github.com/Gin-G/public-pool/engine/hub/maintenance"
	"github.com/Gin-G/public-pool/engine/hub/store"
	"github.com/Gin-G/public-pool/engine/hub/templates"
	"github.com/Gin-G/public-pool/engine/hub/tunnel"
	"github.com/Gin-G/public-pool/engine/hub/workorders"
	"github.com/Gin-G/public-pool/engine/keys"
	"github.com/Gin-G/public-pool/engine/metrics"
	"github.com/Gin-G/public-pool/engine/openbao"
	"github.com/Gin-G/public-pool/engine/proof"
)

// version is set at build time (-ldflags "-X main.version=...").
var version = "dev"

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

func main() {
	if len(os.Args) < 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: public-pool-hub serve [flags]")
		os.Exit(2)
	}
	if err := serve(os.Args[2:]); err != nil {
		slog.Error("hub stopped", "err", err)
		os.Exit(1)
	}
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	var values stringList
	fs.Var(&values, "values", "values file rendered by the chart; repeat to overlay")
	publicAddr := fs.String("public-addr", ":8080", "public listener")
	agentAddr := fs.String("agent-addr", ":8081", "agent listener")
	internalAddr := fs.String("internal-addr", ":8082", "internal listener (health, internal API)")
	peerAddr := fs.String("peer-addr", ":8083", "listener for the other hub replicas; used when POD_IP is set")
	metricsAddr := fs.String("metrics-addr", ":9090", "Prometheus metrics listener")
	trustXFF := fs.Bool("trust-forwarded-for", false, "behind an ingress controller: take the client IP from its X-Forwarded-For entry")
	recoveryFile := fs.String("recovery-public-key", "", "PEM file with the PUBLIC half of the offline recovery key (ADR-0012)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)

	v, err := config.Load(values...)
	if err != nil {
		return err
	}
	ttl, err := time.ParseDuration(v.Engine.Hub.Enrollment.InvitationTTL)
	if err != nil || ttl < time.Minute || ttl > enrollment.MaxInvitationTTL {
		return fmt.Errorf("engine.hub.enrollment.invitationTTL %q: must be a duration between 1m and %s", v.Engine.Hub.Enrollment.InvitationTTL, enrollment.MaxInvitationTTL)
	}
	freshLogin, err := time.ParseDuration(v.Engine.Hub.FreshLogin)
	if err != nil || freshLogin < time.Minute || freshLogin > 8*time.Hour {
		return fmt.Errorf("engine.hub.freshLogin %q: must be a duration between 1m and 8h", v.Engine.Hub.FreshLogin)
	}
	if v.Engine.Hub.SignIn != "invited" && v.Engine.Hub.SignIn != "open" {
		return fmt.Errorf("engine.hub.signIn must be invited or open (got %q)", v.Engine.Hub.SignIn)
	}
	for name, u := range map[string]string{"engine.hub.publicURL": v.Engine.Hub.PublicURL, "runtime.agentURL": v.Runtime.AgentURL, "runtime.oidcIssuer": v.Runtime.OIDCIssuer} {
		if p, err := url.Parse(u); err != nil || p.Scheme != "https" || p.Host == "" {
			return fmt.Errorf("%s must be an https URL (got %q)", name, u)
		}
	}
	var dbURI, clientID, clientSecret, smtpUser, smtpPassword string
	for _, s := range []struct {
		name string
		to   *string
	}{{"PP_DATABASE_URI", &dbURI}, {"PP_OIDC_CLIENT_ID", &clientID}, {"PP_OIDC_CLIENT_SECRET", &clientSecret},
		{"PP_SMTP_USERNAME", &smtpUser}, {"PP_SMTP_PASSWORD", &smtpPassword}} {
		if *s.to, err = secret(s.name); err != nil {
			return err
		}
	}
	if dbURI == "" || clientID == "" || clientSecret == "" {
		return errors.New("the database URI and the OIDC client ID and secret must be set (PP_DATABASE_URI_FILE, PP_OIDC_CLIENT_ID_FILE, PP_OIDC_CLIENT_SECRET_FILE)")
	}
	// Nothing leaves the cluster unencrypted (ADR-0027 §3).
	if err := store.CheckTransport(dbURI, os.Getenv("POD_NAMESPACE"), v.Namespaces.System); err != nil {
		return err
	}
	recoveryFP := ""
	if *recoveryFile != "" {
		if recoveryFP, err = recoveryFingerprint(*recoveryFile); err != nil {
			return err
		}
	}
	httpClient, err := httpclient.New(v.Runtime.CABundleFile)
	if err != nil {
		return err
	}
	// The work-order signing key lives in OpenBao Transit; the hub only asks
	// it to sign (ADR-0023 §4).
	baoHTTP, err := httpclient.New(v.Runtime.OpenBao.CABundleFile)
	if err != nil {
		return err
	}
	signer, err := openbao.New(v.Runtime.OpenBao, baoHTTP)
	if err != nil {
		return fmt.Errorf("OpenBao is required for the work-order signing key (openbao.* values): %w", err)
	}
	var mailer mail.Sender
	if e := v.Engine.Hub.Email; e.Enabled {
		tc, err := httpclient.TLSConfig(v.Runtime.CABundleFile)
		if err != nil {
			return err
		}
		m := &mail.SMTP{Host: e.SMTP.Host, Port: e.SMTP.Port, TLS: e.SMTP.TLS, From: e.From, TLSConfig: tc,
			Username: smtpUser, Password: smtpPassword}
		if err := m.Validate(); err != nil {
			return err
		}
		mailer = m
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Metrics (docs/metrics.md): on their own listener.
	reg := metrics.NewRegistry("hub", version)
	httpMetrics := metrics.NewHTTP(reg, "hub")
	sweepErrors := prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: "public_pool", Subsystem: "hub", Name: "sweep_errors_total",
		Help: "Failed runs of the hub's periodic work: cleanup (expired codes, tokens and sign-ins), applying maintenance windows, and keeping sessions DNS records.",
	})
	reg.MustRegister(sweepErrors)
	reg.MustRegister(store.Collectors()...)
	reg.MustRegister(tunnel.Collectors()...)
	reg.MustRegister(workorders.Collectors()...)

	// The internal listener starts first: liveness passes while the database
	// is still coming up, and readiness reports it.
	var ready atomic.Pointer[store.Store]
	var stopping atomic.Bool
	metricsMux := http.NewServeMux()
	metricsMux.Handle("GET /metrics", metrics.Handler(reg))
	metricsSrv := newServer(*metricsAddr, metricsMux)
	go func() {
		if err := metricsSrv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics listener", "err", err)
		}
	}()
	defer metricsSrv.Close()
	internalMux := http.NewServeMux()
	internalMux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
	internalMux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if stopping.Load() {
			http.Error(w, "stopping", http.StatusServiceUnavailable)
			return
		}
		st := ready.Load()
		if st == nil {
			http.Error(w, "starting: waiting for the database", http.StatusServiceUnavailable)
			return
		}
		if err := st.Pool.Ping(r.Context()); err != nil {
			http.Error(w, "database unreachable", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	internal := newServer(*internalAddr, httpMetrics.Wrap("internal", internalMux, nil))
	errs := make(chan error, 4)
	go func() {
		if err := internal.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			errs <- err
		}
	}()
	defer internal.Close()

	log.Info("connecting to the database")
	octx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	st, err := store.Open(octx, dbURI)
	cancel()
	if err != nil {
		return err
	}
	defer st.Close()
	applied, err := st.Migrate(ctx)
	if err != nil {
		return err
	}
	if len(applied) > 0 {
		log.Info("database migrated", "applied", applied)
	}
	if n, err := st.SeedOperators(ctx, v.Engine.Hub.BootstrapOperators); err != nil {
		return err
	} else if n > 0 {
		log.Info("bootstrap operators added", "count", n)
	}
	// What sites host (ADR-0034): their own templates, and the pool's bans.
	catalog := &templates.Service{Store: st}
	if n, err := st.OperatorCount(ctx); err != nil {
		return err
	} else if n == 0 {
		log.Warn("no pool operators yet: sign in to the console, copy your subject from My sites, set engine.hub.bootstrapOperators, and helm upgrade")
	}

	svc := &enrollment.Service{Store: st, DefaultTTL: ttl, RecoveryKeyFingerprint: recoveryFP,
		VerificationURI: strings.TrimSuffix(v.Engine.Hub.PublicURL, "/") + "/join"}
	if ls := v.Runtime.LocalSite; ls.Name != "" && ls.Dir != "" {
		svc.LocalSite = &enrollment.LocalSite{Name: ls.Name, Dir: ls.Dir}
		log.Info("this hub's own cluster can join with one approval (ADR-0015)", "site", ls.Name)
	}
	octx, cancel = context.WithTimeout(ctx, 2*time.Minute)
	cur, err := waitForKey(octx, signer, log)
	cancel()
	if err != nil {
		return fmt.Errorf("the work-order signing key in OpenBao: %w", err)
	}
	log.Info("work orders are signed with the key in OpenBao", "kid", cur.Kid, "version", cur.Version)
	orders := &workorders.Service{Store: st, LoginIdleTimeout: console.DefaultIdleTimeout, Signer: signer, Issuer: v.Engine.Hub.PublicURL}
	svc.HubKeys = func(ctx context.Context) ([]jose.JSONWebKey, error) {
		ks, err := signer.Keys(ctx)
		if err != nil {
			return nil, err
		}
		var out []jose.JSONWebKey
		for _, k := range ks {
			out = append(out, k.JWK())
		}
		return out, nil
	}
	var hosts tunnel.Hosts
	if p := v.Runtime.SessionHost; p != "" {
		if hosts, err = tunnel.ParseHosts(p); err != nil {
			return err
		}
		// No site's sessions host may be one of the hub's own (ADR-0029).
		for _, u := range []string{v.Engine.Hub.PublicURL, v.Runtime.AgentURL} {
			if pu, err := url.Parse(u); err == nil && hosts.Matches(pu.Host) {
				return fmt.Errorf("sessions host %q matches the hub's own host %s: sessions must never share the console's origin", p, pu.Host)
			}
		}
		// Every site's name must fit in its sessions host.
		svc.MaxSiteName = hosts.MaxSiteName()
	}
	people := &access.Service{Store: st, Sessions: orders}
	windows := &maintenance.Service{Store: st, Orders: orders}
	quotas := &limits.Service{Store: st}
	// The pool's default session timeouts until operators set their own (ADR-0033).
	for _, c := range []struct {
		v   string
		to  *time.Duration
		key string
	}{{v.Engine.Hub.SessionTimeouts.Idle, &quotas.TimeoutDefaults.Idle, "idle"}, {v.Engine.Hub.SessionTimeouts.MaxLifetime, &quotas.TimeoutDefaults.MaxLifetime, "maxLifetime"}} {
		d, err := limits.ParseTimeout(c.v)
		if err != nil {
			return fmt.Errorf("engine.hub.sessionTimeouts.%s: %w", c.key, err)
		}
		if d != nil {
			*c.to = *d
		}
	}
	con, err := console.New(console.Config{
		Access: people, Templates: catalog, Limits: quotas, Orders: orders, SessionHosts: hosts, Maintenance: windows,
		PublicURL: v.Engine.Hub.PublicURL, AgentURL: v.Runtime.AgentURL, RecoveryKeyFingerprint: recoveryFP,
		SignIn: v.Engine.Hub.SignIn, DisplayName: v.Engine.Hub.DisplayName, Mail: mailer, FreshLogin: freshLogin,
		Issuer: v.Runtime.OIDCIssuer, ClientID: clientID, ClientSecret: clientSecret, HTTPClient: httpClient,
	}, svc, st, log)
	if err != nil {
		return err
	}

	publicMux := http.NewServeMux()
	con.Register(publicMux)
	agentMux := http.NewServeMux()
	enrollAPI := &enrollment.AgentAPI{Svc: svc, BaseURLs: []string{v.Runtime.AgentURL}, TrustForwardedFor: *trustXFF, Log: log}
	enrollAPI.Register(agentMux)

	// Sessions (ADR-0016): offers and work orders from agents, the tunnel,
	// session hosts on the public listener, and the internal API for the
	// product services.
	tunnels := &tunnel.Registry{Log: log}
	if ip := os.Getenv("POD_IP"); ip != "" {
		// The other replicas reach sites through this one, and it through
		// them (ADR-0038). Also with one replica: an update runs two at once.
		_, port, err := net.SplitHostPort(*peerAddr)
		if err != nil {
			return fmt.Errorf("--peer-addr: %w", err)
		}
		rep, err := tunnel.NewReplica(st, net.JoinHostPort(ip, port), log)
		if err != nil {
			return err
		}
		tunnels.Replica = rep
		peers := rep.Server(*peerAddr, tunnels)
		go func() {
			if err := peers.ListenAndServeTLS("", ""); !errors.Is(err, http.ErrServerClosed) {
				errs <- err
			}
		}()
		defer peers.Close()
		go rep.Run(ctx, tunnels)
	}
	reg.MustRegister(store.PoolCollector(st), &hubmetrics.Collector{Store: st, Orders: orders, Tunnels: tunnels, Log: log})
	(&workorders.AgentAPI{Svc: orders, Auth: enrollAPI.SiteFromProof, Log: log}).Register(agentMux)
	(&tunnel.AgentHandler{Reg: tunnels, Auth: enrollAPI.SiteFromProof}).Register(agentMux)
	var public http.Handler = publicMux
	if hosts.Enabled() {
		public = (&tunnel.SessionHandler{Hosts: hosts, HubURL: v.Engine.Hub.PublicURL, Reg: tunnels, Svc: orders, Log: log}).Wrap(publicMux)
		log.Info("sessions hosts", "pattern", hosts.Pattern(), "perSite", hosts.PerSite())
	} else {
		log.Warn("no sessions host (engine.hub.tunnel.enabled is off): sessions can be launched but not opened")
	}
	// Browsers reach the hub and sessions over HTTPS only (ADR-0027 §3).
	hubHost := ""
	if u, err := url.Parse(v.Engine.Hub.PublicURL); err == nil {
		hubHost = u.Host
	}
	public = tunnel.HTTPSOnly(public, func(h string) bool { return strings.EqualFold(h, hubHost) || hosts.Matches(h) })
	if len(v.Runtime.InternalCallers) > 0 {
		kcfg, err := rest.InClusterConfig()
		if err != nil {
			return fmt.Errorf("internal API needs in-cluster credentials for TokenReview: %w", err)
		}
		kube, err := kubernetes.NewForConfig(kcfg)
		if err != nil {
			return err
		}
		(&internalapi.API{Auth: internalapi.TokenReviewer{Kube: kube}, Callers: v.Runtime.InternalCallers,
			Store: st, Access: people, Templates: catalog, Limits: quotas, Orders: orders, Tunnels: tunnels, Hosts: hosts, StyleURL: con.StyleURL(), Maintenance: windows, Log: log}).Register(internalMux)
		log.Info("internal API on", "callers", v.Runtime.InternalCallers)
	}

	go sweep(ctx, st, orders, sweepErrors, log)
	// One DNS record per site's sessions host, through ExternalDNS (ADR-0029 §6).
	if rec := v.Runtime.SessionRecords; rec.Enabled {
		if err := rec.Check(); err != nil {
			return err
		}
		if !hosts.PerSite() {
			return fmt.Errorf("sessionRecords needs {site} in the sessions host")
		}
		kcfg, err := rest.InClusterConfig()
		if err != nil {
			return fmt.Errorf("sessionRecords needs in-cluster credentials: %w", err)
		}
		dyn, err := dynamic.NewForConfig(kcfg)
		if err != nil {
			return err
		}
		r := &dnsrecords.Reconciler{Client: dyn, Config: rec, Sites: svc.RecordSites, HostFor: hosts.HostFor, Log: log}
		go r.Run(ctx, 30*time.Second, sweepErrors.Inc)
		log.Info("sessions DNS records", "namespace", rec.Namespace, "type", rec.RecordType, "targets", rec.Targets)
	}
	go maintain(ctx, windows, sweepErrors, log)

	// No whole-request read/write timeouts on these two: tunnels and session
	// WebSockets stay open (bodies are size-limited per handler).
	sessionHost := func(r *http.Request) string {
		if hosts.Enabled() && hosts.Matches(r.Host) {
			return "session"
		}
		return ""
	}
	servers := []*http.Server{
		newStreamingServer(*publicAddr, httpMetrics.Wrap("public", public, sessionHost)),
		newStreamingServer(*agentAddr, httpMetrics.Wrap("agent", agentMux, nil)),
	}
	for _, s := range servers {
		go func() {
			if err := s.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				errs <- err
			}
		}()
	}
	ready.Store(st)
	log.Info("hub serving", "version", version, "public", v.Engine.Hub.PublicURL, "agent", v.Runtime.AgentURL, "issuer", v.Runtime.OIDCIssuer,
		"recoveryKeyPinned", recoveryFP != "", "signIn", v.Engine.Hub.SignIn, "email", mailer != nil)
	select {
	case <-ctx.Done():
		// Not ready first, so that new connections go to other replicas; then
		// drop the tunnels, so that their agents do too (ADR-0038).
		stopping.Store(true)
		time.Sleep(drainDelay)
	case err = <-errs:
	}
	dctx, cancelDrain := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelDrain()
	if derr := tunnels.Drain(dctx); derr != nil {
		log.Warn("giving up this replica's tunnels", "err", derr)
	}
	sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(sctx)
	}
	return err
}

// drainDelay is how long a stopping hub keeps serving, for the cluster to
// stop sending it new connections.
const drainDelay = 5 * time.Second

func newStreamingServer(addr string, h http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second,
		MaxHeaderBytes: 64 << 10}
}

func newServer(addr string, h http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second, MaxHeaderBytes: 64 << 10}
}

func sweep(ctx context.Context, st *store.Store, orders *workorders.Service, errs prometheus.Counter, log *slog.Logger) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := st.Sweep(ctx, time.Now(), console.DefaultIdleTimeout); err != nil {
				errs.Inc()
				log.Warn("sweep", "err", err)
			}
			if err := orders.Sweep(ctx); err != nil {
				errs.Inc()
				log.Warn("sweep", "err", err)
			}
		}
	}
}

// maintain applies maintenance windows as their times come (ADR-0024):
// drains stop sessions when they start; windows end when their time is up.
func maintain(ctx context.Context, m *maintenance.Service, errs prometheus.Counter, log *slog.Logger) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := m.Tick(ctx); err != nil {
				errs.Inc()
				log.Warn("maintenance windows", "err", err)
			}
		}
	}
}

// waitForKey waits for OpenBao (it may start after the hub) and its key.
func waitForKey(ctx context.Context, s keys.Signer, log *slog.Logger) (keys.Key, error) {
	for {
		k, err := s.Current(ctx)
		if err == nil {
			return k, nil
		}
		log.Warn("waiting for OpenBao", "err", err)
		select {
		case <-ctx.Done():
			return keys.Key{}, err
		case <-time.After(5 * time.Second):
		}
	}
}

func recoveryFingerprint(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("recovery public key: %w", err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return "", fmt.Errorf("recovery public key %s: not PEM", path)
	}
	k, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return "", fmt.Errorf("recovery public key: %w", err)
	}
	pub, ok := k.(ed25519.PublicKey)
	if !ok {
		return "", errors.New("recovery public key must be Ed25519")
	}
	return proof.Thumbprint(jose.JSONWebKey{Key: pub})
}

// secret reads a secret from the file $NAME_FILE (the chart mounts Secrets
// as files: environment variables leak through /proc/<pid>/environ, crash
// dumps and child processes; ADR-0028 §6), else from $NAME. A trailing
// newline is dropped.
func secret(name string) (string, error) {
	if f := os.Getenv(name + "_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return "", fmt.Errorf("%s_FILE: %w", name, err)
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	return os.Getenv(name), nil
}
