// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package static

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Load reads the identity map from a ConfigMap (kind "" or "ConfigMap") or a
// Secret in namespace, and returns a validated provider.
func Load(ctx context.Context, kube kubernetes.Interface, namespace, kind, name, key string, o Options) (*Provider, error) {
	var data []byte
	switch kind {
	case "", "ConfigMap":
		cm, err := kube.CoreV1().ConfigMaps(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		s, ok := cm.Data[key]
		if !ok {
			return nil, fmt.Errorf("ConfigMap %s/%s has no key %q", namespace, name, key)
		}
		data = []byte(s)
	case "Secret":
		s, err := kube.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		b, ok := s.Data[key]
		if !ok {
			return nil, fmt.Errorf("Secret %s/%s has no key %q", namespace, name, key)
		}
		data = b
	default:
		return nil, fmt.Errorf("identity map kind must be ConfigMap or Secret, got %q", kind)
	}
	m, err := Parse(data)
	if err != nil {
		return nil, err
	}
	return New(m, o)
}
