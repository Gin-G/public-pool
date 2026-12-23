// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	apiextclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	"k8s.io/client-go/kubernetes"

	"github.com/Gin-G/public-pool/engine/agent/enroll"
	"github.com/Gin-G/public-pool/engine/agent/orderauth"
	"github.com/Gin-G/public-pool/engine/agent/preflight"
	"github.com/Gin-G/public-pool/engine/agent/sitelink"
	"github.com/Gin-G/public-pool/engine/api"
	engineconfig "github.com/Gin-G/public-pool/engine/config"
	"github.com/Gin-G/public-pool/engine/durations"
	"github.com/Gin-G/public-pool/engine/httpclient"
	"github.com/Gin-G/public-pool/engine/metrics"
	"github.com/Gin-G/public-pool/engine/netguard"
	"github.com/Gin-G/public-pool/engine/openbao"
	productconfig "github.com/Gin-G/public-pool/product/config"
	"github.com/Gin-G/public-pool/product/identity"
	"github.com/Gin-G/public-pool/product/identity/allocate"
	"github.com/Gin-G/public-pool/product/identity/static"
	"github.com/Gin-G/public-pool/product/sessions/native"
)

// version is set at build time (-ldflags "-X main.version=...").
var version = "dev"

// runJoin implements `join` (ask to join, wait for approval, exit) and `run`
// (the same, then keep running; work-order handling comes later).
// Exit codes: 0 joined (join) or stopped cleanly (run), 1 failed, 2 usage error.
func runJoin(args []string, stderr io.Writer, keepRunning bool) int {
	name := "join"
	if keepRunning {
		name = "run"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var values stringList
	fs.Var(&values, "values", "chart values file; repeat to overlay, like helm -f")
	kubeconfig := fs.String("kubeconfig", "", "kubeconfig file (out of cluster)")
	kubeContext := fs.String("context", "", "kubeconfig context (out of cluster)")
	namespace := fs.String("namespace", "", "system namespace (default: namespaces.system; in cluster: the pod's namespace)")
	metricsAddr := fs.String("metrics-addr", "", "serve Prometheus metrics and /healthz on this address, e.g. :9090 (docs/metrics.md); empty: off")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))

	ev, err := engineconfig.Load(values...)
	if err != nil {
		log.Error("values", "err", err)
		return 2
	}
	pv, err := productconfig.Load(values...)
	if err != nil {
		log.Error("values", "err", err)
		return 2
	}
	if _, err := native.ParseSitePins(pv.PublicPool.Sessions.ImagePins); err != nil {
		log.Error("publicPool.sessions.imagePins", "err", err)
		return 2
	}
	for key, v := range map[string]string{"idleTimeout": pv.PublicPool.Sessions.IdleTimeout, "maxLifetime": pv.PublicPool.Sessions.MaxLifetime} {
		if _, err := durations.Parse(v); err != nil {
			log.Error("publicPool.sessions."+key, "err", err)
			return 2
		}
	}
	site, hubURL := ev.SiteName(), ev.Engine.Site.HubURL
	if site == "" || hubURL == "" {
		log.Error("engine.site.name (or global.clusterName) and engine.site.hubURL are required")
		return 2
	}
	// Everything from the hub travels over TLS (ADR-0023 §3).
	if u, err := url.Parse(hubURL); err != nil || u.Scheme != "https" || u.Host == "" {
		log.Error("engine.site.hubURL must be an https URL", "hubURL", hubURL)
		return 2
	}
	cred := ev.Runtime.CredentialSecret
	if cred == "" {
		cred = ev.Engine.Site.CredentialSecret
	}
	if cred == "" {
		log.Error("the credential Secret (runtime.credentialSecret or engine.site.credentialSecret) is required")
		return 2
	}

	cfg, target, err := restConfig(*kubeconfig, *kubeContext)
	if err != nil {
		log.Error("cluster", "err", err)
		return 2
	}
	cfg.QPS, cfg.Burst = 50, 100
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		log.Error("cluster", "err", err)
		return 2
	}
	apiext, err := apiextclient.NewForConfig(cfg)
	if err != nil {
		log.Error("cluster", "err", err)
		return 2
	}
	hc, err := httpclient.New(ev.Runtime.CABundleFile)
	if err != nil {
		log.Error("hub TLS", "err", err)
		return 2
	}
	// The site key lives in OpenBao and never leaves it (ADR-0023 §4).
	baoHTTP, err := httpclient.New(ev.Runtime.OpenBao.CABundleFile)
	if err != nil {
		log.Error("OpenBao TLS", "err", err)
		return 2
	}
	signer, err := openbao.New(ev.Runtime.OpenBao, baoHTTP)
	if err != nil {
		log.Error("OpenBao is required for the site key (openbao.* values)", "err", err)
		return 2
	}
	ns := firstNonEmpty(*namespace, os.Getenv("POD_NAMESPACE"), ev.Namespaces.System, "public-pool")
	perCheck, err := time.ParseDuration(ev.Preflight.Timeout)
	if err != nil {
		log.Error("preflight.timeout", "err", err)
		return 2
	}
	reg := buildRegistry(ev, pv)
	runPreflight := func(ctx context.Context) (*api.PreflightSummary, error) {
		log.Info("running preflight before asking to join")
		env := &preflight.Env{Kube: kube, APIExtensions: apiext, Values: ev, SystemNamespace: ns,
			TestImage: ev.Preflight.TestImage, SessionClusterRole: ev.Runtime.SessionClusterRole}
		start := time.Now()
		rep, err := preflight.Run(ctx, reg, env, preflight.Options{Skip: ev.Preflight.Skip, Timeout: perCheck})
		if err != nil {
			preflight.ObserveError()
			return nil, err
		}
		preflight.Observe(rep, time.Since(start))
		logProblems(log, rep)
		return summarize(rep), nil
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Metrics (docs/metrics.md): up from the start, so a site waiting for
	// approval already reports public_pool_agent_joined 0.
	joined := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "public_pool", Subsystem: "agent", Name: "joined",
		Help: "1 once this site has joined the pool (approved by a pool operator), else 0.",
	})
	if *metricsAddr != "" {
		mreg := metrics.NewRegistry("agent", version)
		mreg.MustRegister(joined)
		mreg.MustRegister(preflight.Collectors()...)
		mreg.MustRegister(sitelink.Collectors()...)
		srv := metricsServer(*metricsAddr, mreg)
		go func() {
			if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				log.Error("metrics listener", "err", err)
			}
		}()
		defer srv.Close()
	}
	// Machines nobody is using stay off, also while the site waits to join (ADR-0041).
	machines := &native.Machines{Kube: kube, Namespace: pv.PublicPool.MachinesNamespace, List: pv.PublicPool.Machines, Log: log}
	if keepRunning {
		go machines.Watch(ctx)
	}
	log.Info("public-pool-agent "+name, "version", version, "cluster", target, "site", site, "hub", hubURL, "namespace", ns)
	res, err := enroll.Run(ctx, enroll.Options{
		Signer: signer,
		Kube:   kube, Namespace: ns, CredentialSecret: cred, SiteName: site, HubURL: hubURL,
		RecoveryPin: ev.Engine.Site.HubTrust.RecoveryKeyFingerprint,
		LocalSecret: ev.Runtime.LocalSite.Secret,
		HTTP:        hc, Log: log, AgentVersion: version, Preflight: runPreflight,
	})
	if err != nil {
		if ctx.Err() != nil {
			log.Info("stopped")
			return 0
		}
		log.Error("join failed", "err", err)
		return 1
	}
	log.Info("joined the pool", "site", res.Site, "siteID", res.SiteID, "fingerprint", res.Fingerprint)
	joined.Set(1)
	if !keepRunning {
		return 0
	}
	// Joined: publish the offer, carry out work orders, keep the tunnel (ADR-0016).
	interval, err := time.ParseDuration(ev.Preflight.Interval)
	if err != nil || interval <= 0 {
		interval = 15 * time.Minute
	}
	// The site's own allowed networks must never reopen this cluster (ADR-0023).
	if err := netguard.CheckAllowed(ev.Platform.NetworkPolicy.Sessions.AllowedNetworks, ev.Platform.NetworkPolicy.Sessions,
		netguard.ClusterAddrs(ctx, kube), nil); err != nil {
		log.Error("platform.networkPolicy.sessions.allowedNetworks", "err", err)
		return 1
	}
	im := pv.PublicPool.IdentityMapping
	backend := &native.Backend{
		Kube: kube, SystemNamespace: ns, SessionPrefix: ev.Namespaces.SessionPrefix,
		SessionClusterRole: ev.Runtime.SessionClusterRole, AgentSA: ev.Runtime.AgentServiceAccount,
		AgentPodLabels: ev.Runtime.AgentPodLabels, Sessions: pv.PublicPool.Sessions, Machines: machines, Capacity: ev.Engine.Site.Capacity,
		Network:      ev.Platform.NetworkPolicy.Sessions,
		ClusterAddrs: func(ctx context.Context) []netip.Addr { return netguard.ClusterAddrs(ctx, kube) },
		Identity: func(ctx context.Context) (identity.Provider, error) {
			return identityProvider(ctx, kube, ns, im)
		},
		Preflight: runPreflight, PreflightEvery: interval, AgentVersion: version, Log: log,
	}
	// Every order is checked before it runs: signed by the hub, for this
	// site, unexpired, unseen; launches also carry the owner's sign-in, which
	// this site verifies with the identity provider itself (ADR-0023 §3).
	login, err := loginVerifier(ev.Engine.Site.Trust.OIDC, hc)
	if err != nil {
		log.Error("engine.site.trust.oidc", "err", err)
		return 2
	}
	pol := ev.Engine.Site.Policy
	verifier := &orderauth.Verifier{Site: res.Site, UserTypes: []string{"session.v1"}, Login: login,
		Policy: orderauth.Policy{Allow: pol.AllowUsers, Deny: pol.DenyUsers, RequiredClaims: pol.RequiredClaims, RequiredClaimValues: pol.RequiredClaimValues}}
	log.Info("serving the pool: offers, work orders, and the tunnel", "interfaces", pv.PublicPool.Sessions.Interfaces,
		"trustedIssuers", ev.Engine.Site.Trust.OIDC.Issuers)
	if err := (&sitelink.Link{HubURL: hubURL, Site: res.Site, Signer: signer, Cred: res.Credential, Verify: verifier,
		HTTP: hc, Work: backend, Log: log}).Run(ctx); err != nil {
		log.Error("serving the pool", "err", err)
		return 1
	}
	log.Info("stopped")
	return 0
}

