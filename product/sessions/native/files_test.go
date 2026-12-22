// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package native

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Gin-G/public-pool/engine/homefiles"
)

// ADR-0039: a person's settings files end up in the session's home exactly
// as they wrote them, put there with no more rights than the session has.
func TestSettingsFiles(t *testing.T) {
	b, kube := backend(t)
	ctx := context.Background()
	route, ns := "abcdefghijklmnop", "pp-s-jane"
	markReady(t, kube, ns, "s-"+route)
	files := []homefiles.File{
		{Path: ".bashrc", Content: "PS1='$(HOME) $$ \\n %s'\nalias q=\"echo 'hi'\"\n"},
		{Path: ".config/app/settings.json", Content: "{}\n"},
		{Path: "-n", Content: "-e x\n"},
		{Path: "empty", Content: ""},
	}
	if st := b.Handle(ctx, order("session.v1", route, "jane-sub", SessionPayload{Template: jupyter, Flavor: "small", Files: files})); st.State != "running" {
		t.Fatalf("start: %+v", st)
	}
	p, _ := kube.CoreV1().Pods(ns).Get(ctx, "s-"+route, metav1.GetOptions{})
	if len(p.Spec.InitContainers) != 2 {
		t.Fatalf("init containers: %+v", p.Spec.InitContainers)
	}
	names, c := p.Spec.InitContainers[0], p.Spec.InitContainers[1]
	if c.Image != p.Spec.Containers[0].Image || c.SecurityContext == nil || *c.SecurityContext.AllowPrivilegeEscalation ||
		c.SecurityContext.String() != names.SecurityContext.String() || len(c.VolumeMounts) != 1 || c.VolumeMounts[0].Name != "home" {
		t.Fatalf("settings container: %+v", c)
	}

	// Run it, as the kubelet would: "$$" becomes "$".
	home := t.TempDir()
	var argv []string
	for i, a := range c.Command {
		if i > 2 { // the script itself has no $( or $$
			a = strings.ReplaceAll(a, "$$", "$")
		}
		if a == c.VolumeMounts[0].MountPath {
			a = home
		}
		argv = append(argv, a)
	}
	if strings.Contains(c.Command[2], "$(") || strings.Contains(c.Command[2], "$$") {
		t.Fatal("Kubernetes would change the script")
	}
	if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, f := range homefiles.ForLogin(files) {
		got, err := os.ReadFile(filepath.Join(home, f.Path))
		if err != nil || string(got) != f.Content {
			t.Errorf("%s: %q %v, want %q", f.Path, got, err, f.Content)
		}
		if st, err := os.Stat(filepath.Join(home, f.Path)); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v %v", f.Path, st, err)
		}
	}

	// The agent doesn't take the hub's word for it.
	if st := b.Handle(ctx, order("session.v1", "bcdefghijklmnopa", "jane-sub", SessionPayload{Template: jupyter, Flavor: "small",
		Files: []homefiles.File{{Path: "../../etc/passwd", Content: "x"}}})); st.State != "failed" || st.Reason != "SettingsInvalid" {
		t.Fatalf("a path outside the home: %+v", st)
	}
}
