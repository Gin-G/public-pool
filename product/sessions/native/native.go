// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package native

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"

	"github.com/Gin-G/public-pool/engine/api"
	engineconfig "github.com/Gin-G/public-pool/engine/config"
	"github.com/Gin-G/public-pool/engine/durations"
	"github.com/Gin-G/public-pool/engine/homefiles"
	"github.com/Gin-G/public-pool/engine/imageref"
	"github.com/Gin-G/public-pool/engine/netguard"
	productconfig "github.com/Gin-G/public-pool/product/config"
	"github.com/Gin-G/public-pool/product/identity"
)

// Payloads of the work orders this backend handles (ADR-0016, ADR-0034).
// The hub names one of this site's templates; the agent runs its own
// definition of it, or a console template within this site's limits.
type SessionPayload struct {
	Template SessionTemplate `json:"template"`
	Flavor   string          `json:"flavor"`
	// Size: the size spec, when the site's admins defined sizes in the hub
	// console (ADR-0021). Checked against this site's limits before use;
	// without it, Flavor names one of the site's own (chart) sizes.
	Size *engineconfig.Flavor `json:"size,omitempty"`
	// Owner: who the session is for, as the hub knows them. Only the email,
	// so the site can name them and reach them (project lead, 2026-11-19).
	Owner SessionOwner `json:"owner"`
	// Networks: allowed networks this site's admins added in the hub console
	// (ADR-0023). Each must fall inside the site's hubAllowedWithin and never
	// contain a cluster address; the agent re-checks them.
	Networks []engineconfig.AllowedNetwork `json:"networks,omitempty"`
	// Timeouts: how long the session may sit idle and run in all, as the
	// hub resolved them for this site (ADR-0033); 0: no limit. The agent
	// applies the stricter of these and its own chart's caps.
	Timeouts *SessionTimeouts `json:"timeouts,omitempty"`
	// Files: the owner's own settings files, for their home directory
	// (ADR-0039). Data only: the agent checks them again and decides how
	// they get there.
	Files []homefiles.File `json:"files,omitempty"`
}

// SessionTimeouts are in seconds; 0 is no limit.
type SessionTimeouts struct {
	IdleSeconds        int64 `json:"idleSeconds"`
	MaxLifetimeSeconds int64 `json:"maxLifetimeSeconds"`
}

// IdleAnnotation on a session pod: seconds it may sit idle (ADR-0033).
const IdleAnnotation = "public-pool.io/idle-timeout"

// SessionOwner is the owner's contact as the hub sends it.
type SessionOwner struct {
	Email string `json:"email"`
}

