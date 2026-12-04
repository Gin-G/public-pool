// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package preflight

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	authnv1 "k8s.io/api/authentication/v1"
	authzv1 "k8s.io/api/authorization/v1"
	networkingv1 "k8s.io/api/networking/v1"
	storagev1 "k8s.io/api/storage/v1"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextfake "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/fake"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/Gin-G/public-pool-src/engine/config"
)

func fakeEnv(gitVersion string, objs ...runtime.Object) (*Env, *fake.Clientset) {
	kube := fake.NewClientset(objs...)
	kube.Discovery().(*fakediscovery.FakeDiscovery).FakedServerVersion = &version.Info{GitVersion: gitVersion}
	return &Env{
		Kube:            kube,
		APIExtensions:   apiextfake.NewClientset(),
		Values:          config.Defaults(),
		SystemNamespace: "public-pool",
		TestImage:       "busybox:test",
	}, kube
}

func run(t *testing.T, c Check, env *Env) Outcome {
	t.Helper()
	return c.Run(context.Background(), env)
}

func TestK8sVersion(t *testing.T) {
	for gv, want := range map[string]Status{
		"v1.37.2+k3s1": StatusPass,
		"v1.31.0":      StatusPass,
		"v1.30.9":      StatusFail,
	} {
		env, _ := fakeEnv(gv)
		if got := run(t, checkK8sVersion(), env); got.Status != want {
			t.Errorf("%s: got %v (%s), want %v", gv, got.Status, got.Message, want)
		}
	}
}

func crd(name, ver string, served, est bool) *apiextv1.CustomResourceDefinition {
	c := &apiextv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       apiextv1.CustomResourceDefinitionSpec{Versions: []apiextv1.CustomResourceDefinitionVersion{{Name: ver, Served: served}}},
	}
	if est {
		c.Status.Conditions = []apiextv1.CustomResourceDefinitionCondition{{Type: apiextv1.Established, Status: apiextv1.ConditionTrue}}
	}
	return c
}

func TestCRDs(t *testing.T) {
	env, _ := fakeEnv("v1.37.0")
	want := []CRD{{"a.example.io", "v1alpha1"}, {"b.example.io", "v1alpha1"}}

	env.APIExtensions = apiextfake.NewClientset(crd("a.example.io", "v1alpha1", true, true))
	if got := run(t, checkCRDs(want), env); got.Reason != "Missing" || !strings.Contains(got.Message, "b.example.io") {
		t.Errorf("missing: %+v", got)
	}
	env.APIExtensions = apiextfake.NewClientset(crd("a.example.io", "v1alpha1", true, true), crd("b.example.io", "v1beta1", true, true))
	if got := run(t, checkCRDs(want), env); got.Reason != "VersionNotServed" {
		t.Errorf("not served: %+v", got)
	}
	env.APIExtensions = apiextfake.NewClientset(crd("a.example.io", "v1alpha1", true, true), crd("b.example.io", "v1alpha1", true, false))
	if got := run(t, checkCRDs(want), env); got.Reason != "NotEstablished" {
		t.Errorf("not established: %+v", got)
	}
	env.APIExtensions = apiextfake.NewClientset(crd("a.example.io", "v1alpha1", true, true), crd("b.example.io", "v1alpha1", true, true))
	if got := run(t, checkCRDs(want), env); got.Status != StatusPass {
		t.Errorf("all good: %+v", got)
	}
}

func TestRBAC(t *testing.T) {
	env, kube := fakeEnv("v1.37.0")
	kube.PrependReactor("create", "selfsubjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		ssar := a.(k8stesting.CreateAction).GetObject().(*authzv1.SelfSubjectAccessReview)
		ra := ssar.Spec.ResourceAttributes
		// Deny one permission, and check the system-namespace placeholder was substituted.
		ssar.Status.Allowed = !(ra.Resource == "networkpolicies" && ra.Verb == "create")
		if ra.Resource == "workorders" && ra.Namespace != "public-pool" {
			ssar.Status.Allowed = false
		}
		return true, ssar, nil
	})
	got := run(t, checkRBAC(EnginePermissions), env)
	if got.Reason != "InsufficientPermissions" || !strings.Contains(got.Message, "create networkpolicies.networking.k8s.io in namespace rp-s-preflight-") {
		t.Fatalf("session permissions must be checked in a session-pattern namespace: %+v", got)
	}
	if strings.Contains(got.Message, "workorders") {
		t.Errorf("system namespace placeholder not substituted: %s", got.Message)
	}
}

