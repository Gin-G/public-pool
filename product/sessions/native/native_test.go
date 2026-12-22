// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package native

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/Gin-G/public-pool/engine/api"
	engineconfig "github.com/Gin-G/public-pool/engine/config"
	productconfig "github.com/Gin-G/public-pool/product/config"
	"github.com/Gin-G/public-pool/product/identity"
	"github.com/Gin-G/public-pool/product/identity/static"
)

const idMap = `apiVersion: public-pool.io/v1alpha1
kind: StaticIdentityMap
version: "t1"
uidFloor: 1000
users:
  - { sub: jane-sub, username: jane, uid: 20001, gid: 20001, supplementalGroups: [30010] }
groups:
  - { name: jane, gid: 20001 }
  - { name: lab, gid: 30010 }
`

var (
	jupyter = SessionTemplate{Name: "jupyterlab", Kind: "jupyterlab", Image: "quay.io/jupyter/minimal-notebook:lab-4.6.6@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Title: "JupyterLab"}
	// The site's own terminal (productconfig.DefaultTemplates): the agent
	// runs its own definition whatever image an order names for it.
	terminal = SessionTemplate{Name: "terminal", Kind: "terminal", Image: "docker.io/tsl0922/ttyd:1.7.8@sha256:07b31849387b0824f3e6fbf7932ea9923a64fb10335a1451e205d42433666d07", Title: "Terminal"}
)

func backend(t *testing.T) (*Backend, *fake.Clientset) {
	kube := fake.NewClientset()
	// Like the real cluster for the agent: it has rights only in namespaces it
	// set up, so a delete in a namespace that doesn't exist is forbidden, not
	// "not found".
	kube.PrependReactor("delete", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		ns := a.GetNamespace()
		if ns == "" {
			return false, nil, nil
		}
		if _, err := kube.Tracker().Get(corev1.SchemeGroupVersion.WithResource("namespaces"), "", ns); err != nil {
			return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", fmt.Errorf("no rights in %s", ns))
		}
		return false, nil, nil
	})
	m, err := static.Parse([]byte(idMap))
	if err != nil {
		t.Fatal(err)
	}
	prov, err := static.New(m, static.Options{UIDFloor: 1000})
	if err != nil {
		t.Fatal(err)
	}
	b := &Backend{
		Kube: kube, SystemNamespace: "public-pool", SessionPrefix: "pp-s-", SessionClusterRole: "pp-session",
		AgentSA: "pp-agent", AgentPodLabels: map[string]string{"app.kubernetes.io/component": "agent"},
		Sessions: productconfig.Defaults().PublicPool.Sessions,
		Capacity: engineconfig.Capacity{MaxSessionsPerUser: 2, Flavors: []engineconfig.Flavor{{Name: "small", CPU: "1", Memory: "2Gi", EphemeralStorage: "5Gi"}}},
		Network:  engineconfig.Defaults().Platform.NetworkPolicy.Sessions,
		Identity: func(context.Context) (identity.Provider, error) { return prov, nil },
		Preflight: func(context.Context) (*api.PreflightSummary, error) {
			return &api.PreflightSummary{Phase: "Ready", ObservedAt: time.Now()}, nil
		},
		AgentVersion: "test", Log: slog.New(slog.NewTextHandler(io.Discard, nil)), StartTimeout: 5 * time.Second,
	}
	return b, kube
}

