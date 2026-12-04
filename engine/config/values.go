// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package config reads the engine's part of the chart values file.
//
// The agent and the preflight CLI read the same values file(s) the chart is
// installed with, so there is one source of truth for every cluster-specific
// setting (ADR-0010). Only the keys the engine uses are modelled here; product
// keys (publicPool.*) are read by product/config. Unknown keys are ignored.
//
// Defaults mirror charts/public-pool/values.yaml; values_test.go fails if
// they drift.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package config

import (
	"fmt"
	"os"

	"sigs.k8s.io/yaml"

	"github.com/Gin-G/public-pool-src/engine/openbao"
)

// Values is the engine subset of the chart values.
type Values struct {
	Role       string     `json:"role"`
	Global     Global     `json:"global"`
	Namespaces Namespaces `json:"namespaces"`
	Engine     Engine     `json:"engine"`
	Platform   Platform   `json:"platform"`
	Preflight  Preflight  `json:"preflight"`
	// Runtime is not a chart value: the chart computes it into the agent's
	// config ConfigMap (templates/site/agent-config.yaml).
	Runtime Runtime `json:"runtime"`
}

// Runtime holds names and URLs the chart derives from the release.
type Runtime struct {
	SessionClusterRole string `json:"sessionClusterRole"`
	// CredentialSecret is engine.site.credentialSecret, or the chart-owned default name.
	CredentialSecret string `json:"credentialSecret"`
	// AgentURL is the hub's agent-listener URL (https://<platform.ingress.agentHost>).
	AgentURL string `json:"agentURL"`
	// OIDCIssuer is the identity provider operators sign in with (from publicPool.auth).
	OIDCIssuer string `json:"oidcIssuer"`
	// CABundleFile, if set, is a PEM file of extra CAs the component trusts for outbound TLS.
	CABundleFile string `json:"caBundleFile"`
	// LocalSite is set for role hub+site with engine.site.localJoin (ADR-0015).
	LocalSite LocalSite `json:"localSite"`
	// SessionHost is the one host sessions are served on, each under
	// /s/<route>/, e.g. pool-sessions.example.org (hub only; ADR-0018).
	SessionHost string `json:"sessionHost"`
	// SessionRecords: the hub keeps one ExternalDNS DNSEndpoint per site's
	// sessions host (hub only; ADR-0029 §6).
	SessionRecords SessionRecords `json:"sessionRecords"`
	// AgentServiceAccount and AgentPodLabels identify the agent, for session
	// namespaces' RoleBinding and NetworkPolicy (agent only).
	AgentServiceAccount string            `json:"agentServiceAccount"`
	AgentPodLabels      map[string]string `json:"agentPodLabels"`
	// InternalCallers may call the hub's internal API (hub only), e.g.
	// system:serviceaccount:public-pool:rp-public-pool-services.
	InternalCallers []string `json:"internalCallers"`
	// OpenBao is where this component's signing key lives (ADR-0023 §4):
	// the hub's work-order key, or the agent's site key. Required.
	OpenBao openbao.Config `json:"openbao"`
}

// SessionRecords is platform.dns.externalDNS.sessionRecords, with the names
// the chart derives (runtime.sessionRecords in the hub's config).
type SessionRecords struct {
	Enabled bool `json:"enabled"`
	// Namespace is the hub's namespace; NamePrefix + site names each object.
	Namespace  string `json:"namespace"`
	NamePrefix string `json:"namePrefix"`
	// RecordType is CNAME, A or AAAA; every site's record has the same Targets.
	RecordType       string        `json:"recordType"`
	Targets          []string      `json:"targets"`
	TTL              int64         `json:"ttl"`
	ProviderSpecific []DNSProperty `json:"providerSpecific"`
}

// DNSProperty is an ExternalDNS provider-specific setting, e.g.
// external-dns.alpha.kubernetes.io/cloudflare-proxied=true.
type DNSProperty struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Check reports a sessionRecords config the hub can't run with.
func (c SessionRecords) Check() error {
	if !c.Enabled {
		return nil
	}
	switch {
	case c.Namespace == "" || c.NamePrefix == "":
		return fmt.Errorf("sessionRecords: namespace and namePrefix are required")
	case c.RecordType != "CNAME" && c.RecordType != "A" && c.RecordType != "AAAA":
		return fmt.Errorf("sessionRecords.recordType %q: must be CNAME, A or AAAA", c.RecordType)
	case len(c.Targets) == 0:
		return fmt.Errorf("sessionRecords.targets: at least one")
	case c.RecordType == "CNAME" && len(c.Targets) != 1:
		return fmt.Errorf("sessionRecords.targets: a CNAME has exactly one")
	}
	return nil
}

