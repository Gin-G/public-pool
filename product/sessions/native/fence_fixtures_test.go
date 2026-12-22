// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package native

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	engineconfig "github.com/Gin-G/public-pool/engine/config"
	"github.com/Gin-G/public-pool/engine/homefiles"
)

// TestFenceFixtures writes, as YAML, exactly what the agent creates for a
// session (namespace, binding, quota, NetworkPolicy, pods with and without a
// GPU, Service), so deploy/k3s-local/fence.sh can check the chart's admission
// fence admits them on a real API server and refuses every variation that
// escapes (ADR-0028 §2). Runs only with PP_FENCE_FIXTURES=<dir>. The settings
// match deploy/k3s-local/fence-values.yaml.
func TestFenceFixtures(t *testing.T) {
	dir := os.Getenv("PP_FENCE_FIXTURES")
	if dir == "" {
		t.Skip("PP_FENCE_FIXTURES not set")
	}
	b, kube := backend(t)
	ctx := context.Background()
	b.SessionClusterRole, b.AgentSA = "pp-public-pool-session", "pp-public-pool-agent"
	b.AgentPodLabels = map[string]string{"app.kubernetes.io/component": "agent", "app.kubernetes.io/instance": "pp"}
	b.Network.AllowedNetworks = []engineconfig.AllowedNetwork{{Name: "login", CIDR: "128.117.0.0/24", Ports: []engineconfig.NetworkPort{{Port: 22}}}}
	b.Network.HubAllowedWithin = []string{"140.172.0.0/16"}
	b.Sessions.MaxLifetime = "3d"
	b.Sessions.AllowedRegistries = []string{"quay.io/jupyter", "docker.io/codercom/code-server", "docker.io/tsl0922/ttyd"}
	b.Sessions.RequireDigest = true
	b.Sessions.ImagePins, b.Sessions.PinnedOnly = []string{"quay.io/jupyter/minimal-notebook:lab-4.6.5@sha256:5555555555555555555555555555555555555555555555555555555555555555"}, true
	b.Capacity.Limits = engineconfig.SizeLimits{MaxCPU: "8", MaxMemory: "32Gi", MaxEphemeralStorage: "50Gi", MaxGPUs: 1,
		GPUResources: []string{"nvidia.com/gpu"}, NodeSelectorKeys: []string{"nvidia.com/gpu.product"}}
	gpu := &engineconfig.Flavor{Name: "gpu", CPU: "4", Memory: "16Gi", EphemeralStorage: "20Gi",
		GPU: engineconfig.GPU{Count: 1, ResourceName: "nvidia.com/gpu"}, NodeSelector: map[string]string{"nvidia.com/gpu.product": "A100"}}
	const ns = "pp-s-jane"
	for _, c := range []struct {
		file, route string
		size        *engineconfig.Flavor
	}{{"pod", "cpucpucpucpucpuc", nil}, {"pod-gpu", "gpugpugpugpugpug", gpu}} {
		markReady(t, kube, ns, "s-"+c.route)
		if st := b.Handle(ctx, order("session.v1", c.route, "jane-sub", SessionPayload{Template: jupyter, Size: c.size,
			Files: []homefiles.File{{Path: ".bashrc", Content: "alias ll='ls -l'\n"}}})); st.State != "running" {
			t.Fatalf("%+v", st)
		}
		p, _ := kube.CoreV1().Pods(ns).Get(ctx, "s-"+c.route, metav1.GetOptions{})
		p.Status = corev1.PodStatus{}
		writeFixture(t, dir, c.file, "v1", "Pod", p)
		if c.size == nil {
			s, _ := kube.CoreV1().Services(ns).Get(ctx, "s-"+c.route, metav1.GetOptions{})
			s.Spec.ClusterIP, s.Spec.ClusterIPs = "", nil
			writeFixture(t, dir, "service", "v1", "Service", s)
		}
	}
	n, _ := kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
	writeFixture(t, dir, "namespace", "v1", "Namespace", n)
	rb, _ := kube.RbacV1().RoleBindings(ns).Get(ctx, "public-pool-agent", metav1.GetOptions{})
	writeFixture(t, dir, "rolebinding", "rbac.authorization.k8s.io/v1", "RoleBinding", rb)
	q, _ := kube.CoreV1().ResourceQuotas(ns).Get(ctx, "sessions", metav1.GetOptions{})
	writeFixture(t, dir, "quota", "v1", "ResourceQuota", q)
	// With a network the hub's console added, inside hubAllowedWithin.
	np, err := b.networkPolicy(ns, []engineconfig.AllowedNetwork{{Name: "hub", CIDR: "140.172.10.0/24"}})
	if err != nil {
		t.Fatal(err)
	}
	np.Namespace = ns
	writeFixture(t, dir, "networkpolicy", "networking.k8s.io/v1", "NetworkPolicy", np)
}

func writeFixture(t *testing.T, dir, name, apiVersion, kind string, o metav1.Object) {
	t.Helper()
	o.SetResourceVersion("")
	o.SetUID("")
	o.SetCreationTimestamp(metav1.Time{})
	o.SetManagedFields(nil)
	j, err := yaml.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := yaml.Unmarshal(j, &m); err != nil {
		t.Fatal(err)
	}
	m["apiVersion"], m["kind"] = apiVersion, kind
	delete(m, "status")
	b, err := yaml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".yaml"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}