func TestRBACLeastPrivilege(t *testing.T) {
	allowAll := func(kube *fake.Clientset, deny func(*authzv1.ResourceAttributes) bool) {
		kube.PrependReactor("create", "selfsubjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
			ssar := a.(k8stesting.CreateAction).GetObject().(*authzv1.SelfSubjectAccessReview)
			ssar.Status.Allowed = !deny(ssar.Spec.ResourceAttributes)
			return true, ssar, nil
		})
		kube.PrependReactor("create", "selfsubjectreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
			r := &authnv1.SelfSubjectReview{}
			r.Status.UserInfo.Username = "system:serviceaccount:public-pool:rp-agent"
			return true, r, nil
		})
	}
	// An admin-like identity with a session role configured has too much.
	env, kube := fakeEnv("v1.37.0")
	env.SessionClusterRole = "rp-session"
	allowAll(kube, func(*authzv1.ResourceAttributes) bool { return false })
	if got := run(t, checkRBAC(EnginePermissions), env); got.Reason != "ExcessivePermissions" || !strings.Contains(got.Message, "kube-system") {
		t.Fatalf("got %+v", got)
	}
	if rbs, _ := kube.RbacV1().RoleBindings(env.scratch.namespace).List(context.Background(), metav1.ListOptions{}); len(rbs.Items) != 1 ||
		rbs.Items[0].RoleRef.Name != "rp-session" || rbs.Items[0].Subjects[0].Kind != "ServiceAccount" || rbs.Items[0].Subjects[0].Name != "rp-agent" {
		t.Errorf("session role not bound in scratch namespace: %+v", rbs)
	}
	// Only session-namespace pod rights: least privilege passes.
	env, kube = fakeEnv("v1.37.0")
	env.SessionClusterRole = "rp-session"
	allowAll(kube, func(ra *authzv1.ResourceAttributes) bool {
		return !strings.HasPrefix(ra.Namespace, "rp-s-") && ra.Resource != "namespaces" && ra.Namespace != "public-pool" &&
			ra.Resource != "rolebindings" && !(ra.Resource == "clusterroles" && ra.Verb == "bind") && ra.Resource != "storageclasses" &&
			ra.Resource != "ingressclasses" && ra.Resource != "customresourcedefinitions"
	})
	if got := run(t, checkRBAC(EnginePermissions), env); got.Reason != "LeastPrivilege" {
		t.Fatalf("got %+v", got)
	}
}

func class(name string, isDefault bool) *storagev1.StorageClass {
	sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: name}, Provisioner: "x"}
	if isDefault {
		sc.Annotations = map[string]string{annDefaultClass: "true"}
	}
	return sc
}

func TestStorageClass(t *testing.T) {
	env, _ := fakeEnv("v1.37.0", class("local-path", true))
	if got := run(t, checkStorageClass(), env); got.Status != StatusPass || !strings.Contains(got.Message, "cluster default") {
		t.Errorf("default: %+v", got)
	}
	env.Values.Platform.Storage.Classes.Default = "ceph-rbd"
	if got := run(t, checkStorageClass(), env); got.Reason != "NotFound" {
		t.Errorf("named missing: %+v", got)
	}
	env, _ = fakeEnv("v1.37.0", class("slow", false))
	if got := run(t, checkStorageClass(), env); got.Reason != "NoDefaultStorageClass" {
		t.Errorf("no default: %+v", got)
	}
}

func TestIngressClass(t *testing.T) {
	ic := &networkingv1.IngressClass{ObjectMeta: metav1.ObjectMeta{Name: "traefik", Annotations: map[string]string{annDefaultIngressClass: "true"}}}
	env, _ := fakeEnv("v1.37.0", ic)
	if got := run(t, checkIngressClass(), env); got.Status != StatusPass {
		t.Errorf("default: %+v", got)
	}
	env.Values.Platform.Ingress.ClassName = "nginx"
	if got := run(t, checkIngressClass(), env); got.Reason != "NotFound" {
		t.Errorf("named missing: %+v", got)
	}
	env.Values.Platform.Ingress.Mode = "hubTunnel"
	if got := run(t, checkIngressClass(), env); got.Status != StatusNotApplicable {
		t.Errorf("tunnel: %+v", got)
	}
}

func stub(id string, sev Severity, st Status, deps ...string) Check {
	return Check{ID: id, Severity: sev, DependsOn: deps, Run: func(context.Context, *Env) Outcome {
		return Outcome{Status: st, Reason: "R"}
	}}
}