// loginVerifier builds the site's check of launch sign-ins. The hub's client
// ID can also come from PP_TRUST_OIDC_AUDIENCE (role hub+site: the chart
// passes the hub's own client ID).
func loginVerifier(t engineconfig.TrustOIDC, hc *http.Client) (*orderauth.LoginVerifier, error) {
	aud := append([]string{}, t.Audiences...)
	if a := strings.TrimSpace(os.Getenv("PP_TRUST_OIDC_AUDIENCE")); a != "" {
		aud = append(aud, a)
	}
	if len(t.Issuers) == 0 || len(aud) == 0 {
		return nil, errors.New("issuers and audiences are required: the identity provider(s) and the hub's client ID, as shown with your invitation")
	}
	for _, iss := range t.Issuers {
		if u, err := url.Parse(iss); err != nil || u.Scheme != "https" {
			return nil, fmt.Errorf("issuer %q must be an https URL", iss)
		}
	}
	// Default: just over the hub console's 8h sign-in (ADR-0027 §5), so an
	// older sign-in (which no live console login can have) is refused.
	age := 9 * time.Hour
	if t.MaxLoginAge != "" {
		d, err := time.ParseDuration(t.MaxLoginAge)
		if err != nil || d < time.Minute {
			return nil, fmt.Errorf("maxLoginAge %q: a duration of at least 1m", t.MaxLoginAge)
		}
		age = d
	}
	return &orderauth.LoginVerifier{Issuers: t.Issuers, Audiences: aud, MaxLoginAge: age, HTTP: hc}, nil
}