// SessionTemplate is a template as an order names it, and as this site
// offers its own (ADR-0034): a kind this backend runs and the image to run
// it with. Port and StripPrefix are for kind "web" only.
type SessionTemplate struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Image       string `json:"image"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Port        int32  `json:"port,omitempty"`
	StripPrefix *bool  `json:"stripPrefix,omitempty"`
	// Size: the one size of a machine (ADR-0041), for the site's offer only;
	// one in an order is ignored.
	Size *engineconfig.Flavor `json:"size,omitempty"`
}

type StopPayload struct {
	RouteID string `json:"routeId"`
}

// Interface is how the agent runs one interface; the site picks the image.
//
// Sessions are served by the hub under /s/<route>/ on one sessions host
// (ADR-0018). An interface either serves under that prefix itself (Command
// gets it as base, e.g. "/s/abc/") or wants the hub to strip it
// (StripPrefix) and uses relative URLs; the hub then puts the prefix back on
// its redirects and cookie paths. A nil Command runs the image's own
// entrypoint.
type Interface struct {
	Name, Title string
	Port        int32
	Command     func(home, base string) []string
	Env         func(home string) []corev1.EnvVar
	StripPrefix bool
}

// command is the container's command: nil keeps the image's entrypoint.
func (i Interface) command(home, base string) []string {
	if i.Command == nil {
		return nil
	}
	return i.Command(home, base)
}

// Interfaces this backend knows how to run.
var Interfaces = map[string]Interface{
	"jupyterlab": {
		Name: "jupyterlab", Title: "JupyterLab", Port: 8888,
		// The hub authenticates the browser (ADR-0016); only the agent can
		// reach the pod (NetworkPolicy), so Jupyter's own token is off.
		Command: func(home, base string) []string {
			return []string{"jupyter", "lab", "--ip=0.0.0.0", "--port=8888", "--no-browser",
				"--ServerApp.token=", "--ServerApp.password=", "--ServerApp.allow_remote_access=True",
				"--ServerApp.base_url=" + base, "--ServerApp.root_dir=" + home}
		},
		Env: func(home string) []corev1.EnvVar {
			return []corev1.EnvVar{{Name: "HOME", Value: home}, {Name: "JUPYTER_RUNTIME_DIR", Value: home + "/.local/share/jupyter/runtime"}}
		},
	},
	"terminal": {
		Name: "terminal", Title: "Web terminal", Port: 7681,
		Command: func(home, base string) []string {
			return []string{"ttyd", "-W", "-p", "7681", "-b", strings.TrimSuffix(base, "/"), "-w", home, "bash", "-l"}
		},
		Env: func(home string) []corev1.EnvVar { return []corev1.EnvVar{{Name: "HOME", Value: home}} },
	},
	"codeServer": {
		Name: "codeServer", Title: "code-server (VS Code)", Port: 8080,
		// code-server has no base-path setting; it serves from relative URLs
		// behind a proxy that strips the prefix.
		Command: func(home, _ string) []string {
			return []string{"/usr/bin/code-server", "--bind-addr", "0.0.0.0:8080", "--auth", "none",
				"--disable-telemetry", "--disable-update-check", home}
		},
		Env:         func(home string) []corev1.EnvVar { return []corev1.EnvVar{{Name: "HOME", Value: home}} },
		StripPrefix: true,
	},
	"desktop": {
		Name: "desktop", Title: "Desktop", Port: 6080,
		// The Public Pool desktop image (product/images/desktop): Xvnc on
		// localhost, XFCE, and noVNC served by websockify on 6080, as the
		// person's own uid. It has no login of its own: the hub signs people
		// in, and only the agent can reach the pod (NetworkPolicy). noVNC
		// serves at / and finds its WebSocket under the page's path, so the
		// hub strips the prefix.
		Env:         func(home string) []corev1.EnvVar { return []corev1.EnvVar{{Name: "HOME", Value: home}} },
		StripPrefix: true,
	},
	"web": {
		// Any image that serves HTTP (ADR-0034): its own entrypoint, on the
		// port its template names (Port here is only the default).
		Name: "web", Title: "Web app", Port: 8080,
		Env:         func(home string) []corev1.EnvVar { return []corev1.EnvVar{{Name: "HOME", Value: home}} },
		StripPrefix: true,
	},
}

// Backend runs sessions at this site. It implements sitelink.Workloads.
type Backend struct {
	Kube               kubernetes.Interface
	SystemNamespace    string
	SessionPrefix      string // namespaces.sessionPrefix
	SessionClusterRole string
	AgentSA            string            // the agent's ServiceAccount (bound in session namespaces)
	AgentPodLabels     map[string]string // selects the agent pod, for the sessions' NetworkPolicy
	Sessions           productconfig.Sessions
	Capacity           engineconfig.Capacity
	// Machines this site's chart defines (ADR-0041); nil: none.
	Machines *Machines
	// Network is where sessions may connect (ADR-0023 §2).
	Network engineconfig.SessionNetworkPolicy
	// ClusterAddrs lists this cluster's own addresses (netguard.ClusterAddrs);
	// nil: none known.
	ClusterAddrs func(ctx context.Context) []netip.Addr
	// Identity loads the site's identity provider (fresh each launch).
	Identity func(ctx context.Context) (identity.Provider, error)
	// Preflight runs the site checks; its phase goes into the offer.
	Preflight      func(ctx context.Context) (*api.PreflightSummary, error)
	PreflightEvery time.Duration // default 15m
	AgentVersion   string
	Log            *slog.Logger
	// StartTimeout: how long a session may take to become ready (image pulls).
	StartTimeout time.Duration // default 10m

	mu     sync.Mutex
	routes map[string]string // route → host:port
	// active: when the browser last sent something to each route through
	// the tunnel (ADR-0033); started: when this agent started (a route with
	// no activity since counts from then, never earlier).
	active    map[string]time.Time
	started   time.Time
	preflight *api.PreflightSummary
	checkedAt time.Time
	// running serialises preflight runs (the offer loop and a launch may
	// both want one; they share a scratch namespace).
	running sync.Mutex
}

// notReadyRecheck: while the site isn't Ready, preflight runs again this
// often (instead of PreflightEvery), so a fix is picked up within minutes.
const notReadyRecheck = 2 * time.Minute

// --- offer ------------------------------------------------------------------

type offerInterface struct {
	Name  string `json:"name"`
	Title string `json:"title"`
}

type offer struct {
	Phase string `json:"phase"`
	// Kinds this site runs (ADR-0016), and what it hosts (ADR-0034): its
	// own templates, and whether (and of which kinds, from which
	// registries) its admins may add more in the hub console.
	Kinds             []string          `json:"kinds"`
	Templates         []SessionTemplate `json:"templates"`
	Console           offerConsole      `json:"console"`
	AllowedRegistries []string          `json:"allowedRegistries"`
	RequireDigest     bool              `json:"requireDigest,omitempty"`
	// ImagePins: the versions this site runs (ADR-0032), and whether it runs
	// nothing else; the hub shows where they differ from its templates.
	ImagePins  []string `json:"imagePins"`
	PinnedOnly bool     `json:"pinnedOnly,omitempty"`
	// TimeoutCaps: this site's chart caps on session timeouts (ADR-0033),
	// in seconds; 0: no cap.
	TimeoutCaps SessionTimeouts       `json:"timeoutCaps"`
	Interfaces  []offerInterface      `json:"interfaces"`
	Flavors     []engineconfig.Flavor `json:"flavors"`
	// Limits: what sizes may ask for here (ADR-0021).
	Limits engineconfig.SizeLimits `json:"limits"`
	// Capacity: what the site's Ready, schedulable nodes can hold (ADR-0022);
	// absent when the site doesn't report nodes.
	Capacity           *nodeCapacity `json:"capacity,omitempty"`
	MaxSessionsPerUser int           `json:"maxSessionsPerUser"`
	AgentVersion       string        `json:"agentVersion"`
	KubernetesVersion  string        `json:"kubernetesVersion,omitempty"`
	PreflightAt        *time.Time    `json:"preflightAt,omitempty"`
	FailedChecks       []string      `json:"failedChecks,omitempty"`
	// Problems: the checks that didn't pass, with their reason codes (never
	// their messages, which stay at the site), so the hub can say why a site
	// takes no sessions. Only a Ready site runs sessions.
	Problems []api.PreflightCheck `json:"problems,omitempty"`
	// HubAllowedWithin: ranges the hub console may open for sessions here
	// (ADR-0023); the agent re-checks every entry it gets.
	HubAllowedWithin []string `json:"hubAllowedWithin"`
}

// offerConsole: what the hub console may add at this site (ADR-0034).
type offerConsole struct {
	Enabled bool     `json:"enabled"`
	Kinds   []string `json:"kinds"` // empty: any of the site's kinds
}

// OwnTemplates are this site's own templates it can run: a kind it runs,
// an image, and (web) a valid port.
func (b *Backend) OwnTemplates() []SessionTemplate {
	out := []SessionTemplate{}
	for _, t := range b.Sessions.Templates {
		if _, _, _, refused := b.resolve(SessionTemplate{Name: t.Name}); refused != nil {
			b.logf("template not offered", "template", t.Name, "reason", refused.Message)
			continue
		}
		st, _ := b.own(t.Name)
		out = append(out, st)
	}
	if b.Machines != nil {
		for _, x := range b.Machines.List {
			out = append(out, machineTemplate(x))
		}
	}
	return out
}

func (b *Backend) Offer(ctx context.Context) (json.RawMessage, error) {
	sum := b.cachedPreflight(ctx)
	o := offer{Phase: "Unknown", Flavors: b.Capacity.Flavors, Limits: b.Capacity.Limits, MaxSessionsPerUser: b.Capacity.MaxSessionsPerUser, AgentVersion: b.AgentVersion}
	if o.Flavors == nil {
		o.Flavors = []engineconfig.Flavor{}
	}
	if sum != nil {
		o.Phase = sum.Phase
		at := sum.ObservedAt
		o.PreflightAt = &at
		for _, c := range sum.Checks {
			if c.Result == "fail" || c.Result == "warn" {
				o.FailedChecks = append(o.FailedChecks, c.ID)
			}
			if c.Result != "pass" {
				o.Problems = append(o.Problems, c)
			}
		}
	}
	o.Kinds, o.Interfaces = []string{}, []offerInterface{}
	for _, name := range b.Sessions.Interfaces {
		if i, ok := Interfaces[name]; ok {
			o.Kinds = append(o.Kinds, name)
			o.Interfaces = append(o.Interfaces, offerInterface{Name: name, Title: i.Title})
		}
	}
	if b.Machines != nil && len(b.Machines.List) > 0 {
		o.Kinds = append(o.Kinds, MachineKind)
		o.Interfaces = append(o.Interfaces, offerInterface{Name: MachineKind, Title: "Machine"})
	}
	o.Templates = b.OwnTemplates()
	o.Console = offerConsole{Enabled: b.Sessions.Console.Enabled, Kinds: b.Sessions.Console.Kinds}
	if o.Console.Kinds == nil {
		o.Console.Kinds = []string{}
	}
	o.HubAllowedWithin = b.Network.HubAllowedWithin
	if o.HubAllowedWithin == nil {
		o.HubAllowedWithin = []string{}
	}
	o.AllowedRegistries = b.Sessions.AllowedRegistries
	if o.AllowedRegistries == nil {
		o.AllowedRegistries = []string{} // allows nothing
	}
	o.RequireDigest = b.Sessions.RequireDigest
	o.ImagePins, o.PinnedOnly = []string{}, b.Sessions.PinnedOnly
	if idle, life, err := b.timeoutCaps(); err == nil {
		o.TimeoutCaps = SessionTimeouts{IdleSeconds: int64(idle / time.Second), MaxLifetimeSeconds: int64(life / time.Second)}
	}
	if pins, err := b.pins(); err == nil {
		for _, ref := range pins {
			o.ImagePins = append(o.ImagePins, ref)
		}
		slices.Sort(o.ImagePins)
	}
	if v, err := b.Kube.Discovery().ServerVersion(); err == nil {
		o.KubernetesVersion = v.GitVersion
	}
	if b.Capacity.ReportNodes {
		if c, err := b.nodeCapacity(ctx); err == nil {
			o.Capacity = c
		} else {
			b.Log.Debug("node capacity not reported", "err", err)
		}
	}
	return json.Marshal(o)
}

// nodeCapacity is the allocatable total of the site's Ready, schedulable
// nodes: what sessions could use at most (other workloads share it).
type nodeCapacity struct {
	Nodes  int            `json:"nodes"`
	CPU    string         `json:"cpu"`
	Memory string         `json:"memory"`
	GPUs   map[string]int `json:"gpus,omitempty"`
}

func (b *Backend) nodeCapacity(ctx context.Context) (*nodeCapacity, error) {
	nodes, err := b.Kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var cpu, mem resource.Quantity
	c := &nodeCapacity{GPUs: map[string]int{}}
	for _, n := range nodes.Items {
		if n.Spec.Unschedulable {
			continue
		}
		ready := false
		for _, cond := range n.Status.Conditions {
			if cond.Type == corev1.NodeReady && cond.Status == corev1.ConditionTrue {
				ready = true
			}
		}
		if !ready {
			continue
		}
		c.Nodes++
		cpu.Add(*n.Status.Allocatable.Cpu())
		mem.Add(*n.Status.Allocatable.Memory())
		for name, q := range n.Status.Allocatable {
			if slices.Contains(b.Capacity.Limits.GPUResources, string(name)) || strings.HasSuffix(string(name), "/gpu") {
				c.GPUs[string(name)] += int(q.Value())
			}
		}
	}
	c.CPU, c.Memory = cpu.String(), mem.String()
	if len(c.GPUs) == 0 {
		c.GPUs = nil
	}
	return c, nil
}

// cachedPreflight returns the latest preflight summary, running preflight
// again when the last run is older than PreflightEvery (or notReadyRecheck,
// while the site isn't Ready). Nil: preflight hasn't completed.
func (b *Backend) cachedPreflight(ctx context.Context) *api.PreflightSummary {
	every := b.PreflightEvery
	if every == 0 {
		every = 15 * time.Minute
	}
	stale := func() (*api.PreflightSummary, bool) {
		b.mu.Lock()
		defer b.mu.Unlock()
		limit := every
		if b.preflight != nil && b.preflight.Phase != phaseReady {
			limit = min(every, notReadyRecheck)
		}
		return b.preflight, b.preflight == nil || time.Since(b.checkedAt) >= limit
	}
	cur, due := stale()
	if !due || b.Preflight == nil {
		return cur
	}
	b.running.Lock()
	defer b.running.Unlock()
	// Someone else may have run it while we waited.
	if cur, due = stale(); !due {
		return cur
	}
	sum, err := b.Preflight(ctx)
	if err != nil {
		b.Log.Warn("periodic preflight", "err", err)
		return cur
	}
	b.mu.Lock()
	b.preflight, b.checkedAt = sum, time.Now()
	b.mu.Unlock()
	return sum
}

const phaseReady = "Ready"

// launchGate refuses a launch unless this site's latest preflight is Ready.
// Any failing gating check (NetworkPolicy not enforced, sessions able to
// reach the cluster, …) or blocking check stops every launch here, whatever
// the hub sends: the site has the last word (ADR-0023 §2).
func (b *Backend) launchGate(ctx context.Context) (api.WorkOrderStatus, bool) {
	sum := b.cachedPreflight(ctx)
	if sum == nil {
		return failed("SiteNotReady", "this site isn't taking sessions: its preflight checks haven't completed yet"), false
	}
	if sum.Phase == phaseReady {
		return api.WorkOrderStatus{}, true
	}
	var problems []string
	for _, c := range sum.Checks {
		if c.Result == "fail" || c.Result == "skipped" {
			problems = append(problems, c.ID+" ("+c.Reason+")")
		}
	}
	return failed("SiteNotReady", "this site isn't taking sessions (preflight %s): %s. Its admins can see what to fix in the agent's log and on the site's page in the hub console",
		sum.Phase, strings.Join(problems, ", ")), false
}

// --- work orders ------------------------------------------------------------

func (b *Backend) Handle(ctx context.Context, o api.WorkOrder) api.WorkOrderStatus {
	switch o.Type {
	case "session.v1":
		return b.start(ctx, o)
	case "session-stop.v1":
		return b.stop(ctx, o)
	}
	return failed("UnknownType", "this site doesn't handle work orders of type %q", o.Type)
}

func failed(reason, format string, a ...any) api.WorkOrderStatus {
	return api.WorkOrderStatus{State: "failed", Reason: reason, Message: fmt.Sprintf(format, a...)}
}

// Namespace is the session namespace for a pool user: the prefix plus a
// stable hash of their subject (never their name).
// ownerID is a short, stable, non-reversible id for a subject: the
// namespace's public-pool.io/owner label, and the name of namespaces made
// before they were named after people.
func ownerID(sub string) string {
	h := sha256.Sum256([]byte(sub))
	return hex.EncodeToString(h[:6])
}

// legacyNamespace is where a subject's sessions lived before namespaces were
// named after people (their sessions there still stop normally).
func (b *Backend) legacyNamespace(sub string) string { return b.SessionPrefix + ownerID(sub) }

// Namespace is the readable session namespace for a person at this site:
// <prefix><username>, e.g. pp-s-jdoe. When that name is taken by someone
// else (two usernames that only differ in characters a namespace can't hold),
// ensureNamespace falls back to <prefix><username>-<owner id>.
func (b *Backend) Namespace(username, sub string) string {
	var n strings.Builder
	for _, r := range strings.ToLower(username) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			n.WriteRune(r)
		default:
			n.WriteRune('-')
		}
	}
	name := strings.Trim(n.String(), "-")
	if name == "" {
		return b.legacyNamespace(sub)
	}
	if max := 63 - len(b.SessionPrefix) - 13; len(name) > max {
		name = strings.TrimRight(name[:max], "-")
	}
	return b.SessionPrefix + name
}

func objectName(route string) string { return "s-" + route }

// timeoutCaps parses this site's caps on session timeouts (ADR-0033).
func (b *Backend) timeoutCaps() (idle, maxLifetime time.Duration, err error) {
	if idle, err = durations.Or0(b.Sessions.IdleTimeout); err != nil {
		return 0, 0, fmt.Errorf("publicPool.sessions.idleTimeout: %w", err)
	}
	if maxLifetime, err = durations.Or0(b.Sessions.MaxLifetime); err != nil {
		return 0, 0, fmt.Errorf("publicPool.sessions.maxLifetime: %w", err)
	}
	return idle, maxLifetime, nil
}

// sessionTimeouts: the stricter of the order's and this site's (ADR-0033).
func (b *Backend) sessionTimeouts(p SessionPayload) (idle, maxLifetime time.Duration, err error) {
	capIdle, capMax, err := b.timeoutCaps()
	if err != nil {
		return 0, 0, err
	}
	if p.Timeouts != nil {
		idle = time.Duration(max(p.Timeouts.IdleSeconds, 0)) * time.Second
		maxLifetime = time.Duration(max(p.Timeouts.MaxLifetimeSeconds, 0)) * time.Second
	}
	return durations.Shorter(idle, capIdle), durations.Shorter(maxLifetime, capMax), nil
}

// logf logs at debug, if the backend has a logger.
func (b *Backend) logf(msg string, args ...any) {
	if b.Log != nil {
		b.Log.Debug(msg, args...)
	}
}

// refusal is a failed status for an order this site won't run.
func refusal(reason, format string, a ...any) *api.WorkOrderStatus {
	s := failed(reason, format, a...)
	return &s
}

// own returns this site's own template by name (ADR-0034).
func (b *Backend) own(name string) (SessionTemplate, bool) {
	for _, t := range b.Sessions.Templates {
		if t.Name == name {
			return SessionTemplate{Name: t.Name, Kind: t.Kind, Image: t.Image, Title: t.Title,
				Description: t.Description, Port: t.Port, StripPrefix: t.StripPrefix}, true
		}
	}
	return SessionTemplate{}, false
}

// resolve decides what an order's template runs as here (ADR-0034): this
// site's own template of that name, whatever the hub sent for it; else, if
// the site lets its admins add templates in the console, the hub's, of a
// kind the site allows for those. own reports which.
func (b *Backend) resolve(want SessionTemplate) (t SessionTemplate, iface Interface, own bool, refused *api.WorkOrderStatus) {
	t, own = b.own(want.Name)
	if !own {
		if !b.Sessions.Console.Enabled {
			return t, iface, false, refusal("TemplateNotOffered", "this site doesn't host %q", want.Name)
		}
		t = want
		if k := b.Sessions.Console.Kinds; len(k) > 0 && !slices.Contains(k, t.Kind) {
			return t, iface, false, refusal("InterfaceNotOffered", "this site doesn't run %q templates added in the console (publicPool.sessions.console.kinds)", t.Kind)
		}
	}
	iface, known := Interfaces[t.Kind]
	if t.Kind == "" || !known || !enabled(b.Sessions.Interfaces, t.Kind) {
		return t, iface, own, refusal("InterfaceNotOffered", "this site doesn't run %q sessions", t.Kind)
	}
	if t.Kind == "web" {
		if err := CheckWebPort(t.Port); err != nil {
			return t, iface, own, refusal("BadTemplate", "the template %q: %v", t.Name, err)
		}
		iface.Port = t.Port
		iface.StripPrefix = t.StripPrefix == nil || *t.StripPrefix
	}
	if t.Image == "" {
		return t, iface, own, refusal("BadTemplate", "the template %q names no image", t.Name)
	}
	return t, iface, own, nil
}

// CheckWebPort: a "web" template's port. Sessions run as a non-root uid
// with no capabilities, so they can't listen below 1024.
func CheckWebPort(port int32) error {
	if port < 1024 || port > 65535 {
		return fmt.Errorf("a web template's port must be 1024-65535, not %d", port)
	}
	return nil
}

// pins parses the site's image pins (ADR-0032).
func (b *Backend) pins() (imageref.Pins, error) {
	return ParseSitePins(b.Sessions.ImagePins)
}

// ParseSitePins parses publicPool.sessions.imagePins. Pins are the site's own
// choice, like its templates, so they may name any registry, whatever
// allowedRegistries says (ADR-0034 §1).
func ParseSitePins(pins []string) (imageref.Pins, error) {
	return imageref.ParsePins(pins, []string{"*"})
}

// SessionBase is the path a session is served under on the sessions host
// (the hub's tunnel.PathPrefix; ADR-0018).
func SessionBase(route string) string { return "/s/" + route + "/" }

func (b *Backend) start(ctx context.Context, o api.WorkOrder) api.WorkOrderStatus {
	var p SessionPayload
	if err := json.Unmarshal(o.Payload, &p); err != nil {
		return failed("BadPayload", "the work order's payload is not a session request")
	}
	// Nothing launches unless this site's preflight is Ready.
	if st, ok := b.launchGate(ctx); !ok {
		return st
	}
	// One of the site's machines (ADR-0041): the chart defines all of it, so
	// only its name is read from the order. Whoever uses it must have an
	// account here, like everyone else.
	if x, ok := b.Machines.find(p.Template.Name); ok {
		if _, st := b.whoIs(ctx, o, p); st != nil {
			return *st
		}
		return b.startMachine(ctx, o, p, x)
	}
	// What runs is this site's choice (ADR-0034): its own template by that
	// name, as it wrote it, else a console template within its limits.
	tpl, iface, own, refused := b.resolve(p.Template)
	if refused != nil {
		return *refused
	}
	img := tpl.Image
	if err := imageref.Check(img); err != nil {
		return failed("ImageNotAllowed", "the template's image %q: %v", img, err)
	}
	// The site's own version of this repository, if it pins one (ADR-0032).
	pins, err := b.pins()
	if err != nil {
		return failed("ImagePinsInvalid", "publicPool.sessions.imagePins: %v", err)
	}
	templateImage := img
	if pin, ok := pins.For(img); ok {
		img = pin
	} else if b.Sessions.PinnedOnly {
		return failed("ImageNotPinned", "this site runs only the image versions it pins (publicPool.sessions.pinnedOnly), and pins none for %s", imageref.Repository(img))
	}
	if !own {
		if !imageref.RegistryAllowed(img, b.Sessions.AllowedRegistries) {
			return failed("ImageNotAllowed", "this site doesn't allow the image %q for console templates (publicPool.sessions.allowedRegistries)", img)
		}
		if b.Sessions.RequireDigest && !imageref.Pinned(img) {
			return failed("ImageNotAllowed", "this site runs console templates only with images pinned by digest (publicPool.sessions.requireDigest); %q has none", img)
		}
	}
	var flavor engineconfig.Flavor
	if p.Size != nil {
		// A size the site's admins set in the hub: this site's limits decide.
		if err := b.Capacity.Limits.Check(*p.Size); err != nil {
			return failed("SizeNotAllowed", "the size %q: %v", p.Size.Name, err)
		}
		flavor = *p.Size
	} else {
		f, ok := b.flavor(p.Flavor)
		if !ok {
			return failed("FlavorNotOffered", "this site doesn't offer the size %q", p.Flavor)
		}
		flavor = f
	}
	if o.RouteID == "" {
		return failed("BadPayload", "the work order has no route")
	}
	if err := homefiles.Check(p.Files); err != nil {
		return failed("SettingsInvalid", "your settings files: %v", err)
	}
	// Networks the hub may open: inside hubAllowedWithin, never this cluster.
	within := b.Network.HubAllowedWithin
	if within == nil {
		within = []string{}
	}
	if err := netguard.CheckAllowed(p.Networks, b.Network, b.clusterAddrs(ctx), within); err != nil {
		return failed("NetworkNotAllowed", "%v", err)
	}
	policy, err := b.networkPolicy("", p.Networks)
	if err != nil {
		return failed("NetworkPolicyError", "%v", err)
	}

	who, refused := b.whoIs(ctx, o, p)
	if refused != nil {
		return *refused
	}

	ns, err := b.ensureNamespace(ctx, b.Namespace(who.Username, o.Owner), o.Owner, who, p.Owner.Email, policy)
	if err != nil {
		return failed("NamespaceError", "%v", err)
	}
	name := objectName(o.RouteID)
	home := "/home/" + who.Username
	if who.Username == "" {
		home = "/home/user"
	}
	pod := b.pod(ns, name, o, iface, imageref.Canonical(img), flavor, who, home)
	if len(p.Files) > 0 {
		pod.Spec.InitContainers = append(pod.Spec.InitContainers, filesContainer(pod.Spec.InitContainers[0], home, p.Files))
	}
	// Timeouts (ADR-0033): Kubernetes itself ends the pod at its wall time;
	// the agent stops it when idle (Reap).
	idle, maxLifetime, err := b.sessionTimeouts(p)
	if err != nil {
		return failed("TimeoutsInvalid", "%v", err)
	}
	if maxLifetime > 0 {
		secs := int64(maxLifetime / time.Second)
		pod.Spec.ActiveDeadlineSeconds = &secs
	}
	if idle > 0 {
		pod.Annotations = map[string]string{IdleAnnotation: strconv.FormatInt(int64(idle/time.Second), 10)}
	}
	if err := retryForbidden(ctx, func() error {
		_, err := b.Kube.CoreV1().Pods(ns).Create(ctx, pod, metav1.CreateOptions{})
		return err
	}); err != nil && !apierrors.IsAlreadyExists(err) {
		return failed("PodError", "creating the session: %v", err)
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: pod.Labels},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{"public-pool.io/route": o.RouteID},
			Ports:    []corev1.ServicePort{{Name: "http", Port: iface.Port, TargetPort: intstr.FromInt32(iface.Port)}},
		},
	}
	if _, err := b.Kube.CoreV1().Services(ns).Create(ctx, svc, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		b.discard(ctx, ns, o.RouteID)
		return failed("ServiceError", "%v", err)
	}
	addr := fmt.Sprintf("%s.%s.svc:%d", name, ns, iface.Port)
	b.mu.Lock()
	if b.routes == nil {
		b.routes = map[string]string{}
	}
	b.routes[o.RouteID] = addr
	b.mu.Unlock()

	if st := b.waitReady(ctx, ns, name); st.State != "" {
		b.discard(ctx, ns, o.RouteID)
		return st
	}
	title := tpl.Title
	if title == "" {
		title = iface.Title
	}
	d := map[string]string{"template": tpl.Name, "interface": tpl.Kind, "image": img, "flavor": flavor.Name, "username": who.Username}
	if imageref.Canonical(templateImage) != imageref.Canonical(img) {
		d["templateImage"] = templateImage // the site ran its own pinned version (ADR-0032)
	}
	return api.WorkOrderStatus{State: "running", Message: title + " is ready", Detail: detail(d), StripPrefix: iface.StripPrefix}
}

// whoIs is who the session runs as, here: the site's identity map decides.
func (b *Backend) whoIs(ctx context.Context, o api.WorkOrder, p SessionPayload) (who identity.SiteIdentity, refused *api.WorkOrderStatus) {
	prov, err := b.Identity(ctx)
	if err != nil {
		return who, refusal("IdentityUnavailable", "the site's identity map can't be read: %v", err)
	}
	// Claims for the identity provider: those the site requires, from the
	// sign-in the agent verified itself (engine.site.policy.requiredClaims);
	// else the email the hub sent, as a hint only (it may name the account,
	// never pick the uid).
	claims := map[string]string{}
	for k, v := range o.Claims {
		claims[k] = v
	}
	if _, ok := claims["email"]; !ok && p.Owner.Email != "" {
		claims["email"] = p.Owner.Email
	}
	who, err = prov.Resolve(ctx, identity.PoolIdentity{Sub: o.Owner, Claims: claims})
	if errors.Is(err, identity.ErrUnmapped) {
		if err != identity.ErrUnmapped { // the provider said why (e.g. allocate: uid range used up)
			return who, refusal("Unmapped", "you don't have an account at this site: %v", err)
		}
		return who, refusal("Unmapped", "you don't have an account at this site; ask the site admin to add you to its identity map")
	}
	if err != nil {
		return who, refusal("IdentityError", "%v", err)
	}
	return who, nil
}

// detail is a running session's status detail.
func detail(d map[string]string) json.RawMessage {
	j, _ := json.Marshal(d)
	return j
}

func (b *Backend) stop(ctx context.Context, o api.WorkOrder) api.WorkOrderStatus {
	var p StopPayload
	if err := json.Unmarshal(o.Payload, &p); err != nil || p.RouteID == "" {
		return failed("BadPayload", "the stop order names no session")
	}
	if err := b.stopMachine(ctx, o.Owner, p.RouteID); err != nil {
		return failed("StopError", "%v", err)
	}
	// Only in the owner's own namespaces: the ones labelled with their owner
	// id, and the one from before namespaces were named after people.
	nsList, err := b.Kube.CoreV1().Namespaces().List(ctx, metav1.ListOptions{LabelSelector: "public-pool.io/sessions=true,public-pool.io/owner=" + ownerID(o.Owner)})
	if err != nil {
		return failed("StopError", "%v", err)
	}
	// Their old hash-named namespace, only if it exists: the agent has no
	// rights in a namespace it hasn't set up (a delete there is forbidden).
	var owned []string
	if old, err := b.Kube.CoreV1().Namespaces().Get(ctx, b.legacyNamespace(o.Owner), metav1.GetOptions{}); err == nil && old.Labels["public-pool.io/sessions"] == "true" {
		owned = append(owned, old.Name)
	} else if err != nil && !apierrors.IsNotFound(err) {
		return failed("StopError", "%v", err)
	}
	for _, n := range nsList.Items {
		if !slices.Contains(owned, n.Name) {
			owned = append(owned, n.Name)
		}
	}
	name := objectName(p.RouteID)
	bg := metav1.DeletePropagationBackground
	for _, ns := range owned {
		for _, err := range []error{
			b.Kube.CoreV1().Pods(ns).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &bg}),
			b.Kube.CoreV1().Services(ns).Delete(ctx, name, metav1.DeleteOptions{}),
		} {
			if err != nil && !apierrors.IsNotFound(err) {
				return failed("StopError", "%v", err)
			}
		}
	}
	b.mu.Lock()
	delete(b.routes, p.RouteID)
	b.mu.Unlock()
	return api.WorkOrderStatus{State: "stopped", Message: "stopped"}
}

// Resolve finds a session's Service for the tunnel.
func (b *Backend) Resolve(ctx context.Context, route string) (string, error) {
	b.mu.Lock()
	addr, ok := b.routes[route]
	b.mu.Unlock()
	if ok {
		return addr, nil
	}
	// After an agent restart: the machines' claims, then the session namespaces.
	if addr, ok := b.Machines.resolve(ctx, route); ok {
		return addr, nil
	}
	nss, err := b.Kube.CoreV1().Namespaces().List(ctx, metav1.ListOptions{LabelSelector: "public-pool.io/sessions=true"})
	if err != nil {
		return "", err
	}
	name := objectName(route)
	for _, ns := range nss.Items {
		svc, err := b.Kube.CoreV1().Services(ns.Name).Get(ctx, name, metav1.GetOptions{})
		if err != nil || len(svc.Spec.Ports) == 0 {
			continue
		}
		addr = fmt.Sprintf("%s.%s.svc:%d", name, ns.Name, svc.Spec.Ports[0].Port)
		b.mu.Lock()
		if b.routes == nil {
			b.routes = map[string]string{}
		}
		b.routes[route] = addr
		b.mu.Unlock()
		return addr, nil
	}
	return "", errors.New("no such session at this site")
}

// --- kubernetes objects -----------------------------------------------------

// ensureNamespace creates (or reuses) the person's session namespace and
// returns its name. It is labelled so site admins can find it:
//
//	kubectl get ns -l public-pool.io/user=jdoe
//
// and annotated with the person's email, subject and uid at this site.
// Someone else's namespace is never reused: if the readable name is taken,
// the owner id is appended.
func (b *Backend) ensureNamespace(ctx context.Context, ns, sub string, who identity.SiteIdentity, email string, policy *networkingv1.NetworkPolicy) (string, error) {
	// Always restricted (ADR-0026): the agent's admission fence refuses any
	// other level, so a stolen agent token can't make a namespace for root
	// pods or inline NFS volumes.
	const level = "restricted"
	owner := ownerID(sub)
	for attempt := 0; ; attempt++ {
		existing, err := b.Kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
		if err == nil {
			if existing.Labels["public-pool.io/sessions"] == "true" &&
				(existing.Labels["public-pool.io/owner"] == owner || (ns == b.legacyNamespace(sub) && existing.Labels["public-pool.io/owner"] == "")) {
				break // theirs
			}
			if attempt > 0 {
				return "", fmt.Errorf("namespace %s belongs to someone else", ns)
			}
			ns = strings.TrimRight(ns[:min(len(ns), 63-len(owner)-1)], "-") + "-" + owner
			continue
		}
		if !apierrors.IsNotFound(err) {
			return "", fmt.Errorf("namespace: %w", err)
		}
		user := strings.TrimPrefix(b.Namespace(who.Username, sub), b.SessionPrefix)
		nsObj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns,
			Labels: map[string]string{
				"app.kubernetes.io/part-of":          "public-pool",
				"public-pool.io/sessions":            "true",
				"public-pool.io/owner":               owner,
				"public-pool.io/user":                user,
				"pod-security.kubernetes.io/enforce": level,
			},
			Annotations: map[string]string{
				"public-pool.io/email":    email,
				"public-pool.io/subject":  sub,
				"public-pool.io/username": who.Username,
				"public-pool.io/uid":      fmt.Sprint(who.UID),
			},
		}}
		if _, err := b.Kube.CoreV1().Namespaces().Create(ctx, nsObj, metav1.CreateOptions{}); err != nil {
			if apierrors.IsAlreadyExists(err) {
				continue // created meanwhile: check whose it is
			}
			return "", fmt.Errorf("namespace: %w", err)
		}
		break
	}
	// The agent's rights inside the namespace (the session role, ADR-0010).
	rb := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "public-pool-agent", Namespace: ns},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: b.SessionClusterRole},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: b.AgentSA, Namespace: b.SystemNamespace}},
	}
	if _, err := b.Kube.RbacV1().RoleBindings(ns).Create(ctx, rb, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return "", fmt.Errorf("role binding: %w", err)
	}
	if n := b.Capacity.MaxSessionsPerUser; n > 0 {
		q := &corev1.ResourceQuota{
			ObjectMeta: metav1.ObjectMeta{Name: "sessions", Namespace: ns},
			Spec:       corev1.ResourceQuotaSpec{Hard: corev1.ResourceList{corev1.ResourcePods: *resource.NewQuantity(int64(n), resource.DecimalSI)}},
		}
		if err := retryForbidden(ctx, func() error {
			_, err := b.Kube.CoreV1().ResourceQuotas(ns).Create(ctx, q, metav1.CreateOptions{})
			return err
		}); err != nil && !apierrors.IsAlreadyExists(err) {
			return "", fmt.Errorf("quota: %w", err)
		}
	}
	// Created, or brought up to date: the site's network settings may have
	// changed since the namespace was made.
	policy.Namespace = ns
	if err := retryForbidden(ctx, func() error {
		np := b.Kube.NetworkingV1().NetworkPolicies(ns)
		cur, err := np.Get(ctx, policy.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = np.Create(ctx, policy, metav1.CreateOptions{})
			return err
		}
		if err != nil {
			return err
		}
		cur.Spec = policy.Spec
		_, err = np.Update(ctx, cur, metav1.UpdateOptions{})
		return err
	}); err != nil {
		return "", fmt.Errorf("network policy: %w", err)
	}
	return ns, nil
}

func (b *Backend) clusterAddrs(ctx context.Context) []netip.Addr {
	if b.ClusterAddrs == nil {
		return nil
	}
	return b.ClusterAddrs(ctx)
}

// networkPolicy: only the agent (the tunnel) may reach sessions. Sessions
// reach the cluster DNS, the public internet if the site allows it, and the
// site's allowed networks plus hub-set ones (already checked); never this
// cluster or any private/reserved range otherwise (ADR-0023 §2).
func (b *Backend) networkPolicy(ns string, hubNetworks []engineconfig.AllowedNetwork) (*networkingv1.NetworkPolicy, error) {
	egress, err := netguard.Egress(b.Network, slices.Concat(b.Network.AllowedNetworks, hubNetworks))
	if err != nil {
		return nil, err
	}
	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "sessions", Namespace: ns},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{{From: []networkingv1.NetworkPolicyPeer{{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": b.SystemNamespace}},
				PodSelector:       &metav1.LabelSelector{MatchLabels: b.AgentPodLabels},
			}}}},
			Egress: egress,
		},
	}, nil
}

func (b *Backend) pod(ns, name string, o api.WorkOrder, iface Interface, image string, f engineconfig.Flavor, who identity.SiteIdentity, home string) *corev1.Pod {
	no, yes := false, true
	uid, gid := who.UID, who.GID
	// Strict: the process gets exactly the site's groups, never extra ones
	// from the image's /etc/group (identity-mapping F5, ADR-0026). A node
	// whose runtime can't honour it rejects the pod; see waitReady.
	strict := corev1.SupplementalGroupsPolicyStrict
	res := corev1.ResourceList{}
	for k, v := range map[corev1.ResourceName]string{corev1.ResourceCPU: f.CPU, corev1.ResourceMemory: f.Memory, corev1.ResourceEphemeralStorage: f.EphemeralStorage} {
		if q, err := resource.ParseQuantity(v); err == nil && v != "" {
			res[k] = q
		}
	}
	// GPUs: the extended resource (requests = limits), and a toleration for
	// the taint GPU nodes usually carry under the same key.
	var tolerations []corev1.Toleration
	if f.GPU.Count > 0 && f.GPU.ResourceName != "" {
		res[corev1.ResourceName(f.GPU.ResourceName)] = *resource.NewQuantity(int64(f.GPU.Count), resource.DecimalSI)
		tolerations = append(tolerations, corev1.Toleration{Key: f.GPU.ResourceName, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule})
	}
	// No GPU asked for: none reachable either. A CUDA image's own
	// NVIDIA_VISIBLE_DEVICES=all would otherwise get every GPU on the node
	// from a runtime that honours it, past the size's limit; "void" overrides
	// it. With a GPU, the device plugin picks the devices (ADR-0028 §6).
	var gpuEnv []corev1.EnvVar
	if f.GPU.Count == 0 || f.GPU.ResourceName == "" {
		gpuEnv = []corev1.EnvVar{{Name: "NVIDIA_VISIBLE_DEVICES", Value: "void"}}
	}
	labels := map[string]string{
		"app.kubernetes.io/part-of":   "public-pool",
		"app.kubernetes.io/component": "session",
		"public-pool.io/route":        o.RouteID,
		"public-pool.io/interface":    iface.Name,
		"public-pool.io/work-order":   o.ID,
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels},
		Spec: corev1.PodSpec{
			AutomountServiceAccountToken: &no,
			EnableServiceLinks:           &no,
			RestartPolicy:                corev1.RestartPolicyNever,
			NodeSelector:                 f.NodeSelector,
			Tolerations:                  tolerations,
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot: &yes, RunAsUser: &uid, RunAsGroup: &gid, SupplementalGroups: who.SupplementalGroups,
				SupplementalGroupsPolicy: &strict,
				SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name: "interface", Image: image, Command: iface.command(home, SessionBase(o.RouteID)), Env: slices.Concat(iface.Env(home), gpuEnv),
				WorkingDir: home,
				Ports:      []corev1.ContainerPort{{Name: "http", ContainerPort: iface.Port}},
				ReadinessProbe: &corev1.Probe{
					ProbeHandler:  corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(iface.Port)}},
					PeriodSeconds: 3,
				},
				Resources: corev1.ResourceRequirements{Requests: res, Limits: res},
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: &no,
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
				VolumeMounts: []corev1.VolumeMount{{Name: "home", MountPath: home}, {Name: "tmp", MountPath: "/tmp"},
					{Name: "names", MountPath: "/etc/passwd", SubPath: "passwd", ReadOnly: true},
					{Name: "names", MountPath: "/etc/group", SubPath: "group", ReadOnly: true}},
			}},
			// The image's /etc/passwd and /etc/group plus the person's own
			// account and groups, so tools show their name, not "I have no
			// name!" (identity-mapping §6.4). Built from the image itself, as
			// the person, before the session starts.
			InitContainers: []corev1.Container{{
				Name: "names", Image: image, Command: []string{"/bin/sh", "-c", namesScript},
				Env: slices.Concat(namesEnv(who, home), gpuEnv),
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m"), corev1.ResourceMemory: resource.MustParse("32Mi")},
					Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m"), corev1.ResourceMemory: resource.MustParse("32Mi")},
				},
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: &no,
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
				VolumeMounts: []corev1.VolumeMount{{Name: "names", MountPath: "/pp-names"}},
			}},
			Volumes: []corev1.Volume{
				{Name: "home", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
				{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
				{Name: "names", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}}},
			},
		},
	}
}

// namesScript writes /pp-names/passwd and /pp-names/group: the image's own
// files without any entry that clashes with the person's uid, name, or
// groups (e.g. jovyan or coder at 1000), plus the person's entries.
const namesScript = `set -eu
shell=/bin/sh; [ -x /bin/bash ] && shell=/bin/bash
touch /pp-names/passwd /pp-names/group
if [ -r /etc/passwd ]; then
  awk -F: -v u="$PP_UID" -v n="$PP_USER" '$3 != u && $1 != n' /etc/passwd > /pp-names/passwd
