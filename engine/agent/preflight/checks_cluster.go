// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package preflight

import (
	"context"
	"fmt"
	"strings"

	authzv1 "k8s.io/api/authorization/v1"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/version"
)

// MinKubernetesVersion matches kubeVersion in charts/public-pool/Chart.yaml.
const MinKubernetesVersion = "1.31.0"

func checkK8sVersion() Check {
	return Check{
		ID:       "PF-K8S-VERSION",
		Severity: Blocking,
		Gates:    []string{"whole site"},
		Run: func(ctx context.Context, env *Env) Outcome {
			info, err := env.Kube.Discovery().ServerVersion()
			if err != nil {
				return Fail("APIUnreachable", "cannot read the server version: %v", err)
			}
			got, err := version.ParseGeneric(info.GitVersion)
			if err != nil {
				return Fail("UnparsableVersion", "server version %q: %v", info.GitVersion, err)
			}
			if !got.AtLeast(version.MustParseGeneric(MinKubernetesVersion)) {
				return Fail("TooOld", "server is %s; Public Pool needs %s or newer", info.GitVersion, MinKubernetesVersion)
			}
			return Pass("Supported", "server %s (minimum %s)", info.GitVersion, MinKubernetesVersion)
		},
	}
}

// CRD is one CustomResourceDefinition the site needs.
type CRD struct {
	Name    string // e.g. siteoffers.engine.public-pool.io
	Version string // served version, e.g. v1alpha1
}

// EngineCRDs are the engine's CRDs (engine/crds/).
var EngineCRDs = []CRD{
	{"siteoffers.engine.public-pool.io", "v1alpha1"},
	{"workorders.engine.public-pool.io", "v1alpha1"},
}

func checkCRDs(crds []CRD) Check {
	return Check{
		ID:        "PF-CRDS",
		Severity:  Blocking,
		Gates:     []string{"whole site"},
		DependsOn: []string{"PF-K8S-VERSION"},
		Run: func(ctx context.Context, env *Env) Outcome {
			var missing, notServed, notEstablished []string
			for _, want := range crds {
				crd, err := env.APIExtensions.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, want.Name, metav1.GetOptions{})
				if apierrors.IsNotFound(err) {
					missing = append(missing, want.Name)
					continue
				}
				if err != nil {
					return Fail("APIError", "get CRD %s: %v", want.Name, err)
				}
				if !serves(crd, want.Version) {
					notServed = append(notServed, want.Name+"/"+want.Version)
				}
				if !established(crd) {
					notEstablished = append(notEstablished, want.Name)
				}
			}
			switch {
			case len(missing) > 0:
				return Fail("Missing", "CRDs not installed: %s (install the chart with crds.install=true, or apply engine/crds and product/crds)", strings.Join(missing, ", "))
			case len(notServed) > 0:
				return Fail("VersionNotServed", "CRD versions not served: %s (upgrade the CRDs)", strings.Join(notServed, ", "))
			case len(notEstablished) > 0:
				return Fail("NotEstablished", "CRDs not established yet: %s", strings.Join(notEstablished, ", "))
			}
			return Pass("Installed", "%d CRDs installed and established", len(crds))
		},
	}
}

func serves(crd *apiextv1.CustomResourceDefinition, v string) bool {
	for _, sv := range crd.Spec.Versions {
		if sv.Name == v && sv.Served {
			return true
		}
	}
	return false
}

func established(crd *apiextv1.CustomResourceDefinition) bool {
	for _, c := range crd.Status.Conditions {
		if c.Type == apiextv1.Established && c.Status == apiextv1.ConditionTrue {
			return true
		}
	}
	return false
}

// Permission is one thing the agent must be allowed to do.
//
// Least privilege (docs/security/threat-model.md T-12): the agent has no
// cluster-wide pod rights. Cluster-wide it may only create namespaces, create
// RoleBindings, and bind one ClusterRole (the session role). Pod, Service, PVC,
// quota, and NetworkPolicy rights exist only inside namespaces it created, via
// a RoleBinding to the session role. A ValidatingAdmissionPolicy in the chart
// limits those namespaces and bindings to the session prefix.
type Permission struct {
	Verb, Group, Resource, Subresource string
	// Namespace: "" = all namespaces, or SystemNamespace / SessionNamespace placeholders.
	Namespace string
	// Name restricts the check to one object; SessionRoleName is a placeholder.
	Name string
}

// Placeholders resolved at run time.
const (
	SystemNamespace  = "<system>"
	SessionNamespace = "<session>"
	SessionRoleName  = "<session-role>"
)

func perms(group, resource, ns string, verbs ...string) []Permission {
	out := make([]Permission, len(verbs))
	for i, v := range verbs {
		out[i] = Permission{Verb: v, Group: group, Resource: resource, Namespace: ns}
	}
	return out
}