// LocalSite tells the hub and its own agent how the hub's cluster joins.
type LocalSite struct {
	// Name is the local site's name (hub and agent).
	Name string `json:"name"`
	// Dir is where the hub mounts the local-site Secret (hub only).
	Dir string `json:"dir"`
	// Secret is the Secret the agent writes its fingerprint to (agent only).
	Secret string `json:"secret"`
}

type Global struct {
	ClusterName string `json:"clusterName"`
	BaseDomain  string `json:"baseDomain"`
}

type Namespaces struct {
	System        string `json:"system"`
	SessionPrefix string `json:"sessionPrefix"`
}

type Engine struct {
	Hub  Hub  `json:"hub"`
	Site Site `json:"site"`
}

// HubTemplate is one seeded catalog template (ADR-0019).
type HubTemplate struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Image       string `json:"image"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

type Hub struct {
	PublicURL          string   `json:"publicURL"`
	BootstrapOperators []string `json:"bootstrapOperators"`
	// Templates seed the template catalog the first time the hub starts
	// (ADR-0019); after that the catalog is managed in the console.
	Templates []HubTemplate `json:"templates"`
	// SignIn is who may sign in to the console: "invited" or "open".
	SignIn string `json:"signIn"`
	// FreshLogin: how recent a sign-in must be for operator actions and for
	// confirming a cluster (ADR-0012 "fresh login").
	FreshLogin string `json:"freshLogin"`
	// DisplayName is the pool's name in the console and in emails.
	DisplayName string        `json:"displayName"`
	Email       HubEmail      `json:"email"`
	Enrollment  HubEnrollment `json:"enrollment"`
	// SessionTimeouts: the pool's default session timeouts until its
	// operators set their own in the console (ADR-0033).
	SessionTimeouts HubSessionTimeouts `json:"sessionTimeouts"`
}

// HubSessionTimeouts are durations ("2h", "7d"; "0": no limit).
type HubSessionTimeouts struct {
	Idle        string `json:"idle"`
	MaxLifetime string `json:"maxLifetime"`
}

// HubEmail: invitation emails over SMTP (off unless enabled). The SMTP login
// comes from a Secret (env RP_SMTP_USERNAME / RP_SMTP_PASSWORD), never values.
type HubEmail struct {
	Enabled bool    `json:"enabled"`
	From    string  `json:"from"`
	SMTP    HubSMTP `json:"smtp"`
}

type HubSMTP struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	TLS  string `json:"tls"`
}

type HubEnrollment struct {
	// InvitationTTL is how long an invitation stays usable (ADR-0014).
	InvitationTTL string `json:"invitationTTL"`
}

type Site struct {
	Name     string   `json:"name"`
	HubURL   string   `json:"hubURL"`
	HubTrust HubTrust `json:"hubTrust"`
	// Trust is what the site checks on every launch itself (ADR-0023 §3).
	Trust            SiteTrust `json:"trust"`
	Capacity         Capacity  `json:"capacity"`
	CredentialSecret string    `json:"credentialSecret"`
	// Policy is the site's own say over who may launch here (ADR-0026).
	Policy SitePolicy `json:"policy"`
}

// SitePolicy: the site's half of the two-key model, checked by the agent on
// every launch whatever the hub decided (ADR-0026).
type SitePolicy struct {
	// AllowUsers: if non-empty, only these pool subjects may launch here.
	AllowUsers []string `json:"allowUsers"`
	// DenyUsers: these pool subjects may never launch here.
	DenyUsers []string `json:"denyUsers"`
	// RequiredClaims: claims a launch's verified ID token must carry. Their
	// values (from the token, never from the hub's payload) go to the
	// identity provider.
	RequiredClaims []string `json:"requiredClaims"`
	// RequiredClaimValues: for each claim, the verified ID token must carry
	// one of these values (an entitlement the identity provider asserts,
	// ADR-0030).
	RequiredClaimValues map[string][]string `json:"requiredClaimValues"`
	// Drain is not read yet (ADR-0024, design).
	Drain bool `json:"drain"`
}

// Capacity is what a site offers: sizes and limits (ADR-0016).
type Capacity struct {
	MaxSessions        int      `json:"maxSessions"`
	MaxSessionsPerUser int      `json:"maxSessionsPerUser"`
	Flavors            []Flavor `json:"flavors"`
	// Limits cap every size this site runs, including sizes its admins set
	// in the hub console (ADR-0021): the site's last word.
	Limits SizeLimits `json:"limits"`
	// ReportNodes: report the nodes' allocatable resources to the hub
	// (ADR-0022); the chart grants read access to Nodes only when true.
	ReportNodes bool `json:"reportNodes"`
}

// Flavor is a session size: requests equal limits.
type Flavor struct {
	Name             string `json:"name"`
	CPU              string `json:"cpu"`
	Memory           string `json:"memory"`
	EphemeralStorage string `json:"ephemeralStorage"`
	GPU              GPU    `json:"gpu"`
	// NodeSelector places the session, e.g. on a GPU model
	// (nvidia.com/gpu.product: NVIDIA-A100-SXM4-80GB). Keys must be in
	// Limits.NodeSelectorKeys.
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`
}

