// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestSecret: a secret comes from $NAME_FILE when set (the chart mounts
// Secrets as files, ADR-0028 §6), else from $NAME.
func TestSecret(t *testing.T) {
	f := filepath.Join(t.TempDir(), "uri")
	if err := os.WriteFile(f, []byte("postgres://x\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PP_TEST_SECRET", "from-env")
	if got, err := secret("PP_TEST_SECRET"); err != nil || got != "from-env" {
		t.Fatalf("env: %q %v", got, err)
	}
	t.Setenv("PP_TEST_SECRET_FILE", f)
	if got, err := secret("PP_TEST_SECRET"); err != nil || got != "postgres://x" {
		t.Fatalf("file: %q %v", got, err)
	}
	t.Setenv("PP_TEST_SECRET_FILE", f+".missing")
	if _, err := secret("PP_TEST_SECRET"); err == nil {
		t.Fatal("a missing file must be an error, not a fallback")
	}
}
