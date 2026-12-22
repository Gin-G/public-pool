// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const chartValues = "../../charts/public-pool/values.yaml"

// The Go defaults must match the chart's values.yaml for every modelled key.
func TestDefaultsMatchChart(t *testing.T) {
	var fromChart Values
	got, err := Load(chartValues)
	if err != nil {
		t.Fatal(err)
	}
	fromChart = got
	if want := Defaults(); !reflect.DeepEqual(fromChart, want) {
		t.Fatalf("Defaults() drifted from %s\n chart: %+v\n    go: %+v", chartValues, fromChart, want)
	}
}

func TestOverlay(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.yaml")
	b := filepath.Join(dir, "b.yaml")
	must(t, os.WriteFile(a, []byte("global: {clusterName: one}\npreflight: {skip: [PF-A, PF-B]}\nplatform: {ingress: {mode: hubTunnel}}\n"), 0o600))
	must(t, os.WriteFile(b, []byte("engine: {site: {name: two}}\npreflight: {skip: [PF-C]}\n"), 0o600))
	v, err := Load(a, b)
	must(t, err)
	if v.SiteName() != "two" {
		t.Errorf("SiteName = %q, want two", v.SiteName())
	}
	if !reflect.DeepEqual(v.Preflight.Skip, []string{"PF-C"}) {
		t.Errorf("lists must be replaced, got %v", v.Preflight.Skip)
	}
	if v.Platform.Ingress.Mode != "hubTunnel" || !v.Platform.NetworkPolicy.Enabled {
		t.Errorf("maps must merge: %+v", v.Platform)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSizeLimits(t *testing.T) {
	l := SizeLimits{MaxCPU: "8", MaxMemory: "32Gi", MaxEphemeralStorage: "50Gi", MaxGPUs: 2,
		GPUResources: []string{"nvidia.com/gpu"}, NodeSelectorKeys: []string{"nvidia.com/gpu.product"}}
	ok := Flavor{Name: "gpu", CPU: "4", Memory: "16Gi", EphemeralStorage: "20Gi",
		GPU: GPU{Count: 1, ResourceName: "nvidia.com/gpu"}, NodeSelector: map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100-SXM4-80GB"}}
	if err := l.Check(ok); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]Flavor{
		"too much cpu":   {Name: "x", CPU: "16", Memory: "1Gi", EphemeralStorage: "1Gi"},
		"bad quantity":   {Name: "x", CPU: "lots", Memory: "1Gi", EphemeralStorage: "1Gi"},
		"too many gpus":  {Name: "x", CPU: "1", Memory: "1Gi", EphemeralStorage: "1Gi", GPU: GPU{Count: 3, ResourceName: "nvidia.com/gpu"}},
		"other gpu kind": {Name: "x", CPU: "1", Memory: "1Gi", EphemeralStorage: "1Gi", GPU: GPU{Count: 1, ResourceName: "amd.com/gpu"}},
		"selector key":   {Name: "x", CPU: "1", Memory: "1Gi", EphemeralStorage: "1Gi", NodeSelector: map[string]string{"kubernetes.io/hostname": "n1"}},
		"bad name":       {Name: "Big One", CPU: "1", Memory: "1Gi", EphemeralStorage: "1Gi"},
	} {
		if l.Check(f) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// The defaults allow no GPUs.
	if Defaults().Engine.Site.Capacity.Limits.Check(ok) == nil {
		t.Error("default limits allowed a GPU size")
	}
}