// GPU is how many GPUs a size gets, of which extended resource.
type GPU struct {
	Count        int    `json:"count"`
	ResourceName string `json:"resourceName"`
}

// SizeLimits bound the sizes a site runs (ADR-0021).
type SizeLimits struct {
	MaxCPU              string `json:"maxCPU"`
	MaxMemory           string `json:"maxMemory"`
	MaxEphemeralStorage string `json:"maxEphemeralStorage"`
	MaxGPUs             int    `json:"maxGPUs"`
	// GPUResources: extended resources a size may ask for (e.g.
	// nvidia.com/gpu, amd.com/gpu). Empty: no GPUs.
	GPUResources []string `json:"gpuResources"`
	// NodeSelectorKeys: node labels a size may select on. Empty: none.
	NodeSelectorKeys []string `json:"nodeSelectorKeys"`
}

// SiteTrust: the identity providers whose sign-ins this site accepts.
type SiteTrust struct {
	OIDC TrustOIDC `json:"oidc"`
}

// TrustOIDC: a launch must carry an ID token from one of Issuers, for one of
// Audiences (the hub's client ID), and, if MaxLoginAge is set, from a sign-in
// no older than that.
type TrustOIDC struct {
	Issuers     []string `json:"issuers"`
	Audiences   []string `json:"audiences"`
	MaxLoginAge string   `json:"maxLoginAge"`
}

type HubTrust struct {
	// RecoveryKeyFingerprint pins the pool's offline recovery key. Empty:
	// taken from the hub when the agent asks to join.
	RecoveryKeyFingerprint string `json:"recoveryKeyFingerprint"`
}

type Platform struct {
	Storage       Storage       `json:"storage"`
	Ingress       Ingress       `json:"ingress"`
	NetworkPolicy NetworkPolicy `json:"networkPolicy"`
}

type Storage struct {
	Classes StorageClasses `json:"classes"`
}

type StorageClasses struct {
	Default string `json:"default"`
	RWX     string `json:"rwx"`
}

type Ingress struct {
	Mode      string `json:"mode"`
	ClassName string `json:"className"`
}

type NetworkPolicy struct {
	Enabled  bool                 `json:"enabled"`
	Sessions SessionNetworkPolicy `json:"sessions"`
}

// SessionNetworkPolicy is where session pods may connect (ADR-0023 §2).
// Every private and reserved range is always denied (engine/netguard).
type SessionNetworkPolicy struct {
	// Internet opens the public internet (minus every denied range).
	Internet bool `json:"internet"`
	// DenyCIDRs are denied on top of the built-in private and reserved
	// ranges: list the cluster's pod, Service and node ranges here if they
	// are public addresses.
	DenyCIDRs []string `json:"denyCIDRs"`
	// DNS selects the cluster DNS pods, the only DNS sessions may use.
	DNS SessionDNS `json:"dns"`
	// AllowedNetworks are opened for every session at this site (site
	// admins; e.g. HPC login nodes on 22/TCP).
	AllowedNetworks []AllowedNetwork `json:"allowedNetworks"`
	// HubAllowedWithin bounds the networks this site's admins may add in the
	// hub console. Empty: the hub may add none.
	HubAllowedWithin []string `json:"hubAllowedWithin"`
}