// metricsServer serves /metrics and /healthz (the process is up).
func metricsServer(addr string, reg *prometheus.Registry) *http.Server {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", metrics.Handler(reg))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
	return &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second, MaxHeaderBytes: 64 << 10}
}

// identityProvider loads the site's identity provider (fresh each launch).
func identityProvider(ctx context.Context, kube kubernetes.Interface, ns string, im productconfig.IdentityMapping) (identity.Provider, error) {
	switch im.Provider {
	case "", "static":
		return static.Load(ctx, kube, ns, im.Static.Ref.Kind, im.Static.Ref.Name, im.Static.Ref.Key,
			static.Options{UIDFloor: im.UIDFloor, AllowSharedUID: im.AllowSharedUID})
	case "allocate":
		cm := im.Allocate.ConfigMap
		if cm == "" {
			cm = productconfig.DefaultAllocationsConfigMap
		}
		return allocate.New(allocate.Options{Kube: kube, Namespace: ns, ConfigMap: cm,
			UIDStart: im.Allocate.UIDStart, UIDEnd: im.Allocate.UIDEnd, UIDFloor: im.UIDFloor,
			Labels: map[string]string{"app.kubernetes.io/part-of": "public-pool", "app.kubernetes.io/component": "identity"}})
	}
	return nil, fmt.Errorf("identityMapping.provider %q is not implemented (ADR-0004); use static or allocate", im.Provider)
}