fi
printf '%s:x:%s:%s:%s:%s:%s\n' "$PP_USER" "$PP_UID" "$PP_GID" "$PP_USER" "$PP_HOME" "$shell" >> /pp-names/passwd
if [ -r /etc/group ]; then
  awk -F: -v gids=" $PP_GIDS " -v names=" $PP_GROUP_NAMES " 'index(gids, " " $3 " ") == 0 && index(names, " " $1 " ") == 0' /etc/group > /pp-names/group
fi
printf '%s' "$PP_GROUPS" >> /pp-names/group
`

// filesScript writes the files in its arguments (a path, then its text) into
// the home directory named by the first. The home is always empty before it.
const filesScript = `set -eu
umask 077
cd "$1"; shift
while [ "$#" -gt 1 ]; do
  case "$1" in */*) mkdir -p "./${1%/*}" ;; esac
  printf '%s' "$2" > "./$1"
  shift 2
done
`

// filesContainer puts the person's settings files into the session's home
// (ADR-0039). Like names, it runs the session's own image as the person, with
// the same limits, so it can do nothing the session itself couldn't.
func filesContainer(names corev1.Container, home string, files []homefiles.File) corev1.Container {
	c := *names.DeepCopy()
	c.Name = "settings"
	c.Env = slices.DeleteFunc(c.Env, func(e corev1.EnvVar) bool { return strings.HasPrefix(e.Name, "PP_") })
	c.VolumeMounts = []corev1.VolumeMount{{Name: "home", MountPath: home}}
	c.Command = []string{"/bin/sh", "-c", filesScript, "sh", home}
	for _, f := range homefiles.ForLogin(files) {
		// Kubernetes expands $(NAME) in commands, and "$$" to "$".
		c.Command = append(c.Command, f.Path, strings.ReplaceAll(f.Content, "$", "$$"))
	}
	return c
}

// namesEnv passes the person's account and groups to namesScript.
func namesEnv(who identity.SiteIdentity, home string) []corev1.EnvVar {
	gids := []int64{who.GID}
	for _, g := range who.SupplementalGroups {
		if !slices.Contains(gids, g) {
			gids = append(gids, g)
		}
	}
	var lines, ids, names []string
	for _, g := range gids {
		name := who.GroupNames[g]
		if name == "" {
			if g == who.GID {
				name = who.Username
			} else {
				name = fmt.Sprintf("g%d", g)
			}
		}
		members := ""
		if g != who.GID {
			members = who.Username
		}
		lines = append(lines, fmt.Sprintf("%s:x:%d:%s\n", name, g, members))
		ids = append(ids, fmt.Sprint(g))
		names = append(names, name)
	}
	return []corev1.EnvVar{
		{Name: "PP_USER", Value: who.Username},
		{Name: "PP_UID", Value: fmt.Sprint(who.UID)},
		{Name: "PP_GID", Value: fmt.Sprint(who.GID)},
		{Name: "PP_HOME", Value: home},
		{Name: "PP_GIDS", Value: strings.Join(ids, " ")},
		{Name: "PP_GROUP_NAMES", Value: strings.Join(names, " ")},
		{Name: "PP_GROUPS", Value: strings.Join(lines, "")},
	}
}

// waitReady waits for the pod; it returns a failed status, or zero when ready.
func (b *Backend) waitReady(ctx context.Context, ns, name string) api.WorkOrderStatus {
	timeout := b.StartTimeout
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		p, err := b.Kube.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
		if err == nil {
			ready, st := podState(p)
			if ready || st.State != "" {
				return st
			}
		}
		select {
		case <-ctx.Done():
			return failed("Cancelled", "the agent stopped")
		case <-time.After(2 * time.Second):
		}
	}
	return failed("StartTimeout", "the session didn't become ready within %s", timeout)
}

// podState says whether a pod is ready, or why it never will be.
func podState(p *corev1.Pod) (ready bool, st api.WorkOrderStatus) {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return true, api.WorkOrderStatus{}
		}
	}
	// TODO(verify): the kubelet's exact admission reason; it names the field.
	if strings.Contains(p.Status.Reason, "SupplementalGroupsPolicy") {
		return false, failed("SupplementalGroupsPolicyNotSupported", "the node's container runtime can't keep the session to its site groups only (supplementalGroupsPolicy: Strict); the site needs containerd 2.0+ or CRI-O 1.31+: %s", p.Status.Message)
	}
	if p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded {
		return false, failed("SessionExited", "the session exited (%s) %s", p.Status.Phase, p.Status.Reason)
	}
	// The init container runs the session's own image, so an image that
	// can't be pulled or started shows up there first.
	for _, cs := range p.Status.InitContainerStatuses {
		if st := cannotStart(cs); st.State != "" {
			return false, st
		}
		if t := cs.State.Terminated; t != nil && t.ExitCode != 0 {
			return false, failed("SessionExited", "setting up the session failed (%s, exit code %d) %s", t.Reason, t.ExitCode, t.Message)
		}
	}
	for _, cs := range p.Status.ContainerStatuses {
		if st := cannotStart(cs); st.State != "" {
			return false, st
		}
		if t := cs.State.Terminated; t != nil {
			return false, failed("SessionExited", "the session exited: %s %s", t.Reason, t.Message)
		}
	}
	return false, api.WorkOrderStatus{}
}

// cannotStart is a failed status when a container waits for something that
// won't come (its image, its configuration), or zero.
func cannotStart(cs corev1.ContainerStatus) api.WorkOrderStatus {
	if w := cs.State.Waiting; w != nil {
		switch w.Reason {
		case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "CreateContainerConfigError", "CreateContainerError":
			return failed(w.Reason, "%s", w.Message)
		}
	}
	return api.WorkOrderStatus{}
}

// retryForbidden retries briefly while a just-created RoleBinding takes effect.
func retryForbidden(ctx context.Context, f func() error) error {
	var err error
	for i := 0; i < 10; i++ {
		if err = f(); err == nil || !apierrors.IsForbidden(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Second):
		}
	}
	return err
}

func (b *Backend) flavor(name string) (engineconfig.Flavor, bool) {
	for _, f := range b.Capacity.Flavors {
		if f.Name == name || (name == "" && len(b.Capacity.Flavors) > 0) {
			return f, true
		}
	}
	return engineconfig.Flavor{}, false
}

func enabled(list []string, name string) bool { return slices.Contains(list, name) }

// --- timeouts (ADR-0033) -------------------------------------------------------

// Activity records that the browser sent something to route (through the
// tunnel): the session isn't idle.
func (b *Backend) Activity(route string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active == nil {
		b.active = map[string]time.Time{}
	}
	b.active[route] = time.Now()
}

// Reap ends sessions past their idle timeout, and cleans up those whose pod
// has ended on its own (its wall time, or it exited or failed), returning
// what to report to the hub for each. Sessions with no activity since this
// agent started count as idle from then, never earlier.
func (b *Backend) Reap(ctx context.Context) ([]api.EndedSession, error) {
	now := time.Now()
	b.mu.Lock()
	if b.started.IsZero() {
		b.started = now
	}
	started := b.started
	b.mu.Unlock()
	nss, err := b.Kube.CoreV1().Namespaces().List(ctx, metav1.ListOptions{LabelSelector: "public-pool.io/sessions=true"})
	if err != nil {
		return nil, err
	}
	out, err := b.reapMachines(ctx, now, started)
	if err != nil && b.Log != nil {
		// The other sessions' limits still count.
		b.Log.Warn("checking the machines' time limits", "err", err)
	}
	for _, ns := range nss.Items {
		pods, err := b.Kube.CoreV1().Pods(ns.Name).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/component=session"})
		if err != nil {
			return out, err
		}
		for _, p := range pods.Items {
			route, order := p.Labels["public-pool.io/route"], p.Labels["public-pool.io/work-order"]
			if route == "" || order == "" || p.DeletionTimestamp != nil {
				continue
			}
			var st api.WorkOrderStatus
			switch {
			case p.Status.Phase == corev1.PodFailed && p.Status.Reason == "DeadlineExceeded":
				limit := "its limit"
				if p.Spec.ActiveDeadlineSeconds != nil {
					limit = durations.Format(time.Duration(*p.Spec.ActiveDeadlineSeconds) * time.Second)
				}
				st = api.WorkOrderStatus{State: "stopped", Reason: "MaxLifetime", Message: "the session reached the longest it may run here (" + limit + ")"}
			case p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded:
				st = api.WorkOrderStatus{State: "failed", Reason: "Exited", Message: "the session's interface exited (" + string(p.Status.Phase) + ")"}
			default:
				secs, err := strconv.ParseInt(p.Annotations[IdleAnnotation], 10, 64)
				if err != nil || secs <= 0 {
					continue
				}
				idle := time.Duration(secs) * time.Second
				last := started
				if p.Status.StartTime != nil && p.Status.StartTime.After(last) {
					last = p.Status.StartTime.Time
				}
				b.mu.Lock()
				if t, ok := b.active[route]; ok && t.After(last) {
					last = t
				}
				b.mu.Unlock()
				if now.Sub(last) < idle {
					continue
				}
				st = api.WorkOrderStatus{State: "stopped", Reason: "IdleTimeout", Message: "the session was stopped after " + durations.Format(idle) + " with nothing sent to it"}
			}
			if err := b.remove(ctx, ns.Name, route); err != nil {
				return out, err
			}
			out = append(out, api.EndedSession{OrderID: order, Status: st})
		}
	}
	return out, nil
}

// discard removes a session that failed to start: its order has ended, so its
// pod must not go on counting against the person's quota. When the agent
// itself is stopping, the failure may never reach the hub, so the pod stays
// for Reap, which reports how the session ended.
func (b *Backend) discard(ctx context.Context, ns, route string) {
	if ctx.Err() != nil {
		return
	}
	if err := b.remove(ctx, ns, route); err != nil && b.Log != nil {
		b.Log.Warn("couldn't remove a session that failed to start; it stays until it's reaped", "namespace", ns, "route", route, "err", err)
	}
}

// remove deletes a session's pod and Service in ns.
func (b *Backend) remove(ctx context.Context, ns, route string) error {
	name := objectName(route)
	bg := metav1.DeletePropagationBackground
	for _, err := range []error{
		b.Kube.CoreV1().Pods(ns).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &bg}),
		b.Kube.CoreV1().Services(ns).Delete(ctx, name, metav1.DeleteOptions{}),
	} {
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	b.forget(route)
	return nil
}

func (b *Backend) forget(route string) {
	b.mu.Lock()
	delete(b.routes, route)
	delete(b.active, route)
	b.mu.Unlock()
}