// SessionDNS selects the cluster DNS pods.
type SessionDNS struct {
	Namespace string            `json:"namespace"`
	PodLabels map[string]string `json:"podLabels"`
}

// AllowedNetwork is one range sessions may reach, on some ports (all ports
// when Ports is empty).
type AllowedNetwork struct {
	Name  string        `json:"name"`
	CIDR  string        `json:"cidr"`
	Ports []NetworkPort `json:"ports,omitempty"`
}

// NetworkPort is a port (or Port..EndPort range) and protocol (TCP default).
type NetworkPort struct {
	Port     int32  `json:"port"`
	EndPort  int32  `json:"endPort,omitempty"`
	Protocol string `json:"protocol,omitempty"`
}

type Preflight struct {
	Interval  string   `json:"interval"`
	Timeout   string   `json:"timeout"`
	Skip      []string `json:"skip"`
	TestImage string   `json:"testImage"`
}

// Defaults returns the chart defaults for the modelled keys.
func Defaults() Values {
	return Values{
		Role:       "site",
		Namespaces: Namespaces{SessionPrefix: "rp-s-"},
		Engine: Engine{
			Site: Site{Trust: SiteTrust{OIDC: TrustOIDC{Issuers: []string{}, Audiences: []string{}}}, Capacity: Capacity{MaxSessionsPerUser: 2, Flavors: []Flavor{
				{Name: "small", CPU: "2", Memory: "4Gi", EphemeralStorage: "10Gi", GPU: GPU{ResourceName: "nvidia.com/gpu"}},
			}, ReportNodes: true, Limits: SizeLimits{MaxCPU: "8", MaxMemory: "32Gi", MaxEphemeralStorage: "50Gi", GPUResources: []string{}, NodeSelectorKeys: []string{}}},
				Policy: SitePolicy{AllowUsers: []string{}, DenyUsers: []string{}, RequiredClaims: []string{}, RequiredClaimValues: map[string][]string{}}},
			Hub: Hub{BootstrapOperators: []string{}, Templates: []HubTemplate{}, SignIn: "invited", FreshLogin: "15m", DisplayName: "Public Pool",
				Email: HubEmail{SMTP: HubSMTP{Port: 587, TLS: "starttls"}}, Enrollment: HubEnrollment{InvitationTTL: "72h"},
				SessionTimeouts: HubSessionTimeouts{Idle: "2h", MaxLifetime: "7d"}},
		},
		Platform: Platform{
			Ingress: Ingress{Mode: "ingress"},
			NetworkPolicy: NetworkPolicy{Enabled: true, Sessions: SessionNetworkPolicy{
				Internet: true, DenyCIDRs: []string{},
				DNS:             SessionDNS{Namespace: "kube-system", PodLabels: map[string]string{"k8s-app": "kube-dns"}},
				AllowedNetworks: []AllowedNetwork{}, HubAllowedWithin: []string{},
			}},
		},
		Preflight: Preflight{
			Interval:  "15m",
			Timeout:   "2m",
			Skip:      []string{},
			TestImage: "docker.io/library/busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec",
		},
	}
}

// Load starts from Defaults and overlays each file in order, like
// `helm -f a.yaml -f b.yaml`: scalars and maps merge, lists are replaced.
func Load(files ...string) (Values, error) {
	v := Defaults()
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return Values{}, fmt.Errorf("read values %s: %w", f, err)
		}
		if err := yaml.Unmarshal(data, &v); err != nil {
			return Values{}, fmt.Errorf("parse values %s: %w", f, err)
		}
	}
	return v, nil
}

// SiteName is engine.site.name, falling back to global.clusterName (as the chart does).
func (v Values) SiteName() string {
	if v.Engine.Site.Name != "" {
		return v.Engine.Site.Name
	}
	return v.Global.ClusterName
}
