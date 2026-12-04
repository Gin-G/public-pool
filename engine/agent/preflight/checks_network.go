// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package preflight

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

const annDefaultIngressClass = "ingressclass.kubernetes.io/is-default-class"

func checkIngressClass() Check {
	return Check{
		ID:        "PF-INGRESS-CLASS",
		Severity:  Gating,
		Gates:     []string{"direct-mode sessions"},
		DependsOn: []string{"PF-K8S-VERSION"},
		Run: func(ctx context.Context, env *Env) Outcome {
			ing := env.Values.Platform.Ingress
			if ing.Mode != "ingress" {
				return NotApplicable("platform.ingress.mode is %q", ing.Mode)
			}
			classes := env.Kube.NetworkingV1().IngressClasses()
			if ing.ClassName != "" {
				if _, err := classes.Get(ctx, ing.ClassName, metav1.GetOptions{}); apierrors.IsNotFound(err) {
					return Fail("NotFound", "IngressClass %q (platform.ingress.className) does not exist", ing.ClassName)
				} else if err != nil {
					return Fail("APIError", "get IngressClass: %v", err)
				}
				return Pass("Found", "IngressClass %q", ing.ClassName)
			}
			list, err := classes.List(ctx, metav1.ListOptions{})
			if err != nil {
				return Fail("APIError", "list IngressClasses: %v", err)
			}
			for _, c := range list.Items {
				if c.Annotations[annDefaultIngressClass] == "true" {
					return Pass("Found", "IngressClass %q (cluster default)", c.Name)
				}
			}
			return Fail("NoDefaultIngressClass", "platform.ingress.className is empty and no IngressClass is marked default (%d exist)", len(list.Items))
		},
	}
}

// checkNetworkPolicy proves NetworkPolicy is enforced, not merely accepted.
// Two test servers start; a deny-all ingress policy selects only one of them.
// Enforced means the selected server becomes unreachable while the control
// server stays reachable, so a client that fails for some unrelated reason
// (DNS, CNI hiccup, node pressure) is never mistaken for enforcement.
//
// Always Gating: sessions rely on NetworkPolicy to keep them off the cluster
// and to keep other pods off their unauthenticated interfaces, so a site
// where it isn't enforced runs no sessions (ADR-0023 §2).
func checkNetworkPolicy() Check {
	return Check{
		ID:        "PF-NETPOL-ENFORCED",
		Severity:  Gating,
		Gates:     []string{"all sessions"},
		DependsOn: []string{"PF-RBAC"},
		Run: func(ctx context.Context, env *Env) Outcome {
			ns, err := env.ScratchNamespace(ctx)
			if err != nil {
				return Fail("ScratchNamespaceFailed", "%v", err)
			}
			// Create both servers before waiting on either, so they start in parallel.
			for _, name := range []string{"rp-preflight-server", "rp-preflight-control"} {
				if _, err := env.Kube.CoreV1().Pods(ns).Create(ctx, env.httpServer(name), metav1.CreateOptions{}); err != nil {
					return Fail("TestPodRejected", "create %s: %v", name, err)
				}
			}
			var urls [2]string
			for i, name := range []string{"rp-preflight-server", "rp-preflight-control"} {
				p, err := env.waitPod(ctx, ns, name, ready)
				if err != nil {
					return problemOutcome(err, "TimedOut")
				}
				urls[i] = fmt.Sprintf("http://%s:8080/", p.Status.PodIP)
			}
			target, control := urls[0], urls[1]

			// Baseline: without a policy both must answer, or the test proves nothing.
			for i, u := range []string{target, control} {
				ok, err := env.probe(ctx, ns, fmt.Sprintf("rp-preflight-baseline-%d", i), u)
				if err != nil {
					return problemOutcome(err, "TimedOut")
				}
				if !ok {
					return Fail("BaselineUnreachable", "pod-to-pod traffic failed before any policy was applied; cannot test enforcement")
				}
			}

			deny := &networkingv1.NetworkPolicy{
				ObjectMeta: metav1.ObjectMeta{Name: "rp-preflight-deny", Labels: map[string]string{LabelRole: RolePreflight}},
				Spec: networkingv1.NetworkPolicySpec{
					PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{probeLabel: "rp-preflight-server"}},
					PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
				},
			}
			if _, err := env.Kube.NetworkingV1().NetworkPolicies(ns).Create(ctx, deny, metav1.CreateOptions{}); err != nil {
				return Fail("PolicyRejected", "create NetworkPolicy: %v", err)
			}

			// Controllers take a moment to program rules; retry until blocked or out of patience.
			deadline := time.Now().Add(45 * time.Second)
			for i := 1; ; i++ {
				reached, err := env.probe(ctx, ns, fmt.Sprintf("rp-preflight-client-%d", i), target)
				if err != nil {
					return problemOutcome(err, "TimedOut")
				}
				controlOK := true
				if !reached {
					if controlOK, err = env.probe(ctx, ns, fmt.Sprintf("rp-preflight-control-client-%d", i), control); err != nil {
						return problemOutcome(err, "TimedOut")
					}
					if controlOK {
						// TODO(install/docs/preflight.md): also verify platform.networkPolicy.sessions.denyCIDRs are unreachable.
						return Pass("Enforced", "a deny-all ingress policy blocked the selected pod while an unselected pod stayed reachable (after %d attempt(s))", i)
					}
				}
				if time.Now().After(deadline) {
					if !controlOK {
						return Fail("ControlUnreachable", "after the policy was applied the unselected control pod became unreachable too, so the block cannot be attributed to the policy (a policy that selects too much, or a network fault)")
					}
					return Fail("NotEnforced", "traffic still flows 45s after a deny-all NetworkPolicy: the cluster accepts policies but nothing enforces them (is a NetworkPolicy controller running?)")
				}
				select {
				case <-ctx.Done():
					return Fail("TimedOut", "%v", ctx.Err())
				case <-time.After(2 * time.Second):
				}
			}
		},
	}
}

const probeLabel = "public-pool.io/probe"

// httpServer is a test pod serving "ok" on :8080, labelled with its own name.
func (e *Env) httpServer(name string) *corev1.Pod {
	p := e.testPod(name, map[string]string{probeLabel: name},
		"sh", "-c", "mkdir -p /tmp/www && echo ok > /tmp/www/index.html && exec httpd -f -p 8080 -h /tmp/www")
	p.Spec.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: 8080}}
	p.Spec.Containers[0].ReadinessProbe = &corev1.Probe{
		ProbeHandler:  corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(8080)}},
		PeriodSeconds: 1,
	}
	return p
}

// probe runs a one-shot client pod that fetches url. It returns true if the
// fetch succeeded, false if it failed (blocked), or an error if the pod never ran.
func (e *Env) probe(ctx context.Context, ns, name, url string) (bool, error) {
	pod := e.testPod(name, map[string]string{probeLabel: "client"},
		"wget", "-q", "-T", "3", "-O", "/dev/null", url)
	if _, err := e.Kube.CoreV1().Pods(ns).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		return false, &podProblem{"TestPodRejected", "create client pod: " + err.Error()}
	}
	p, err := e.waitPod(ctx, ns, name, terminated)
	if err != nil {
		return false, err
	}
	_ = e.Kube.CoreV1().Pods(ns).Delete(ctx, name, metav1.DeleteOptions{})
	return p.Status.Phase == corev1.PodSucceeded, nil
}