// EnginePermissions is what the engine agent needs. Keep in sync with
// charts/public-pool/templates/site/rbac.yaml; PF-RBAC run as the chart's
// ServiceAccount is the test (deploy/k3s-local/scenarios.sh).
var EnginePermissions = concat(
	// Cluster scope: tenancy and discovery only.
	perms("", "namespaces", "", "create", "delete", "get", "list", "watch"),
	perms("rbac.authorization.k8s.io", "rolebindings", "", "create"),
	[]Permission{{Verb: "bind", Group: "rbac.authorization.k8s.io", Resource: "clusterroles", Name: SessionRoleName}},
	perms("storage.k8s.io", "storageclasses", "", "get", "list"),
	perms("networking.k8s.io", "ingressclasses", "", "get", "list"),
	perms("apiextensions.k8s.io", "customresourcedefinitions", "", "get"),
	// System namespace: the engine's own objects.
	perms("engine.public-pool.io", "siteoffers", SystemNamespace, "get", "create", "update"),
	[]Permission{{Verb: "update", Group: "engine.public-pool.io", Resource: "siteoffers", Subresource: "status", Namespace: SystemNamespace}},
	perms("engine.public-pool.io", "workorders", SystemNamespace, "get", "list", "watch", "create", "update"),
	// Session namespaces, through the session role only.
	perms("", "pods", SessionNamespace, "create", "delete", "get", "list", "watch"),
	[]Permission{{Verb: "get", Resource: "pods", Subresource: "log", Namespace: SessionNamespace}},
	perms("", "services", SessionNamespace, "create", "delete"),
	perms("", "persistentvolumeclaims", SessionNamespace, "create", "delete", "get"),
	perms("", "resourcequotas", SessionNamespace, "create", "get"),
	perms("networking.k8s.io", "networkpolicies", SessionNamespace, "create", "get", "update"),
)

// ForbiddenPermissions must be denied: they are what makes an agent
// compromise a cluster compromise. Checked only for a dedicated identity
// (when a session role is configured), since an admin running the CLI has them.
var ForbiddenPermissions = []Permission{
	{Verb: "create", Resource: "pods", Namespace: "kube-system"},
	{Verb: "create", Resource: "pods", Namespace: ""},
	{Verb: "get", Resource: "secrets", Namespace: "kube-system"},
	{Verb: "create", Group: "rbac.authorization.k8s.io", Resource: "clusterrolebindings"},
	{Verb: "escalate", Group: "rbac.authorization.k8s.io", Resource: "clusterroles"},
}

func concat(lists ...[]Permission) []Permission {
	var out []Permission
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

func checkRBAC(required []Permission) Check {
	return Check{
		ID:        "PF-RBAC",
		Severity:  Blocking,
		Gates:     []string{"whole site"},
		DependsOn: []string{"PF-K8S-VERSION"},
		Run: func(ctx context.Context, env *Env) Outcome {
			var denied, excess []string
			checked := 0
			for _, p := range required {
				if p.Name == SessionRoleName && env.SessionClusterRole == "" {
					continue // CLI without a chart install: no session role to bind
				}
				ns, err := env.resolveNamespace(ctx, p.Namespace)
				if err != nil {
					return Fail("ScratchNamespaceFailed", "cannot set up a session-pattern namespace to test session permissions: %v", err)
				}
				ok, err := env.can(ctx, p, ns)
				if err != nil {
					return Fail("APIError", "SelfSubjectAccessReview: %v", err)
				}
				checked++
				if !ok {
					denied = append(denied, describePerm(p, ns))
				}
			}
			if env.SessionClusterRole != "" {
				for _, p := range ForbiddenPermissions {
					if ok, err := env.can(ctx, p, p.Namespace); err != nil {
						return Fail("APIError", "SelfSubjectAccessReview: %v", err)
					} else if ok {
						excess = append(excess, describePerm(p, p.Namespace))
					}
				}
			}
			switch {
			case len(denied) > 0:
				return Fail("InsufficientPermissions", "%d of %d permissions denied: %s", len(denied), checked, strings.Join(denied, "; "))
			case len(excess) > 0:
				return Fail("ExcessivePermissions", "the agent identity can do things it must not (a compromised agent would own the cluster): %s", strings.Join(excess, "; "))
			case env.SessionClusterRole == "":
				return Pass("Sufficient", "all %d permissions allowed for the current identity (no session role configured: least-privilege not verified; run in cluster or pass --session-cluster-role)", checked)
			}
			return Pass("LeastPrivilege", "all %d required permissions allowed, %d forbidden ones denied", checked, len(ForbiddenPermissions))
		},
	}
}

func (e *Env) resolveNamespace(ctx context.Context, ns string) (string, error) {
	switch ns {
	case SystemNamespace:
		return e.SystemNamespace, nil
	case SessionNamespace:
		return e.ScratchNamespace(ctx)
	}
	return ns, nil
}

func (e *Env) can(ctx context.Context, p Permission, ns string) (bool, error) {
	name := p.Name
	if name == SessionRoleName {
		name = e.SessionClusterRole
	}
	ssar := &authzv1.SelfSubjectAccessReview{Spec: authzv1.SelfSubjectAccessReviewSpec{
		ResourceAttributes: &authzv1.ResourceAttributes{
			Namespace: ns, Verb: p.Verb, Group: p.Group, Resource: p.Resource, Subresource: p.Subresource, Name: name,
		},
	}}
	res, err := e.Kube.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, ssar, metav1.CreateOptions{})
	if err != nil {
		return false, err
	}
	return res.Status.Allowed, nil
}

func describePerm(p Permission, ns string) string {
	r := p.Resource
	if p.Group != "" {
		r += "." + p.Group
	}
	if p.Subresource != "" {
		r += "/" + p.Subresource
	}
	if p.Name != "" {
		r += " " + p.Name
	}
	where := "all namespaces"
	if ns != "" {
		where = "namespace " + ns
	}
	return fmt.Sprintf("%s %s in %s", p.Verb, r, where)
}
