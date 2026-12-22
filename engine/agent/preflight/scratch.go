// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package preflight

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	authnv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
)

// Labels on everything preflight creates, so leftovers are easy to find:
//
//	kubectl get ns -l public-pool.io/component=preflight
const (
	LabelRole      = "public-pool.io/component"
	RolePreflight  = "preflight"
	labelManagedBy = "app.kubernetes.io/managed-by"
	managedBy      = "public-pool-agent"
	// testUID runs test pods. Not 0, and not a real user's UID.
	testUID int64 = 65532
)

type scratch struct {
	namespace string
}

// ScratchNamespace creates (once per run) a session-pattern namespace that
// enforces Pod Security "restricted", like real session namespaces.
func (e *Env) ScratchNamespace(ctx context.Context) (string, error) {
	if e.scratch != nil {
		return e.scratch.namespace, nil
	}
	prefix := e.Values.Namespaces.SessionPrefix
	name := strings.ToLower(prefix + "preflight-" + rand.String(5))
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: name,
		Labels: map[string]string{
			LabelRole:                            RolePreflight,
			labelManagedBy:                       managedBy,
			"pod-security.kubernetes.io/enforce": "restricted",
		},
	}}
	if _, err := e.Kube.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{}); err != nil {
		return "", fmt.Errorf("create scratch namespace %s: %w", name, err)
	}
	e.scratch = &scratch{namespace: name}
	if err := e.bindSessionRole(ctx, name); err != nil {
		return "", err
	}
	return name, nil
}

// bindSessionRole grants the current identity the session role inside ns,
// exactly as the agent does for a real session namespace, and waits until the
// authorizer reflects it.
func (e *Env) bindSessionRole(ctx context.Context, ns string) error {
	if e.SessionClusterRole == "" {
		return nil
	}
	who, err := e.Kube.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authnv1.SelfSubjectReview{}, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("who am I (SelfSubjectReview): %w", err)
	}
	subject := rbacv1.Subject{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: who.Status.UserInfo.Username}
	if parts := strings.Split(who.Status.UserInfo.Username, ":"); len(parts) == 4 && parts[0] == "system" && parts[1] == "serviceaccount" {
		subject = rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Namespace: parts[2], Name: parts[3]}
	}
	rb := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "public-pool-session", Labels: map[string]string{LabelRole: RolePreflight, labelManagedBy: managedBy}},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: e.SessionClusterRole},
		Subjects:   []rbacv1.Subject{subject},
	}
	if _, err := e.Kube.RbacV1().RoleBindings(ns).Create(ctx, rb, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("bind %s in %s: %w", e.SessionClusterRole, ns, err)
	}
	probe := Permission{Verb: "create", Resource: "pods"}
	return wait.PollUntilContextTimeout(ctx, 250*time.Millisecond, 15*time.Second, true, func(ctx context.Context) (bool, error) {
		return e.can(ctx, probe, ns)
	})
}

func (e *Env) cleanup(ctx context.Context) error {
	if e.scratch == nil || e.KeepTestResources {
		return nil
	}
	err := e.Kube.CoreV1().Namespaces().Delete(ctx, e.scratch.namespace, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		err = nil
	}
	if err == nil {
		e.scratch = nil
	}
	return err
}

// testPod returns a pod that satisfies Pod Security "restricted".
func (e *Env) testPod(name string, labels map[string]string, command ...string) *corev1.Pod {
	l := map[string]string{LabelRole: RolePreflight, labelManagedBy: managedBy}
	for k, v := range labels {
		l[k] = v
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: l},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyNever,
			AutomountServiceAccountToken:  ptr.To(false),
			EnableServiceLinks:            ptr.To(false),
			TerminationGracePeriodSeconds: ptr.To[int64](1),
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot:   ptr.To(true),
				RunAsUser:      ptr.To(testUID),
				RunAsGroup:     ptr.To(testUID),
				FSGroup:        ptr.To(testUID),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name:            "probe",
				Image:           e.TestImage,
				ImagePullPolicy: corev1.PullIfNotPresent,
				Command:         command,
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: ptr.To(false),
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("10m"),
						corev1.ResourceMemory: resource.MustParse("16Mi"),
					},
					Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")},
				},
			}},
		},
	}
}

// podProblem is a pod-level failure with a stable reason code.
type podProblem struct{ reason, msg string }

func (p *podProblem) Error() string { return p.msg }

// waitPod polls until done(pod) is true, the pod fails to start, or ctx ends.
func (e *Env) waitPod(ctx context.Context, ns, name string, done func(*corev1.Pod) bool) (*corev1.Pod, error) {
	var last *corev1.Pod
	err := wait.PollUntilContextCancel(ctx, 500*time.Millisecond, true, func(ctx context.Context) (bool, error) {
		p, err := e.Kube.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		last = p
		if done(p) {
			return true, nil
		}
		for _, cs := range p.Status.ContainerStatuses {
			if w := cs.State.Waiting; w != nil {
				switch w.Reason {
				case "ErrImagePull", "ImagePullBackOff", "InvalidImageName":
					return false, &podProblem{"TestImageUnavailable", fmt.Sprintf("cannot pull %s: %s (set preflight.testImage to a reachable mirror)", e.TestImage, w.Message)}
				case "CreateContainerConfigError", "CreateContainerError":
					return false, &podProblem{"TestPodRejected", w.Reason + ": " + w.Message}
				}
			}
		}
		return false, nil
	})
	if err != nil && ctx.Err() != nil && last != nil {
		return last, fmt.Errorf("pod %s/%s still %s: %w", ns, name, describe(last), err)
	}
	return last, err
}

func terminated(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
}

func ready(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func describe(p *corev1.Pod) string {
	s := string(p.Status.Phase)
	for _, c := range p.Status.Conditions {
		if c.Status != corev1.ConditionTrue && c.Message != "" {
			s += "; " + c.Message
		}
	}
	return s
}

// podLog returns the tail of a pod's log (best effort).
func (e *Env) podLog(ctx context.Context, ns, name string) string {
	raw, err := e.Kube.CoreV1().Pods(ns).GetLogs(name, &corev1.PodLogOptions{TailLines: ptr.To[int64](5)}).DoRaw(ctx)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// problemOutcome turns a wait error into a Fail outcome.
func problemOutcome(err error, defaultReason string) Outcome {
	var p *podProblem
	if errors.As(err, &p) {
		return Fail(p.reason, "%s", p.msg)
	}
	return Fail(defaultReason, "%v", err)
}
