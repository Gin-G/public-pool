// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package checks

import (
	"context"
	"os"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/Gin-G/public-pool/engine/agent/preflight"
	"github.com/Gin-G/public-pool/product/config"
	"github.com/Gin-G/public-pool/product/identity/allocate"
)

func TestAllocatePermissions(t *testing.T) {
	v := config.Defaults()
	v.PublicPool.IdentityMapping.Provider = "allocate"
	v.PublicPool.IdentityMapping.Allocate.ConfigMap = "pp-identity-allocations"
	got := map[string]bool{}
	for _, p := range Extensions(v).Permissions {
		if p.Resource == "configmaps" {
			got[p.Verb+" "+p.Name] = true
		}
	}
	for _, want := range []string{"get pp-identity-allocations", "update pp-identity-allocations", "create "} {
		if !got[want] {
			t.Errorf("missing %q in %v", want, got)
		}
	}
}

func TestIdentityMapCheck(t *testing.T) {
	example, err := os.ReadFile("../../examples/identity-map.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cm := func(data string) *corev1.ConfigMap {
		return &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "identity-map", Namespace: "public-pool"},
			Data:       map[string]string{"map.yaml": data},
		}
	}
	im := config.Defaults().PublicPool.IdentityMapping
	im.Static.Ref.Name = "identity-map"
	alloc := config.Defaults().PublicPool.IdentityMapping
	alloc.Provider, alloc.Allocate.ConfigMap = "allocate", "pp-identity-allocations"
	badAlloc := alloc
	badAlloc.Allocate.UIDStart = 10

	cases := []struct {
		name   string
		im     config.IdentityMapping
		obj    *corev1.ConfigMap
		reason string
	}{
		{"valid example", im, cm(string(example)), "Loaded"},
		{"missing configmap", im, nil, "NotFound"},
		{"invalid map", im, cm("apiVersion: public-pool.io/v1alpha1\nkind: StaticIdentityMap\nusers: [{sub: a, username: a, uid: 0, gid: 1}]\n"), "Invalid"},
		{"typo", im, cm("apiVersion: public-pool.io/v1alpha1\nkind: StaticIdentityMap\nversion: x\nuser: []\n"), "ParseError"},
		{"not configured", config.Defaults().PublicPool.IdentityMapping, nil, "NotConfigured"},
		{"allocate, nothing yet", alloc, nil, "Loaded"},
		{"allocate, some handed out", alloc, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "pp-identity-allocations", Namespace: "public-pool"},
			Data: map[string]string{"next": "200001", allocate.Key("a"): "200000"}}, "Loaded"},
		{"allocate, bad range", badAlloc, nil, "Invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kube := fake.NewClientset()
			if tc.obj != nil {
				kube = fake.NewClientset(tc.obj)
			}
			env := &preflight.Env{Kube: kube, SystemNamespace: "public-pool"}
			got := checkIdentityMap(tc.im).Run(context.Background(), env)
			if got.Reason != tc.reason {
				t.Errorf("reason %q (%s), want %q", got.Reason, got.Message, tc.reason)
			}
		})
	}
}
