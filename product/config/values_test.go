// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"reflect"
	"testing"
)

func TestDefaultsMatchChart(t *testing.T) {
	got, err := Load("../../charts/public-pool/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if want := Defaults(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Defaults() drifted from the chart\n chart: %+v\n    go: %+v", got, want)
	}
}