func TestRunnerSemantics(t *testing.T) {
	r := NewRegistry()
	r.MustRegister(
		stub("A", Blocking, StatusPass),
		stub("B", Gating, StatusFail, "A"),
		stub("C", Gating, StatusPass, "B"),           // skipped: B failed
		stub("D", Warning, StatusNotApplicable, "A"), //
		stub("E", Gating, StatusPass, "D"),           // runs: NotApplicable counts as passing
		stub("F", Blocking, StatusPass),              // skipped by admin → blocking failure
		Check{ID: "G", Severity: Warning, Run: func(context.Context, *Env) Outcome { panic("boom") }},
	)
	env, _ := fakeEnv("v1.37.0")
	rep, err := Run(context.Background(), r, env, Options{Skip: []string{"F"}})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Outcome{}
	for _, res := range rep.Results {
		got[res.ID] = res.Outcome
	}
	expect := map[string]Status{"A": StatusPass, "B": StatusFail, "C": StatusSkipped, "D": StatusNotApplicable, "E": StatusPass, "F": StatusSkipped, "G": StatusFail}
	for id, want := range expect {
		if got[id].Status != want {
			t.Errorf("%s = %v, want %v", id, got[id].Status, want)
		}
	}
	if got["G"].Reason != "CheckPanicked" {
		t.Errorf("panic not recovered: %+v", got["G"])
	}
	if rep.Phase() != PhaseNotReady || rep.ExitCode() != 1 {
		t.Errorf("phase %v exit %d, want NotReady/1 (blocking F skipped)", rep.Phase(), rep.ExitCode())
	}

	// Only: runs the check and its dependencies, nothing else.
	rep, _ = Run(context.Background(), r, env, Options{Only: []string{"C"}})
	var ids []string
	for _, res := range rep.Results {
		ids = append(ids, res.ID)
	}
	if strings.Join(ids, ",") != "A,B,C" {
		t.Errorf("Only C ran %v, want A,B,C", ids)
	}
	if rep.Phase() != PhaseDegraded || rep.ExitCode() != 0 {
		t.Errorf("phase %v exit %d, want Degraded/0", rep.Phase(), rep.ExitCode())
	}

	var buf bytes.Buffer
	if err := rep.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Phase      string      `json:"phase"`
		Conditions []Condition `json:"conditions"`
	}
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil || decoded.Phase != "Degraded" || decoded.Conditions[1].Status != "False" {
		t.Errorf("json: %s (%v)", buf.String(), err)
	}
}

func TestRegisterRejectsBadWiring(t *testing.T) {
	r := NewRegistry()
	if err := r.Register(stub("X", Blocking, StatusPass, "missing")); err == nil {
		t.Error("unknown dependency accepted")
	}
	r.MustRegister(stub("X", Blocking, StatusPass))
	if err := r.Register(stub("X", Blocking, StatusPass)); err == nil {
		t.Error("duplicate ID accepted")
	}
	if err := r.Register(stub("Y", "Critical", StatusPass)); err == nil {
		t.Error("bad severity accepted")
	}
	env, _ := fakeEnv("v1.37.0")
	if _, err := Run(context.Background(), r, env, Options{Skip: []string{"PF-TYPO"}}); err == nil {
		t.Error("unknown skip ID accepted")
	}
}

// PF-SESSION-EGRESS gates every session: it fails when NetworkPolicy is
// turned off, and when a cluster address isn't denied to sessions.
func TestSessionEgress(t *testing.T) {
	t.Setenv("POD_IP", "10.42.0.7")
	t.Setenv("POD_IPS", "")
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.43.0.1")
	env, _ := fakeEnv("v1.37.0")
	if got := run(t, checkSessionEgress(), env); got.Status != StatusPass {
		t.Errorf("private cluster: %+v", got)
	}
	env.Values.Platform.NetworkPolicy.Enabled = false
	if got := run(t, checkSessionEgress(), env); got.Status != StatusFail || got.Reason != "NetworkPolicyDisabled" {
		t.Errorf("networkPolicy disabled: %+v", got)
	}
	env.Values.Platform.NetworkPolicy.Enabled = true
	t.Setenv("POD_IP", "1.2.3.4") // a public pod address nobody listed in denyCIDRs
	if got := run(t, checkSessionEgress(), env); got.Status != StatusFail || got.Reason != "ClusterReachable" {
		t.Errorf("public pod address: %+v", got)
	}
	if c := checkSessionEgress(); c.Severity != Gating {
		t.Errorf("PF-SESSION-EGRESS severity %v", c.Severity)
	}
	if c := checkNetworkPolicy(); c.Severity != Gating {
		t.Errorf("PF-NETPOL-ENFORCED severity %v", c.Severity)
	}
}
