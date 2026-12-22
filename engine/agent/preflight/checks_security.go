// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package preflight

import (
	"context"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
)

// dryRun asks the API server to admit an object without storing it: every
// admission check runs, nothing is created.
var dryRun = []string{metav1.DryRunAll}

// checkPodSecurity proves Pod Security is enforced, not merely labelled
// (ADR-0028 §6): in a session-pattern namespace a pod shaped like a session
// is admitted, and the same pod made privileged is refused. Both are server
// dry runs. Without this, a cluster whose PodSecurity admission is off (or
// exempts our namespaces) would run anything the agent's token asked for.
func checkPodSecurity() Check {
	return Check{
		ID:        "PF-POD-SECURITY",
		Severity:  Gating,
		Gates:     []string{"all sessions"},
		DependsOn: []string{"PF-RBAC"},
		Run: func(ctx context.Context, env *Env) Outcome {
			ns, err := env.ScratchNamespace(ctx)
			if err != nil {
				return Fail("ScratchNamespaceFailed", "%v", err)
			}
			pods := env.Kube.CoreV1().Pods(ns)
			good := env.testPod("pp-preflight-podsecurity", nil, "true")
			if _, err := pods.Create(ctx, good, metav1.CreateOptions{DryRun: dryRun}); err != nil {
				return Fail("RestrictedPodRefused", "a pod shaped like a session (Pod Security restricted) was refused, so sessions can't start: %v", err)
			}
			bad := env.testPod("pp-preflight-privileged", nil, "true")
			bad.Spec.Containers[0].SecurityContext.Privileged = ptr.To(true)
			bad.Spec.Containers[0].SecurityContext.AllowPrivilegeEscalation = ptr.To(true)
			_, err = pods.Create(ctx, bad, metav1.CreateOptions{DryRun: dryRun})
			switch {
			case err == nil:
				return Fail("NotEnforced", "a privileged pod was admitted in %s, which is labelled pod-security.kubernetes.io/enforce=restricted: the PodSecurity admission plugin is off, or exempts this namespace, user or runtime class", ns)
			case !apierrors.IsForbidden(err) && !apierrors.IsInvalid(err):
				return Fail("APIError", "dry-run create of a privileged pod: %v", err)
			case strings.Contains(err.Error(), "PodSecurity"):
				return Pass("Enforced", "a privileged pod is refused by Pod Security restricted")
			}
			return Pass("RefusedByPolicy", "a privileged pod is refused (not by Pod Security itself: %v)", err)
		},
	}
}

// checkAdmissionFence proves the agent's admission fence is installed and
// enforcing (ADR-0028 §2): requests a stolen agent token might make, and that
// RBAC alone would allow, are refused by it. Server dry runs. Only for the
// agent's own identity (an admin running the CLI isn't fenced).
func checkAdmissionFence() Check {
	return Check{
		ID:        "PF-ADMISSION-FENCE",
		Severity:  Gating,
		Gates:     []string{"all sessions"},
		DependsOn: []string{"PF-RBAC"},
		Run: func(ctx context.Context, env *Env) Outcome {
			if env.SessionClusterRole == "" {
				return NotApplicable("not running as the agent's identity (no session role): the fence applies only to the agent")
			}
			ns, err := env.ScratchNamespace(ctx)
			if err != nil {
				return Fail("ScratchNamespaceFailed", "%v", err)
			}
			prefix := env.Values.Namespaces.SessionPrefix
			tries := []struct {
				what string
				do   func() error
			}{
				{"a namespace not labelled as the agent's own", func() error {
					_, err := env.Kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
						ObjectMeta: metav1.ObjectMeta{Name: prefix + "preflight-fence"},
					}, metav1.CreateOptions{DryRun: dryRun})
					return err
				}},
				{"a LoadBalancer Service", func() error {
					_, err := env.Kube.CoreV1().Services(ns).Create(ctx, &corev1.Service{
						ObjectMeta: metav1.ObjectMeta{Name: "pp-preflight-fence"},
						Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer,
							Ports: []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromInt32(8080)}}},
					}, metav1.CreateOptions{DryRun: dryRun})
					return err
				}},
				{"a pod pinned to a node", func() error {
					p := env.testPod("pp-preflight-fence", nil, "true")
					p.Spec.NodeName = "any-node"
					_, err := env.Kube.CoreV1().Pods(ns).Create(ctx, p, metav1.CreateOptions{DryRun: dryRun})
					return err
				}},
			}
			var admitted []string
			for _, t := range tries {
				err := t.do()
				switch {
				case err == nil:
					admitted = append(admitted, t.what)
				case !strings.Contains(err.Error(), "ValidatingAdmissionPolicy"):
					return Fail("APIError", "dry-run %s: refused, but not by the fence: %v", t.what, err)
				}
			}
			if len(admitted) > 0 {
				return Fail("NotEnforced", "the agent's admission fence (the chart's <release>-agent-fence ValidatingAdmissionPolicy and its binding) didn't refuse: %s. Is it installed and bound?", strings.Join(admitted, "; "))
			}
			return Pass("Enforced", "the agent's admission fence refused %d out-of-bounds requests", len(tries))
		},
	}
}
