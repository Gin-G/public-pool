// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package preflight

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	annDefaultClass     = "storageclass.kubernetes.io/is-default-class"
	annDefaultClassBeta = "storageclass.beta.kubernetes.io/is-default-class"
)

// resolveStorageClass returns the configured class, or the cluster default when empty.
func resolveStorageClass(ctx context.Context, env *Env) (string, Outcome, bool) {
	name := env.Values.Platform.Storage.Classes.Default
	classes := env.Kube.StorageV1().StorageClasses()
	if name != "" {
		if _, err := classes.Get(ctx, name, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			return "", Fail("NotFound", "StorageClass %q (platform.storage.classes.default) does not exist", name), false
		} else if err != nil {
			return "", Fail("APIError", "get StorageClass %s: %v", name, err), false
		}
		return name, Outcome{}, true
	}
	list, err := classes.List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", Fail("APIError", "list StorageClasses: %v", err), false
	}
	var defaults []storagev1.StorageClass
	for _, sc := range list.Items {
		if sc.Annotations[annDefaultClass] == "true" || sc.Annotations[annDefaultClassBeta] == "true" {
			defaults = append(defaults, sc)
		}
	}
	if len(defaults) == 0 {
		return "", Fail("NoDefaultStorageClass", "platform.storage.classes.default is empty and the cluster has no default StorageClass (%d classes exist)", len(list.Items)), false
	}
	// With several defaults Kubernetes picks one itself; set classes.default to be explicit.
	return defaults[0].Name, Outcome{}, true
}

func checkStorageClass() Check {
	return Check{
		ID:        "PF-STORAGE-CLASS",
		Severity:  Gating,
		Gates:     []string{"session scratch type pvc", "bundled hub database"},
		DependsOn: []string{"PF-K8S-VERSION"},
		Run: func(ctx context.Context, env *Env) Outcome {
			name, fail, ok := resolveStorageClass(ctx, env)
			if !ok {
				return fail
			}
			msg := fmt.Sprintf("RWO class %q", name)
			if env.Values.Platform.Storage.Classes.Default == "" {
				msg += " (cluster default)"
			}
			if rwx := env.Values.Platform.Storage.Classes.RWX; rwx != "" {
				if _, err := env.Kube.StorageV1().StorageClasses().Get(ctx, rwx, metav1.GetOptions{}); err != nil {
					return Fail("RWXNotFound", "StorageClass %q (platform.storage.classes.rwx): %v", rwx, err)
				}
				msg += fmt.Sprintf(", RWX class %q", rwx)
			}
			return Pass("Found", "%s", msg)
		},
	}
}

func checkStorageProvision() Check {
	return Check{
		ID:        "PF-STORAGE-PROVISION",
		Severity:  Gating,
		Gates:     []string{"session scratch type pvc", "bundled hub database"},
		DependsOn: []string{"PF-STORAGE-CLASS", "PF-RBAC"},
		Run: func(ctx context.Context, env *Env) Outcome {
			class, fail, ok := resolveStorageClass(ctx, env)
			if !ok {
				return fail
			}
			ns, err := env.ScratchNamespace(ctx)
			if err != nil {
				return Fail("ScratchNamespaceFailed", "%v", err)
			}
			pvc := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Name: "rp-preflight-storage", Labels: map[string]string{LabelRole: RolePreflight}},
				Spec: corev1.PersistentVolumeClaimSpec{
					StorageClassName: &class,
					AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					Resources:        corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("64Mi")}},
				},
			}
			if _, err := env.Kube.CoreV1().PersistentVolumeClaims(ns).Create(ctx, pvc, metav1.CreateOptions{}); err != nil {
				return Fail("PVCRejected", "create test PVC: %v", err)
			}
			pod := env.testPod("rp-preflight-storage", nil, "sh", "-c",
				"echo public-pool-preflight > /data/probe && grep -q public-pool-preflight /data/probe")
			pod.Spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvc.Name}}}}
			pod.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "data", MountPath: "/data"}}
			if _, err := env.Kube.CoreV1().Pods(ns).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
				return Fail("TestPodRejected", "create test pod: %v", err)
			}
			p, err := env.waitPod(ctx, ns, pod.Name, terminated)
			if err != nil {
				if got, gerr := env.Kube.CoreV1().PersistentVolumeClaims(ns).Get(context.Background(), pvc.Name, metav1.GetOptions{}); gerr == nil && got.Status.Phase != corev1.ClaimBound {
					return Fail("ProvisioningTimedOut", "PVC with class %q is still %s: is the provisioner running?", class, got.Status.Phase)
				}
				return problemOutcome(err, "TimedOut")
			}
			if p.Status.Phase != corev1.PodSucceeded {
				return Fail("WriteReadFailed", "could not write and read back a file as UID %d on class %q: %s", testUID, class, env.podLog(ctx, ns, pod.Name))
			}
			return Pass("Provisioned", "class %q provisioned a volume writable by a non-root UID", class)
		},
	}
}
