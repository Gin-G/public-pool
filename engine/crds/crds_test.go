// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package crds_test validates every CRD in engine/crds and product/crds with
// the API server's own CRD validation, offline. It catches what a schema lint
// misses, e.g. non-structural schemas (additionalProperties next to properties).
package crds_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/validation"
	"sigs.k8s.io/yaml"
)

func TestCRDsAreValid(t *testing.T) {
	files, err := filepath.Glob("*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	product, _ := filepath.Glob("../../product/crds/*.yaml")
	files = append(files, product...)
	if len(files) < 5 {
		t.Fatalf("expected at least 5 CRD files, found %v", files)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			var v1 apiextv1.CustomResourceDefinition
			if err := yaml.UnmarshalStrict(data, &v1); err != nil {
				t.Fatalf("parse: %v", err)
			}
			apiextv1.SetObjectDefaults_CustomResourceDefinition(&v1)
			var internal apiextensions.CustomResourceDefinition
			if err := apiextv1.Convert_v1_CustomResourceDefinition_To_apiextensions_CustomResourceDefinition(&v1, &internal, nil); err != nil {
				t.Fatalf("convert: %v", err)
			}
			for _, e := range validation.ValidateCustomResourceDefinition(context.Background(), &internal) {
				t.Error(e)
			}
		})
	}
}

// The chart installs CRDs from charts/public-pool/files/crds (Helm can't read
// files outside the chart). Those copies must match the sources exactly.
func TestChartCopiesInSync(t *testing.T) {
	sources, _ := filepath.Glob("*.yaml")
	product, _ := filepath.Glob("../../product/crds/*.yaml")
	sources = append(sources, product...)
	copies, _ := filepath.Glob("../../charts/public-pool/files/crds/*.yaml")
	if len(copies) != len(sources) {
		t.Errorf("chart has %d CRD copies, sources have %d", len(copies), len(sources))
	}
	for _, src := range sources {
		want, _ := os.ReadFile(src)
		got, err := os.ReadFile(filepath.Join("../../charts/public-pool/files/crds", filepath.Base(src)))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: chart copy out of date; run: cp engine/crds/*.yaml product/crds/*.yaml charts/public-pool/files/crds/", filepath.Base(src))
		}
	}
}
