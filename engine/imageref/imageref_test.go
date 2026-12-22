// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package imageref

import "testing"

func TestRegistryAllowed(t *testing.T) {
	allowed := []string{"quay.io/jupyter", "docker.io/codercom/code-server", "ghcr.io/gin-g/", "registry.example.org"}
	for image, want := range map[string]bool{
		"quay.io/jupyter/minimal-notebook:lab-4.6.6":       true,
		"quay.io/jupyter/minimal-notebook@sha256:" + hex64: true,
		"docker.io/codercom/code-server:4.145.2":           true,
		"codercom/code-server:4.145.2":                     true, // Docker Hub, named without its registry
		"ghcr.io/gin-g/rstudio-server@sha256:" + hex64:     true,
		"registry.example.org/anything/at:all":             true,
		// Path boundaries only.
		"quay.io/jupyterevil/x:1":               false,
		"docker.io/codercom/code-server-evil:1": false,
		"docker.io/codercom/other:1":            false,
		"quay.io/other/x:1":                     false,
		"registry.example.org.evil.io/x:1":      false,
		"ghcr.io/gin-g-evil/x:1":                false,
		"docker.io/library/busybox:1":           false,
		"evil.example/quay.io/jupyter/x:1":      false,
	} {
		if got := RegistryAllowed(image, allowed); got != want {
			t.Errorf("%s: %v, want %v", image, got, want)
		}
	}
	// Empty allows nothing (ADR-0026).
	if RegistryAllowed("quay.io/jupyter/minimal-notebook:lab-4.6.6", nil) || RegistryAllowed("x/y:1", []string{}) {
		t.Error("an empty allowlist allowed an image")
	}
	// "*" allows any registry (ADR-0034).
	if !RegistryAllowed("evil.example/x:1", []string{"quay.io", " * "}) || !AnyRegistry([]string{"*"}) || AnyRegistry([]string{"quay.io"}) {
		t.Error(`"*" should allow any registry`)
	}
}

func TestPinned(t *testing.T) {
	if Pinned("quay.io/jupyter/x:1") || !Pinned("quay.io/jupyter/x:1@sha256:"+hex64) || !Pinned("quay.io/jupyter/x@sha256:"+hex64) {
		t.Error("Pinned")
	}
}

func TestCheck(t *testing.T) {
	for image, ok := range map[string]bool{
		"quay.io/jupyter/x:1":               true,
		"quay.io/jupyter/x@sha256:" + hex64: true,
		"quay.io/jupyter/x":                 false,
		"quay.io/jupyter/x:latest":          false,
		"Quay.io/x:1":                       false,
	} {
		if err := Check(image); (err == nil) != ok {
			t.Errorf("%s: %v", image, err)
		}
	}
}

const hex64 = "ed478d4a84d430fee9f2e644dba157fddb2eea07cb6c61bd6aed5a7e96495f64"

func TestCanonical(t *testing.T) {
	for in, want := range map[string]string{
		"codercom/code-server:4.1":           "docker.io/codercom/code-server:4.1",
		"busybox:1.37":                       "docker.io/busybox:1.37",
		"docker.io/tsl0922/ttyd:1.7":         "docker.io/tsl0922/ttyd:1.7",
		"quay.io/jupyter/minimal-notebook:x": "quay.io/jupyter/minimal-notebook:x",
		"localhost:5000/x:1":                 "localhost:5000/x:1",
	} {
		if got := Canonical(in); got != want {
			t.Errorf("Canonical(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPins(t *testing.T) {
	const d1 = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	const d2 = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	allowed := []string{"quay.io/jupyter", "docker.io/codercom/code-server"}
	p, err := ParsePins([]string{"quay.io/jupyter/scipy-notebook:2026-11-30@" + d1, "codercom/code-server@" + d2}, allowed)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := p.For("quay.io/jupyter/scipy-notebook:lab-4@" + d2); !ok || got != "quay.io/jupyter/scipy-notebook:2026-11-30@"+d1 {
		t.Fatalf("pin for another digest of the same repository: %q %v", got, ok)
	}
	if got, ok := p.For("docker.io/codercom/code-server:4@" + d1); !ok || got != "docker.io/codercom/code-server@"+d2 {
		t.Fatalf("pin named without docker.io: %q %v", got, ok)
	}
	if _, ok := p.For("quay.io/jupyter/minimal-notebook@" + d1); ok {
		t.Fatal("a pin applied to another repository")
	}
	for _, bad := range [][]string{
		{"quay.io/jupyter/scipy-notebook:2026-11-30"},            // tag only
		{"ghcr.io/evil/x@" + d1},                                 // registry not allowed
		{"quay.io/jupyter/x@" + d1, "quay.io/jupyter/x:1@" + d2}, // twice
		{"quay.io/jupyter/x@sha256:short"},                       // malformed
	} {
		if _, err := ParsePins(bad, allowed); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	if Repository("codercom/code-server:4") != "docker.io/codercom/code-server" || Repository("quay.io:443/a/b@"+d1) != "quay.io:443/a/b" {
		t.Fatal("Repository")
	}
	if Digest("x@"+d1) != d1 || Digest("x:1") != "" {
		t.Fatal("Digest")
	}
}