// logProblems tells the site admin, in the agent's log, what is wrong and
// what it holds back. Only a Ready site runs sessions, so a failing gating or
// blocking check stops every launch until it is fixed (preflight runs again
// every couple of minutes while the site isn't Ready).
func logProblems(log *slog.Logger, rep *preflight.Report) {
	phase := rep.Phase()
	for _, r := range rep.Results {
		if r.Status != preflight.StatusFail && r.Status != preflight.StatusSkipped {
			continue
		}
		args := []any{"check", r.ID, "severity", r.Severity, "result", r.Status, "reason", r.Reason, "detail", r.Message}
		if len(r.Gates) > 0 {
			args = append(args, "withholds", strings.Join(r.Gates, ", "))
		}
		if r.Severity == preflight.Warning {
			log.Warn("preflight check did not pass", args...)
		} else {
			log.Error("preflight check did not pass; this site takes no sessions until it does", args...)
		}
	}
	if phase != preflight.PhaseReady {
		log.Error("preflight phase is "+string(phase)+": no sessions will launch at this site until every gating and blocking check passes (docs/preflight.md)", "phase", phase)
	}
}

// summarize turns a report into what the hub may see: IDs and reason codes, never messages.
func summarize(rep *preflight.Report) *api.PreflightSummary {
	sum := &api.PreflightSummary{ObservedAt: rep.StartedAt, Phase: string(rep.Phase())}
	for _, r := range rep.Results {
		result := "pass"
		switch r.Status {
		case preflight.StatusFail:
			result = "fail"
			if r.Severity == preflight.Warning {
				result = "warn"
			}
		case preflight.StatusSkipped:
			result = "skipped"
		}
		sum.Checks = append(sum.Checks, api.PreflightCheck{ID: r.ID, Result: result, Reason: r.Reason})
	}
	return sum
}