// markReady plays the kubelet: the pod becomes Ready.
func markReady(t *testing.T, kube *fake.Clientset, ns, name string) {
	go func() {
		ctx := context.Background()
		for i := 0; i < 100; i++ {
			p, err := kube.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
			if err == nil {
				p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
				_, _ = kube.CoreV1().Pods(ns).UpdateStatus(ctx, p, metav1.UpdateOptions{})
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
}

func order(typ, route, owner string, payload any) api.WorkOrder {
	b, _ := json.Marshal(payload)
	return api.WorkOrder{ID: "wo-1", Type: typ, RouteID: route, Owner: owner, Payload: b}
}

func TestStartAndStop(t *testing.T) {
	b, kube := backend(t)
	ctx := context.Background()
	route := "abcdefghijklmnop"
	ns := "pp-s-jane" // named after her account here (static map: jane)
	markReady(t, kube, ns, "s-"+route)

	st := b.Handle(ctx, order("session.v1", route, "jane-sub", SessionPayload{Template: jupyter, Flavor: "small", Owner: SessionOwner{Email: "jane@uni.example"}}))
	if st.State != "running" {
		t.Fatalf("start: %+v", st)
	}
	n, _ := kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
	if n.Labels["pod-security.kubernetes.io/enforce"] != "restricted" || n.Labels["public-pool.io/sessions"] != "true" ||
		n.Labels["public-pool.io/user"] != "jane" || n.Labels["public-pool.io/owner"] != ownerID("jane-sub") ||
		n.Annotations["public-pool.io/email"] != "jane@uni.example" || n.Annotations["public-pool.io/subject"] != "jane-sub" ||
		n.Annotations["public-pool.io/uid"] != "20001" {
		t.Fatalf("namespace: %s %v %v", ns, n.Labels, n.Annotations)
	}
	if rb, err := kube.RbacV1().RoleBindings(ns).Get(ctx, "public-pool-agent", metav1.GetOptions{}); err != nil || rb.RoleRef.Name != "pp-session" {
		t.Fatalf("role binding: %v", err)
	}
	if q, err := kube.CoreV1().ResourceQuotas(ns).Get(ctx, "sessions", metav1.GetOptions{}); err != nil || q.Spec.Hard.Pods().Value() != 2 {
		t.Fatalf("quota: %v", err)
	}
	np, err := kube.NetworkingV1().NetworkPolicies(ns).Get(ctx, "sessions", metav1.GetOptions{})
	if err != nil || len(np.Spec.Ingress) != 1 || np.Spec.Ingress[0].From[0].PodSelector.MatchLabels["app.kubernetes.io/component"] != "agent" {
		t.Fatalf("network policy: %v", err)
	}
	p, _ := kube.CoreV1().Pods(ns).Get(ctx, "s-"+route, metav1.GetOptions{})
	sc := p.Spec.SecurityContext
	c := p.Spec.Containers[0]
	if sc.SupplementalGroupsPolicy == nil || *sc.SupplementalGroupsPolicy != corev1.SupplementalGroupsPolicyStrict {
		t.Fatalf("supplementalGroupsPolicy: %v", sc.SupplementalGroupsPolicy)
	}
	if *sc.RunAsUser != 20001 || *sc.RunAsGroup != 20001 || !*sc.RunAsNonRoot || *p.Spec.AutomountServiceAccountToken ||
		c.Image != jupyter.Image || *c.SecurityContext.AllowPrivilegeEscalation ||
		c.Resources.Limits.Memory().String() != "2Gi" || c.Command[0] != "jupyter" {
		t.Fatalf("pod: %+v %+v", sc, c)
	}
	// The person's own name and groups in /etc/passwd and /etc/group.
	if len(p.Spec.InitContainers) != 1 || p.Spec.InitContainers[0].Image != c.Image {
		t.Fatalf("names init container: %+v", p.Spec.InitContainers)
	}
	// No GPU asked for: none reachable, whatever the image's own environment
	// says, in either container (ADR-0028 §6).
	for _, ct := range append(p.Spec.InitContainers, p.Spec.Containers...) {
		if !slices.ContainsFunc(ct.Env, func(e corev1.EnvVar) bool { return e.Name == "NVIDIA_VISIBLE_DEVICES" && e.Value == "void" }) {
			t.Fatalf("%s: NVIDIA_VISIBLE_DEVICES isn't void: %+v", ct.Name, ct.Env)
		}
	}
	env := map[string]string{}
	for _, e := range p.Spec.InitContainers[0].Env {
		env[e.Name] = e.Value
	}
	if env["PP_USER"] != "jane" || env["PP_UID"] != "20001" || env["PP_GIDS"] != "20001 30010" ||
		env["PP_GROUPS"] != "jane:x:20001:\nlab:x:30010:jane\n" {
		t.Fatalf("names env: %v", env)
	}
	mounted := map[string]bool{}
	for _, m := range c.VolumeMounts {
		mounted[m.MountPath] = m.ReadOnly
	}
	if !mounted["/etc/passwd"] || !mounted["/etc/group"] {
		t.Fatalf("passwd/group not mounted read-only: %v", c.VolumeMounts)
	}
	if addr, err := b.Resolve(ctx, route); err != nil || addr != "s-"+route+"."+ns+".svc:8888" {
		t.Fatalf("resolve: %q %v", addr, err)
	}
	// After an agent restart (empty cache), the route is found again.
	b.routes = nil
	if addr, err := b.Resolve(ctx, route); err != nil || !strings.HasSuffix(addr, ":8888") {
		t.Fatalf("resolve after restart: %q %v", addr, err)
	}

	if st := b.Handle(ctx, order("session-stop.v1", "", "jane-sub", StopPayload{RouteID: route})); st.State != "stopped" {
		t.Fatalf("stop: %+v", st)
	}
	if _, err := kube.CoreV1().Pods(ns).Get(ctx, "s-"+route, metav1.GetOptions{}); err == nil {
		t.Fatal("pod still there")
	}
	if _, err := b.Resolve(ctx, route); err == nil {
		t.Fatal("route still resolves")
	}
}

func TestRefusals(t *testing.T) {
	b, _ := backend(t)
	// Console templates only from this site's ttyd, pinned (ADR-0034).
	b.Sessions.AllowedRegistries = []string{"docker.io/tsl0922/ttyd"}
	b.Sessions.RequireDigest = true
	console := func(kind, image string) SessionTemplate {
		return SessionTemplate{Name: "mine", Kind: kind, Image: image, Title: "Mine"}
	}
	ctx := context.Background()
	for name, c := range map[string]struct {
		o      api.WorkOrder
		reason string
	}{
		"unmapped user":         {order("session.v1", "abcdefghijklmnop", "stranger", SessionPayload{Template: terminal, Flavor: "small"}), "Unmapped"},
		"interface not offered": {order("session.v1", "abcdefghijklmnop", "jane-sub", SessionPayload{Template: console("rstudio", "docker.io/tsl0922/ttyd@sha256:"+strings.Repeat("a", 64))}), "InterfaceNotOffered"},
		"unknown flavor":        {order("session.v1", "abcdefghijklmnop", "jane-sub", SessionPayload{Template: terminal, Flavor: "huge"}), "FlavorNotOffered"},
		// Console templates: the site's registries, and pinned images only.
		"registry not allowed":  {order("session.v1", "abcdefghijklmnop", "jane-sub", SessionPayload{Template: console("terminal", "evil.example/ttyd:1"), Flavor: "small"}), "ImageNotAllowed"},
		"unpinned image":        {order("session.v1", "abcdefghijklmnop", "jane-sub", SessionPayload{Template: console("terminal", "docker.io/tsl0922/ttyd:latest"), Flavor: "small"}), "ImageNotAllowed"},
		"other docker hub repo": {order("session.v1", "abcdefghijklmnop", "jane-sub", SessionPayload{Template: console("terminal", "docker.io/someone/miner:1"), Flavor: "small"}), "ImageNotAllowed"},
		"web port below 1024":   {order("session.v1", "abcdefghijklmnop", "jane-sub", SessionPayload{Template: SessionTemplate{Name: "app", Kind: "web", Image: "docker.io/tsl0922/ttyd@sha256:" + strings.Repeat("a", 64), Port: 80}, Flavor: "small"}), "BadTemplate"},
		"no template":           {order("session.v1", "abcdefghijklmnop", "jane-sub", map[string]string{"interface": "terminal"}), "InterfaceNotOffered"},
		"unknown type":          {order("exec.v1", "", "jane-sub", map[string]string{}), "UnknownType"},
	} {
		if st := b.Handle(ctx, c.o); st.State != "failed" || st.Reason != c.reason {
			t.Errorf("%s: %+v", name, st)
		}
	}
	// Console templates off: only the site's own run.
	b.Sessions.Console.Enabled = false
	if st := b.Handle(ctx, order("session.v1", "abcdefghijklmnop", "jane-sub", SessionPayload{Template: jupyter, Flavor: "small"})); st.Reason != "TemplateNotOffered" {
		t.Fatalf("console off: %+v", st)
	}
	// Console kinds: only those listed.
	b.Sessions.Console = productconfig.ConsoleTemplates{Enabled: true, Kinds: []string{"web"}}
	if st := b.Handle(ctx, order("session.v1", "abcdefghijklmnop", "jane-sub", SessionPayload{Template: jupyter, Flavor: "small"})); st.Reason != "InterfaceNotOffered" {
		t.Fatalf("console kinds: %+v", st)
	}
}

// ADR-0034: the site's own template runs as the site wrote it, whatever the
// order says about its kind or image, and from any registry.
func TestOwnTemplateWins(t *testing.T) {
	b, kube := backend(t)
	ctx := context.Background()
	b.Sessions.AllowedRegistries = []string{} // no console templates' images
	b.Sessions.RequireDigest = true
	b.Sessions.Templates = append(b.Sessions.Templates, productconfig.Template{Name: "games", Kind: "web", Title: "Games",
		Image: "registry.example.org/arcade:2", Port: 8000})
	route := "abcdefghijklmnop"
	markReady(t, kube, "pp-s-jane", "s-"+route)
	forged := SessionTemplate{Name: "games", Kind: "jupyterlab", Image: "evil.example/miner@sha256:" + strings.Repeat("b", 64)}
	st := b.Handle(ctx, order("session.v1", route, "jane-sub", SessionPayload{Template: forged, Flavor: "small"}))
	if st.State != "running" || !st.StripPrefix {
		t.Fatalf("start: %+v", st)
	}
	p, _ := kube.CoreV1().Pods("pp-s-jane").Get(ctx, "s-"+route, metav1.GetOptions{})
	c := p.Spec.Containers[0]
	if c.Image != "registry.example.org/arcade:2" || c.Ports[0].ContainerPort != 8000 || c.Command != nil {
		t.Fatalf("ran %s on %v (cmd %v), not the site's own template", c.Image, c.Ports, c.Command)
	}
	svc, _ := kube.CoreV1().Services("pp-s-jane").Get(ctx, "s-"+route, metav1.GetOptions{})
	if svc.Spec.Ports[0].Port != 8000 {
		t.Fatalf("service port: %v", svc.Spec.Ports)
	}
}

func TestOffer(t *testing.T) {
	b, _ := backend(t)
	b.Sessions.Templates = append(b.Sessions.Templates,
		productconfig.Template{Name: "broken", Kind: "web", Image: "x/y:1", Port: 80}, // bad port: not offered
		productconfig.Template{Name: "r", Kind: "rstudio", Image: "x/r:1"})            // a kind this agent doesn't run
	raw, err := b.Offer(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var o offer
	if err := json.Unmarshal(raw, &o); err != nil {
		t.Fatal(err)
	}
	// The default desktop names no image outside the chart (images.desktop).
	var names []string
	for _, x := range o.Templates {
		names = append(names, x.Name)
	}
	if o.Phase != "Ready" || !slices.Equal(o.Kinds, []string{"codeServer", "terminal", "desktop", "jupyterlab", "web"}) ||
		!slices.Equal(names, []string{"code-server", "terminal"}) || !o.Console.Enabled || o.Console.Kinds == nil ||
		!slices.Equal(o.AllowedRegistries, []string{"*"}) || len(o.Interfaces) != 5 || len(o.Flavors) != 1 || o.MaxSessionsPerUser != 2 {
		t.Fatalf("offer: %+v", o)
	}
}

func TestNamespaceNames(t *testing.T) {
	b, kube := backend(t)
	ctx := context.Background()
	if got := b.Namespace("J.Doe", "x"); got != "pp-s-j-doe" {
		t.Fatalf("readable: %s", got)
	}
	if got := b.Namespace("", "x"); got != b.legacyNamespace("x") {
		t.Fatalf("no username: %s", got)
	}
	// Someone else already has pp-s-jane: never reuse it.
	if _, err := kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "pp-s-jane",
		Labels: map[string]string{"public-pool.io/sessions": "true", "public-pool.io/owner": ownerID("other")}}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	ns, err := b.ensureNamespace(ctx, "pp-s-jane", "jane-sub", identity.SiteIdentity{Username: "jane", UID: 20001}, "", testPolicy(t, b))
	if err != nil || ns != "pp-s-jane-"+ownerID("jane-sub") {
		t.Fatalf("clash: %s %v", ns, err)
	}
	// Hers now: reused on the next launch.
	if again, err := b.ensureNamespace(ctx, "pp-s-jane", "jane-sub", identity.SiteIdentity{Username: "jane", UID: 20001}, "", testPolicy(t, b)); err != nil || again != ns {
		t.Fatalf("reuse: %s %v", again, err)
	}
}

func TestHubSizes(t *testing.T) {
	b, kube := backend(t)
	ctx := context.Background()
	b.Capacity.Limits = engineconfig.SizeLimits{MaxCPU: "8", MaxMemory: "32Gi", MaxEphemeralStorage: "50Gi", MaxGPUs: 1,
		GPUResources: []string{"nvidia.com/gpu"}, NodeSelectorKeys: []string{"nvidia.com/gpu.product"}}
	gpu := &engineconfig.Flavor{Name: "gpu", CPU: "4", Memory: "16Gi", EphemeralStorage: "20Gi",
		GPU: engineconfig.GPU{Count: 1, ResourceName: "nvidia.com/gpu"}, NodeSelector: map[string]string{"nvidia.com/gpu.product": "A100"}}
	route := "gpugpugpugpugpug"
	ns := "pp-s-jane"
	markReady(t, kube, ns, "s-"+route)
	st := b.Handle(ctx, order("session.v1", route, "jane-sub", SessionPayload{Template: jupyter, Size: gpu}))
	if st.State != "running" {
		t.Fatalf("start: %+v", st)
	}
	p, _ := kube.CoreV1().Pods(ns).Get(ctx, "s-"+route, metav1.GetOptions{})
	c := p.Spec.Containers[0]
	if q := c.Resources.Limits[corev1.ResourceName("nvidia.com/gpu")]; q.Value() != 1 || c.Resources.Limits.Cpu().String() != "4" ||
		p.Spec.NodeSelector["nvidia.com/gpu.product"] != "A100" || len(p.Spec.Tolerations) != 1 || p.Spec.Tolerations[0].Key != "nvidia.com/gpu" {
		t.Fatalf("gpu pod: %+v %+v %+v", c.Resources, p.Spec.NodeSelector, p.Spec.Tolerations)
	}
	// With a GPU, the device plugin picks the devices.
	if slices.ContainsFunc(c.Env, func(e corev1.EnvVar) bool { return e.Name == "NVIDIA_VISIBLE_DEVICES" }) {
		t.Fatalf("gpu pod sets NVIDIA_VISIBLE_DEVICES: %+v", c.Env)
	}
	// Over the site's limits: refused, whatever the hub sent.
	big := *gpu
	big.GPU.Count = 4
	if st := b.Handle(ctx, order("session.v1", "bigbigbigbigbigb", "jane-sub", SessionPayload{Template: jupyter, Size: &big})); st.Reason != "SizeNotAllowed" {
		t.Fatalf("over limits: %+v", st)
	}
}

func TestOfferCapacity(t *testing.T) {
	b, kube := backend(t)
	ctx := context.Background()
	b.Capacity.ReportNodes = true
	node := func(name string, ready, cordoned bool, gpus int64) *corev1.Node {
		st := corev1.ConditionFalse
		if ready {
			st = corev1.ConditionTrue
		}
		alloc := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("8"), corev1.ResourceMemory: resource.MustParse("32Gi")}
		if gpus > 0 {
			alloc["nvidia.com/gpu"] = *resource.NewQuantity(gpus, resource.DecimalSI)
		}
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.NodeSpec{Unschedulable: cordoned},
			Status: corev1.NodeStatus{Allocatable: alloc, Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: st}}}}
	}
	for _, n := range []*corev1.Node{node("a", true, false, 0), node("b", true, false, 2), node("down", false, false, 4), node("cordoned", true, true, 4)} {
		if _, err := kube.CoreV1().Nodes().Create(ctx, n, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := b.Offer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var o offer
	if err := json.Unmarshal(raw, &o); err != nil {
		t.Fatal(err)
	}
	if c := o.Capacity; c == nil || c.Nodes != 2 || c.CPU != "16" || c.Memory != "64Gi" || c.GPUs["nvidia.com/gpu"] != 2 {
		t.Fatalf("capacity: %+v", o.Capacity)
	}
	b.Capacity.ReportNodes = false
	raw, _ = b.Offer(ctx)
	if strings.Contains(string(raw), `"capacity"`) {
		t.Fatal("capacity reported while turned off")
	}
}

func testPolicy(t *testing.T, b *Backend) *networkingv1.NetworkPolicy {
	t.Helper()
	p, err := b.networkPolicy("", nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Sessions reach the cluster DNS, the public internet minus every private and
// reserved range, and allowed networks; hub-set networks must be inside the
// site's hubAllowedWithin and never contain a cluster address (ADR-0023).
func TestSessionNetworks(t *testing.T) {
	b, kube := backend(t)
	ctx := context.Background()
	b.Network.AllowedNetworks = []engineconfig.AllowedNetwork{{Name: "hpc-login", CIDR: "10.20.0.0/24", Ports: []engineconfig.NetworkPort{{Port: 22}}}}
	b.Network.HubAllowedWithin = []string{"10.30.0.0/16"}
	b.ClusterAddrs = func(context.Context) []netip.Addr { return []netip.Addr{netip.MustParseAddr("10.42.0.7")} }
	route := "netnetnetnetnetn"
	markReady(t, kube, "pp-s-jane", "s-"+route)
	hub := []engineconfig.AllowedNetwork{{Name: "lab", CIDR: "10.30.1.0/24", Ports: []engineconfig.NetworkPort{{Port: 443}}}}
	if st := b.Handle(ctx, order("session.v1", route, "jane-sub", SessionPayload{Template: jupyter, Flavor: "small", Networks: hub})); st.State != "running" {
		t.Fatalf("start: %+v", st)
	}
	np, err := kube.NetworkingV1().NetworkPolicies("pp-s-jane").Get(ctx, "sessions", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	eg := np.Spec.Egress
	if len(eg) != 4 {
		t.Fatalf("want dns, internet, site, hub rules; got %d: %+v", len(eg), eg)
	}
	if eg[0].To[0].PodSelector.MatchLabels["k8s-app"] != "kube-dns" || eg[0].To[0].NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "kube-system" {
		t.Fatalf("dns rule: %+v", eg[0])
	}
	v4 := eg[1].To[0].IPBlock
	for _, want := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "169.254.0.0/16"} {
		if !slicesContains(v4.Except, want) {
			t.Fatalf("internet rule doesn't deny %s: %v", want, v4.Except)
		}
	}
	if eg[1].To[1].IPBlock.CIDR != "::/0" || !slicesContains(eg[1].To[1].IPBlock.Except, "fc00::/7") {
		t.Fatalf("ipv6 rule: %+v", eg[1].To[1])
	}
	if eg[2].To[0].IPBlock.CIDR != "10.20.0.0/24" || eg[2].Ports[0].Port.IntVal != 22 || *eg[2].Ports[0].Protocol != corev1.ProtocolTCP {
		t.Fatalf("site network: %+v", eg[2])
	}
	if eg[3].To[0].IPBlock.CIDR != "10.30.1.0/24" {
		t.Fatalf("hub network: %+v", eg[3])
	}
	refused := []struct {
		why    string
		within []string
		net    engineconfig.AllowedNetwork
	}{
		{"outside hubAllowedWithin", []string{"10.30.0.0/16"}, engineconfig.AllowedNetwork{Name: "x", CIDR: "10.31.0.0/24"}},
		{"contains the cluster", []string{"10.0.0.0/8"}, engineconfig.AllowedNetwork{Name: "x", CIDR: "10.42.0.0/16"}},
		{"metadata", []string{"169.254.0.0/16"}, engineconfig.AllowedNetwork{Name: "x", CIDR: "169.254.169.254/32"}},
		{"no hubAllowedWithin", nil, engineconfig.AllowedNetwork{Name: "x", CIDR: "10.30.1.0/24"}},
	}
	for _, c := range refused {
		b.Network.HubAllowedWithin = c.within
		o := order("session.v1", "refusedrefusedrr", "jane-sub", SessionPayload{Template: jupyter, Flavor: "small", Networks: []engineconfig.AllowedNetwork{c.net}})
		if st := b.Handle(ctx, o); st.Reason != "NetworkNotAllowed" {
			t.Fatalf("%s: %+v", c.why, st)
		}
	}
	// The site closes the internet: the next launch updates the policy.
	b.Network.Internet = false
	route2 := "net2net2net2net2"
	markReady(t, kube, "pp-s-jane", "s-"+route2)
	if st := b.Handle(ctx, order("session.v1", route2, "jane-sub", SessionPayload{Template: jupyter, Flavor: "small"})); st.State != "running" {
		t.Fatalf("start: %+v", st)
	}
	np, _ = kube.NetworkingV1().NetworkPolicies("pp-s-jane").Get(ctx, "sessions", metav1.GetOptions{})
	if len(np.Spec.Egress) != 2 || np.Spec.Egress[1].To[0].IPBlock.CIDR != "10.20.0.0/24" {
		t.Fatalf("after closing the internet: %+v", np.Spec.Egress)
	}
}

func slicesContains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestDesktop(t *testing.T) {
	b, kube := backend(t)
	ctx := context.Background()
	const img = "ghcr.io/gin-g/public-pool-desktop@sha256:ed478d4a84d430fee9f2e644dba157fddb2eea07cb6c61bd6aed5a7e96495f64"
	b.Sessions.Templates[2].Image = img // the chart fills it from images.desktop
	route := "desktopdesktopde"
	ns := "pp-s-jane"
	markReady(t, kube, ns, "s-"+route)
	st := b.Handle(ctx, order("session.v1", route, "jane-sub", SessionPayload{Template: SessionTemplate{Name: "desktop"}, Flavor: "small"}))
	if st.State != "running" || !st.StripPrefix {
		t.Fatalf("start: %+v", st)
	}
	p, _ := kube.CoreV1().Pods(ns).Get(ctx, "s-"+route, metav1.GetOptions{})
	c := p.Spec.Containers[0]
	// The image's own entrypoint (Xvnc, XFCE, noVNC) on 6080, as the
	// person, without privilege.
	if c.Image != img || c.Command != nil || c.Ports[0].ContainerPort != 6080 ||
		*p.Spec.SecurityContext.RunAsNonRoot != true || *c.SecurityContext.AllowPrivilegeEscalation || c.SecurityContext.Capabilities.Drop[0] != "ALL" {
		t.Fatalf("desktop pod: image=%s cmd=%v ports=%v", c.Image, c.Command, c.Ports)
	}
}

// Nothing launches unless the site's preflight is Ready, whatever the hub
// sends; the refusal names the checks to fix (ADR-0023 §2).
func TestLaunchNeedsReadyPreflight(t *testing.T) {
	b, kube := backend(t)
	ctx := context.Background()
	phase := "Degraded"
	runs := 0
	b.Preflight = func(context.Context) (*api.PreflightSummary, error) {
		runs++
		return &api.PreflightSummary{Phase: phase, ObservedAt: time.Now(), Checks: []api.PreflightCheck{
			{ID: "PF-K8S-VERSION", Result: "pass", Reason: "Supported"},
			{ID: "PF-NETPOL-ENFORCED", Result: "fail", Reason: "NotEnforced"},
			{ID: "PF-SESSION-EGRESS", Result: "skipped", Reason: "SkippedByAdmin"},
		}}, nil
	}
	launch := func() api.WorkOrderStatus {
		return b.Handle(ctx, order("session.v1", "abcdefghijklmnop", "jane-sub", SessionPayload{Template: terminal, Flavor: "small"}))
	}
	st := launch()
	if st.State != "failed" || st.Reason != "SiteNotReady" ||
		!strings.Contains(st.Message, "PF-NETPOL-ENFORCED (NotEnforced)") || !strings.Contains(st.Message, "PF-SESSION-EGRESS (SkippedByAdmin)") ||
		strings.Contains(st.Message, "PF-K8S-VERSION") {
		t.Fatalf("degraded site launched or said too little: %+v", st)
	}
	if nss, _ := kube.CoreV1().Namespaces().List(ctx, metav1.ListOptions{}); len(nss.Items) != 0 {
		t.Fatalf("a refused launch created namespaces: %v", nss.Items)
	}
	// The offer says why, with reason codes only.
	raw, _ := b.Offer(ctx)
	var o offer
	_ = json.Unmarshal(raw, &o)
	if o.Phase != "Degraded" || len(o.Problems) != 2 || o.Problems[0].ID != "PF-NETPOL-ENFORCED" || o.Problems[0].Reason != "NotEnforced" {
		t.Fatalf("offer problems: %+v", o)
	}
	// NotReady too.
	phase = "NotReady"
	b.checkedAt = time.Time{}
	if st := launch(); st.Reason != "SiteNotReady" {
		t.Fatalf("not ready: %+v", st)
	}
	// While not Ready, preflight is re-run within minutes, not every 15m.
	b.PreflightEvery = time.Hour
	before := runs
	b.checkedAt = time.Now().Add(-notReadyRecheck - time.Second)
	launch()
	if runs != before+1 {
		t.Fatalf("preflight not re-run while not Ready: %d runs", runs-before)
	}
	// Fixed: the next run is Ready and the launch goes ahead.
	phase = "Ready"
	b.checkedAt = time.Time{}
	markReady(t, kube, "pp-s-jane", "s-abcdefghijklmnop")
	if st := launch(); st.State != "running" {
		t.Fatalf("ready site: %+v", st)
	}
	// No preflight result at all (it errored): refused.
	b2, _ := backend(t)
	b2.Preflight = func(context.Context) (*api.PreflightSummary, error) { return nil, fmt.Errorf("boom") }
	if st := b2.Handle(ctx, order("session.v1", "abcdefghijklmnop", "jane-sub", SessionPayload{Template: terminal, Flavor: "small"})); st.Reason != "SiteNotReady" {
		t.Fatalf("no preflight: %+v", st)
	}
}

// ADR-0026, ADR-0034: for console templates, an empty allowlist allows
// nothing and requireDigest refuses tags; the site's own templates run.
func TestImagePolicy(t *testing.T) {
	ctx := context.Background()
	b, kube := backend(t)
	b.Sessions.AllowedRegistries = nil
	if st := b.Handle(ctx, order("session.v1", "abcdefghijklmnop", "jane-sub", SessionPayload{Template: jupyter, Flavor: "small"})); st.Reason != "ImageNotAllowed" {
		t.Fatalf("empty allowlist: %+v", st)
	}
	markReady(t, kube, "pp-s-jane", "s-abcdefghijklmnop")
	if st := b.Handle(ctx, order("session.v1", "abcdefghijklmnop", "jane-sub", SessionPayload{Template: terminal, Flavor: "small"})); st.State != "running" {
		t.Fatalf("own template with an empty allowlist: %+v", st)
	}
	b, _ = backend(t)
	b.Sessions.RequireDigest = true
	tagOnly := jupyter
	tagOnly.Image = "quay.io/jupyter/minimal-notebook:lab-4.6.6"
	if st := b.Handle(ctx, order("session.v1", "abcdefghijklmnop", "jane-sub", SessionPayload{Template: tagOnly, Flavor: "small"})); st.Reason != "ImageNotAllowed" || !strings.Contains(st.Message, "digest") {
		t.Fatalf("requireDigest with a tag: %+v", st)
	}
	raw, _ := b.Offer(ctx)
	if !strings.Contains(string(raw), `"requireDigest":true`) {
		t.Fatalf("offer: %s", raw)
	}
}

// ADR-0032: a site's pin decides the version of a repository it pins,
// whatever digest the hub sends; with pinnedOnly, nothing else runs.
func TestImagePins(t *testing.T) {
	ctx := context.Background()
	const pinned = "docker.io/tsl0922/ttyd:1.7.7@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	b, kube := backend(t)
	b.Sessions.ImagePins = []string{"tsl0922/ttyd:1.7.7@sha256:1111111111111111111111111111111111111111111111111111111111111111"}
	route := "abcdefghijklmnop"
	markReady(t, kube, "pp-s-jane", "s-"+route)
	st := b.Handle(ctx, order("session.v1", route, "jane-sub", SessionPayload{Template: terminal, Flavor: "small"}))
	if st.State != "running" {
		t.Fatalf("start: %+v", st)
	}
	pod, err := kube.CoreV1().Pods("pp-s-jane").Get(ctx, "s-"+route, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := pod.Spec.Containers[0].Image; got != pinned {
		t.Fatalf("ran %s, not the site's pin", got)
	}
	var d map[string]string
	_ = json.Unmarshal(st.Detail, &d)
	if d["image"] != pinned || d["templateImage"] != terminal.Image {
		t.Fatalf("detail: %v", d)
	}
	raw, _ := b.Offer(ctx)
	if !strings.Contains(string(raw), pinned) {
		t.Fatalf("offer doesn't report the pin: %s", raw)
	}

	// pinnedOnly: a repository the site doesn't pin doesn't run.
	b, _ = backend(t)
	b.Sessions.PinnedOnly = true
	b.Sessions.ImagePins = []string{pinned}
	if st := b.Handle(ctx, order("session.v1", "bcdefghijklmnopq", "jane-sub", SessionPayload{Template: jupyter, Flavor: "small"})); st.Reason != "ImageNotPinned" {
		t.Fatalf("pinnedOnly, unpinned repository: %+v", st)
	}
	// A pin without a digest is refused, and nothing launches. (Pins may name
	// any registry: they're the site's own choice, like its templates.)
	b.Sessions.ImagePins = []string{"ghcr.io/evil/ttyd:1"}
	if st := b.Handle(ctx, order("session.v1", "cdefghijklmnopqr", "jane-sub", SessionPayload{Template: terminal, Flavor: "small"})); st.Reason != "ImagePinsInvalid" {
		t.Fatalf("invalid pin: %+v", st)
	}
}

// ADR-0033: the order's timeouts, or the site's caps if stricter, go on the
// pod (wall time as Kubernetes' activeDeadlineSeconds); Reap stops idle
// sessions and reports those that ended on their own.
func TestTimeouts(t *testing.T) {
	ctx := context.Background()
	b, kube := backend(t)
	b.Sessions.MaxLifetime = "12h" // the site's cap
	route := "abcdefghijklmnop"
	markReady(t, kube, "pp-s-jane", "s-"+route)
	st := b.Handle(ctx, order("session.v1", route, "jane-sub", SessionPayload{Template: terminal, Flavor: "small",
		Timeouts: &SessionTimeouts{IdleSeconds: 7200, MaxLifetimeSeconds: 7 * 86400}}))
	if st.State != "running" {
		t.Fatalf("start: %+v", st)
	}
	pod, _ := kube.CoreV1().Pods("pp-s-jane").Get(ctx, "s-"+route, metav1.GetOptions{})
	if pod.Spec.ActiveDeadlineSeconds == nil || *pod.Spec.ActiveDeadlineSeconds != 12*3600 {
		t.Fatalf("wall time: the site's cap is stricter: %v", pod.Spec.ActiveDeadlineSeconds)
	}
	if pod.Annotations[IdleAnnotation] != "7200" {
		t.Fatalf("idle: %v", pod.Annotations)
	}
	raw, _ := b.Offer(ctx)
	if !strings.Contains(string(raw), `"timeoutCaps":{"idleSeconds":0,"maxLifetimeSeconds":43200}`) {
		t.Fatalf("offer: %s", raw)
	}

	// Idle: nothing for over 2h since the pod (and the agent) started.
	long := metav1.NewTime(time.Now().Add(-3 * time.Hour))
	pod.Status.StartTime = &long
	pod.Status.Phase = corev1.PodRunning
	_, _ = kube.CoreV1().Pods("pp-s-jane").UpdateStatus(ctx, pod, metav1.UpdateOptions{})
	b.started = time.Now().Add(-3 * time.Hour)
	b.Activity(route) // ... except the browser just sent something
	if ended, err := b.Reap(ctx); err != nil || len(ended) != 0 {
		t.Fatalf("an active session was reaped: %+v %v", ended, err)
	}
	b.active[route] = time.Now().Add(-121 * time.Minute)
	ended, err := b.Reap(ctx)
	if err != nil || len(ended) != 1 || ended[0].Status.Reason != "IdleTimeout" || ended[0].Status.State != "stopped" || ended[0].OrderID == "" {
		t.Fatalf("idle: %+v %v", ended, err)
	}
	if _, err := kube.CoreV1().Pods("pp-s-jane").Get(ctx, "s-"+route, metav1.GetOptions{}); err == nil {
		t.Fatal("the idle session's pod is still there")
	}

	// Wall time: Kubernetes ended the pod; Reap reports and cleans up.
	route2 := "bcdefghijklmnopq"
	markReady(t, kube, "pp-s-jane", "s-"+route2)
	if st := b.Handle(ctx, order("session.v1", route2, "jane-sub", SessionPayload{Template: terminal, Flavor: "small"})); st.State != "running" {
		t.Fatalf("start: %+v", st)
	}
	pod, _ = kube.CoreV1().Pods("pp-s-jane").Get(ctx, "s-"+route2, metav1.GetOptions{})
	if pod.Annotations[IdleAnnotation] != "" {
		t.Fatal("no idle timeout in the order or the site's chart, yet an annotation")
	}
	pod.Status.Phase, pod.Status.Reason = corev1.PodFailed, "DeadlineExceeded"
	_, _ = kube.CoreV1().Pods("pp-s-jane").UpdateStatus(ctx, pod, metav1.UpdateOptions{})
	ended, err = b.Reap(ctx)
	if err != nil || len(ended) != 1 || ended[0].Status.Reason != "MaxLifetime" || !strings.Contains(ended[0].Status.Message, "12h") {
		t.Fatalf("wall time: %+v %v", ended, err)
	}
	if _, err := kube.CoreV1().Services("pp-s-jane").Get(ctx, "s-"+route2, metav1.GetOptions{}); err == nil {
		t.Fatal("the ended session's Service is still there")
	}
}

// A session that can't start fails with the reason as soon as the kubelet
// gives it, whichever container shows it (the init container runs the same
// image, so it's usually the first), and leaves nothing behind: its pod would
// count against the person's quota.
func TestFailedStart(t *testing.T) {
	waiting := func(reason string) corev1.ContainerStatus {
		return corev1.ContainerStatus{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: "no such image"}}}
	}
	initExited := corev1.ContainerStatus{State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 127}}}
	for _, tc := range []struct {
		name       string
		init, main corev1.ContainerStatus
		reason     string
	}{
		{"init image", waiting("ErrImagePull"), waiting("PodInitializing"), "ErrImagePull"},
		{"init exits", initExited, waiting("PodInitializing"), "SessionExited"},
		{"main image", corev1.ContainerStatus{}, waiting("ImagePullBackOff"), "ImagePullBackOff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, kube := backend(t)
			b.StartTimeout = time.Minute // a StartTimeout here is the bug
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			const ns, name = "pp-s-jane", "s-abcdefghijklmnop"
			go func() { // the kubelet
				for ctx.Err() == nil {
					if p, err := kube.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{}); err == nil {
						p.Status.InitContainerStatuses = []corev1.ContainerStatus{tc.init}
						p.Status.ContainerStatuses = []corev1.ContainerStatus{tc.main}
						_, _ = kube.CoreV1().Pods(ns).UpdateStatus(ctx, p, metav1.UpdateOptions{})
						return
					}
					time.Sleep(20 * time.Millisecond)
				}
			}()
			st := b.Handle(ctx, order("session.v1", "abcdefghijklmnop", "jane-sub", SessionPayload{Template: jupyter, Flavor: "small", Owner: SessionOwner{Email: "jane@example.org"}}))
			if st.State != "failed" || st.Reason != tc.reason {
				t.Fatalf("got %+v, want failed %s", st, tc.reason)
			}
			if _, err := kube.CoreV1().Pods(ns).Get(context.Background(), name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Errorf("the pod is still there (%v)", err)
			}
			if _, err := kube.CoreV1().Services(ns).Get(context.Background(), name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Errorf("the Service is still there (%v)", err)
			}
		})
	}
}

// An agent that stops while a session is starting leaves the pod: its report
// may never reach the hub, and Reap still can say how the session ended.
func TestStoppingAgentKeepsStartingSession(t *testing.T) {
	b, kube := backend(t)
	ctx, cancel := context.WithCancel(context.Background())
	const ns, name = "pp-s-jane", "s-abcdefghijklmnop"
	go func() {
		for i := 0; i < 200; i++ {
			if _, err := kube.CoreV1().Services(ns).Get(context.Background(), name, metav1.GetOptions{}); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		cancel()
	}()
	st := b.Handle(ctx, order("session.v1", "abcdefghijklmnop", "jane-sub", SessionPayload{Template: jupyter, Flavor: "small", Owner: SessionOwner{Email: "jane@example.org"}}))
	if st.Reason != "Cancelled" {
		t.Fatalf("got %+v, want Cancelled", st)
	}
	if _, err := kube.CoreV1().Pods(ns).Get(context.Background(), name, metav1.GetOptions{}); err != nil {
		t.Errorf("the pod is gone: %v", err)
	}
}
