// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A site may pin an image from a registry its allowedRegistries doesn't list
// (ADR-0034 §1): the agent must start. The values stop short of a hub URL, so
// the run ends at the next check instead of asking a hub to join.
func TestPinsMayNameAnyRegistry(t *testing.T) {
	run := func(pin string) string {
		f := filepath.Join(t.TempDir(), "values.yaml")
		if err := os.WriteFile(f, []byte("publicPool: {sessions: {allowedRegistries: [quay.io], imagePins: [\""+pin+"\"]}}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if code := runJoin([]string{"--values", f}, &out, true); code != 2 {
			t.Fatalf("exit code %d: %s", code, out.String())
		}
		return out.String()
	}
	if got := run("docker.io/codercom/code-server@sha256:" + strings.Repeat("a", 64)); strings.Contains(got, "imagePins") || !strings.Contains(got, "hubURL are required") {
		t.Errorf("the pin was refused: %s", got)
	}
	if got := run("not a pin"); !strings.Contains(got, "imagePins") {
		t.Errorf("a malformed pin was accepted: %s", got)
	}
}
