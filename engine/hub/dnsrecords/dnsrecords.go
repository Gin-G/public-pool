// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package dnsrecords keeps one ExternalDNS DNSEndpoint per site, naming that
// site's sessions host (ADR-0029 §6), so approving a site publishes its DNS
// record and removing it withdraws the record, with no wildcard DNS.
//
// The hub writes only DNSEndpoints, only in its own namespace, only with its
// label; the chart's admission policy refuses any other name, record type,
// target or TTL from the hub's ServiceAccount, so the hub can't point any
// other name anywhere.
package dnsrecords

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"sort"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/Gin-G/public-pool-src/engine/config"
)

// GVR is ExternalDNS's DNSEndpoint resource (its CRD source).
var GVR = schema.GroupVersionResource{Group: "externaldns.k8s.io", Version: "v1alpha1", Resource: "dnsendpoints"}

// Label marks the DNSEndpoints this package owns; only those are ever
// updated or deleted.
const Label = "public-pool.io/sessions-record"

// Config is runtime.sessionRecords in the hub's config.
type Config = config.SessionRecords

// Property is an ExternalDNS provider-specific setting.
type Property = config.DNSProperty

// Reconciler makes the DNSEndpoints match the sites.
type Reconciler struct {
	Client dynamic.Interface
	Config Config
	// Sites lists the sites that should have a record.
	Sites func(context.Context) ([]string, error)
	// HostFor is the site's sessions host (tunnel.Hosts.HostFor).
	HostFor func(site string) string
	Log     *slog.Logger
}

func (r *Reconciler) spec(site string) map[string]any {
	targets := make([]any, len(r.Config.Targets))
	for i, t := range r.Config.Targets {
		targets[i] = t
	}
	ep := map[string]any{
		"dnsName":    r.HostFor(site),
		"recordType": r.Config.RecordType,
		"targets":    targets,
	}
	if r.Config.TTL > 0 {
		ep["recordTTL"] = r.Config.TTL
	}
	if len(r.Config.ProviderSpecific) > 0 {
		ps := make([]any, len(r.Config.ProviderSpecific))
		for i, p := range r.Config.ProviderSpecific {
			ps[i] = map[string]any{"name": p.Name, "value": p.Value}
		}
		ep["providerSpecific"] = ps
	}
	return map[string]any{"endpoints": []any{ep}}
}

func (r *Reconciler) object(site string) *unstructured.Unstructured {
	o := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": GVR.GroupVersion().String(),
		"kind":       "DNSEndpoint",
		"metadata": map[string]any{
			"name":      r.Config.NamePrefix + site,
			"namespace": r.Config.Namespace,
			"labels": map[string]any{
				Label:                          site,
				"app.kubernetes.io/managed-by": "public-pool-hub",
			},
		},
		"spec": r.spec(site),
	}}
	return o
}

// Sync creates, updates and deletes DNSEndpoints until there is exactly one
// per site, and returns what it changed.
func (r *Reconciler) Sync(ctx context.Context) (changed []string, err error) {
	sites, err := r.Sites(ctx)
	if err != nil {
		return nil, fmt.Errorf("list sites: %w", err)
	}
	want := map[string]bool{}
	for _, s := range sites {
		want[s] = true
	}
	res := r.Client.Resource(GVR).Namespace(r.Config.Namespace)
	have, err := res.List(ctx, metav1.ListOptions{LabelSelector: Label})
	if err != nil {
		return nil, fmt.Errorf("list DNSEndpoints: %w", err)
	}
	seen := map[string]bool{}
	for i := range have.Items {
		o := &have.Items[i]
		site := o.GetLabels()[Label]
		if !want[site] || o.GetName() != r.Config.NamePrefix+site || seen[site] {
			if err := res.Delete(ctx, o.GetName(), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return changed, fmt.Errorf("delete %s: %w", o.GetName(), err)
			}
			changed = append(changed, "-"+o.GetName())
			continue
		}
		seen[site] = true
		spec := r.spec(site)
		if got, _, _ := unstructured.NestedMap(o.Object, "spec"); reflect.DeepEqual(normal(got), normal(spec)) {
			continue
		}
		o.Object["spec"] = spec
		if _, err := res.Update(ctx, o, metav1.UpdateOptions{}); err != nil {
			return changed, fmt.Errorf("update %s: %w", o.GetName(), err)
		}
		changed = append(changed, "~"+o.GetName())
	}
	sort.Strings(sites)
	for _, s := range sites {
		if seen[s] {
			continue
		}
		if _, err := res.Create(ctx, r.object(s), metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return changed, fmt.Errorf("create record for %s: %w", s, err)
		}
		changed = append(changed, "+"+r.Config.NamePrefix+s)
	}
	return changed, nil
}

// normal makes a spec read back from the API server comparable with one
// built here (numbers come back as int64, lists as []any).
func normal(m map[string]any) any {
	var walk func(v any) any
	walk = func(v any) any {
		switch t := v.(type) {
		case map[string]any:
			out := map[string]any{}
			for k, x := range t {
				out[k] = walk(x)
			}
			return out
		case []any:
			out := make([]any, len(t))
			for i, x := range t {
				out[i] = walk(x)
			}
			return out
		case []string:
			out := make([]any, len(t))
			for i, x := range t {
				out[i] = x
			}
			return out
		case int:
			return int64(t)
		case float64:
			return int64(t)
		}
		return v
	}
	return walk(m)
}

// Run syncs now and then every interval until ctx ends. Failures are logged
// (once per distinct error) and counted; the next round retries.
func (r *Reconciler) Run(ctx context.Context, every time.Duration, failed func()) {
	t := time.NewTicker(every)
	defer t.Stop()
	last := ""
	for {
		changed, err := r.Sync(ctx)
		if len(changed) > 0 {
			r.Log.Info("sessions DNS records", "changed", changed)
		}
		switch {
		case err != nil:
			failed()
			if err.Error() != last {
				r.Log.Error("sessions DNS records (is ExternalDNS's DNSEndpoint CRD installed?)", "err", err)
			}
			last = err.Error()
		case last != "":
			r.Log.Info("sessions DNS records in sync again")
			last = ""
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
