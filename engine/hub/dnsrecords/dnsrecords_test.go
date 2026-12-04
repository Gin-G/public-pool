// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package dnsrecords

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
)

func TestSync(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{GVR: "DNSEndpointList"})
	sites := []string{"alpha", "beta"}
	r := &Reconciler{
		Client: client,
		Config: Config{Enabled: true, Namespace: "rp", NamePrefix: "rp-hub-sessions-", RecordType: "CNAME",
			Targets: []string{"pool.example.org"}, TTL: 300,
			ProviderSpecific: []Property{{Name: "external-dns.alpha.kubernetes.io/cloudflare-proxied", Value: "true"}}},
		Sites:   func(context.Context) ([]string, error) { return slices.Clone(sites), nil },
		HostFor: func(s string) string { return "pool-sessions-" + s + ".example.org" },
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	res := client.Resource(GVR).Namespace("rp")

	// Someone else's DNSEndpoint in the namespace is never touched.
	other := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "externaldns.k8s.io/v1alpha1", "kind": "DNSEndpoint",
		"metadata": map[string]any{"name": "theirs", "namespace": "rp"},
		"spec":     map[string]any{"endpoints": []any{}},
	}}
	if _, err := res.Create(ctx, other, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	changed, err := r.Sync(ctx)
	if err != nil || len(changed) != 2 {
		t.Fatalf("first sync: %v %v", changed, err)
	}
	o, err := res.Get(ctx, "rp-hub-sessions-alpha", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	eps, _, _ := unstructured.NestedSlice(o.Object, "spec", "endpoints")
	ep := eps[0].(map[string]any)
	if len(eps) != 1 || ep["dnsName"] != "pool-sessions-alpha.example.org" || ep["recordType"] != "CNAME" {
		t.Fatalf("record: %v", eps)
	}

	if changed, err := r.Sync(ctx); err != nil || len(changed) != 0 {
		t.Fatalf("a second sync changes nothing: %v %v", changed, err)
	}

	// A record edited by hand is put back.
	_ = unstructured.SetNestedSlice(o.Object, []any{map[string]any{"dnsName": "pool.example.org", "recordType": "A", "targets": []any{"203.0.113.9"}}}, "spec", "endpoints")
	if _, err := res.Update(ctx, o, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if changed, err := r.Sync(ctx); err != nil || !slices.Equal(changed, []string{"~rp-hub-sessions-alpha"}) {
		t.Fatalf("restore: %v %v", changed, err)
	}

	// A site that leaves loses its record; a new one gets one.
	sites = []string{"beta", "gamma"}
	changed, err = r.Sync(ctx)
	if err != nil || !slices.Equal(changed, []string{"-rp-hub-sessions-alpha", "+rp-hub-sessions-gamma"}) {
		t.Fatalf("leave/join: %v %v", changed, err)
	}
	if _, err := res.Get(ctx, "theirs", metav1.GetOptions{}); err != nil {
		t.Fatalf("unlabelled DNSEndpoint was touched: %v", err)
	}
}

func TestCheck(t *testing.T) {
	ok := Config{Enabled: true, Namespace: "rp", NamePrefix: "x-", RecordType: "CNAME", Targets: []string{"pool.example.org"}}
	if err := ok.Check(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Config{
		{Enabled: true, Namespace: "rp", NamePrefix: "x-", RecordType: "TXT", Targets: []string{"a"}},
		{Enabled: true, Namespace: "rp", NamePrefix: "x-", RecordType: "CNAME", Targets: []string{"a", "b"}},
		{Enabled: true, Namespace: "rp", NamePrefix: "x-", RecordType: "A"},
		{Enabled: true, RecordType: "A", Targets: []string{"203.0.113.1"}},
	} {
		if c.Check() == nil {
			t.Errorf("accepted %+v", c)
		}
	}
}
