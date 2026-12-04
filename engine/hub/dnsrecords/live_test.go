// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package dnsrecords

import (
	"context"
	"io"
	"log/slog"
	"os"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/Gin-G/public-pool-src/engine/config"
	"github.com/Gin-G/public-pool-src/engine/hub/tunnel"
)

// TestLiveFence runs the real reconciler, as the hub's ServiceAccount, against
// an API server with the chart's DNSEndpoint CRD stand-in and admission
// policy (deploy/k3s-local/dns-fence.sh): everything the hub writes must be
// admitted. Skipped unless RP_DNS_KUBECONFIG (a hub token) and
// RP_DNS_VALUES (the rendered hub.yaml) are set.
func TestLiveFence(t *testing.T) {
	kc, vals := os.Getenv("RP_DNS_KUBECONFIG"), os.Getenv("RP_DNS_VALUES")
	if kc == "" || vals == "" {
		t.Skip("RP_DNS_KUBECONFIG and RP_DNS_VALUES not set")
	}
	v, err := config.Load(vals)
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := tunnel.ParseHosts(v.Runtime.SessionHost)
	if err != nil {
		t.Fatal(err)
	}
	rc, err := clientcmd.BuildConfigFromFlags("", kc)
	if err != nil {
		t.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(rc)
	if err != nil {
		t.Fatal(err)
	}
	sites := []string{"alpha", "beta"}
	r := &Reconciler{Client: dyn, Config: v.Runtime.SessionRecords, HostFor: hosts.HostFor,
		Sites: func(context.Context) ([]string, error) { return slices.Clone(sites), nil },
		Log:   slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := context.Background()
	if changed, err := r.Sync(ctx); err != nil || len(changed) != 2 {
		t.Fatalf("create: %v %v", changed, err)
	}
	if changed, err := r.Sync(ctx); err != nil || len(changed) != 0 {
		t.Fatalf("steady (the API server's copy compares equal): %v %v", changed, err)
	}
	sites = []string{"beta", "gamma"}
	if changed, err := r.Sync(ctx); err != nil || len(changed) != 2 {
		t.Fatalf("leave and join: %v %v", changed, err)
	}
	list, err := dyn.Resource(GVR).Namespace(r.Config.Namespace).List(ctx, metav1.ListOptions{LabelSelector: Label})
	if err != nil || len(list.Items) != 2 {
		t.Fatalf("list: %v %v", list, err)
	}
	if os.Getenv("RP_DNS_KEEP") == "" {
		sites = nil
		if _, err := r.Sync(ctx); err != nil {
			t.Fatalf("delete: %v", err)
		}
	}
}
