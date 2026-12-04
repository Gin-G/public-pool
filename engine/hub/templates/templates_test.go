// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package templates_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/Gin-G/public-pool-src/engine/api"
	engineconfig "github.com/Gin-G/public-pool-src/engine/config"
	"github.com/Gin-G/public-pool-src/engine/hub/enrollment"
	"github.com/Gin-G/public-pool-src/engine/hub/store"
	"github.com/Gin-G/public-pool-src/engine/proof"

	"github.com/Gin-G/public-pool-src/engine/hub/store/storetest"
	"github.com/Gin-G/public-pool-src/engine/hub/templates"
	"github.com/Gin-G/public-pool-src/engine/imageref"
)

// digest pins a test image (ADR-0028 §1: templates are pinned by digest).
const digest = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestImageRefs(t *testing.T) {
	for img, ok := range map[string]bool{
		"quay.io/jupyter/minimal-notebook:lab-4.6.6": true,
		"docker.io/tsl0922/ttyd:1.7.8":               true,
		"codercom/code-server:4.145.2":               true,
		"registry.local:5000/team/img@sha256:" + "a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0a1b2": true,
		"docker.io/tsl0922/ttyd":        false, // not pinned
		"docker.io/tsl0922/ttyd:latest": false,
		"Docker.io/x:1":                 false,
		"x:1; rm -rf /":                 false,
	} {
		if err := imageref.Check(img); (err == nil) != ok {
			t.Errorf("%s: %v", img, err)
		}
	}
	allowed := []string{"quay.io", "docker.io", "ghcr.io/my-org"}
	for img, ok := range map[string]bool{
		"quay.io/jupyter/x:1":    true,
		"tsl0922/ttyd:1":         true, // docker.io implied
		"ghcr.io/my-org/x:1":     true,
		"ghcr.io/other/x:1":      false,
		"evil.example/quay.io:1": false,
	} {
		if imageref.RegistryAllowed(img, allowed) != ok {
			t.Errorf("registry %s: want %v", img, ok)
		}
	}
}

func TestCatalogAndSites(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	svc := &templates.Service{Store: st}
	seed := []templates.Template{
		{Name: "jupyterlab", Kind: "jupyterlab", Image: "quay.io/jupyter/minimal-notebook:lab-4.6.6" + digest, Title: "JupyterLab"},
		{Name: "terminal", Kind: "terminal", Image: "docker.io/tsl0922/ttyd:1.7.8" + digest, Title: "Web terminal"},
	}
	if n, err := svc.Seed(ctx, seed); err != nil || n != 2 {
		t.Fatalf("seed: %d %v", n, err)
	}
	// Seeding happens once, even after the catalog is emptied.
	if err := svc.Delete(ctx, "op", "terminal"); err != nil {
		t.Fatal(err)
	}
	if n, _ := svc.Seed(ctx, seed); n != 0 {
		t.Fatalf("seeded again: %d", n)
	}
	var ve templates.ValidationError
	if err := svc.Save(ctx, "op", templates.Template{Name: "bad", Kind: "terminal", Image: "docker.io/x/y:latest", Title: "Bad"}, true); !errors.As(err, &ve) {
		t.Fatalf("latest accepted: %v", err)
	}
	// A tag alone isn't enough: the registry could move it (ADR-0028 §1).
	if err := svc.Save(ctx, "op", templates.Template{Name: "tagonly", Kind: "terminal", Image: "docker.io/x/y:1", Title: "Tag only"}, true); !errors.As(err, &ve) {
		t.Fatalf("tag-only image: %v", err)
	}
	if err := svc.Save(ctx, "op", templates.Template{Name: "jupyterlab", Kind: "jupyterlab", Image: "quay.io/x:1" + digest, Title: "Dup"}, true); !errors.As(err, &ve) {
		t.Fatalf("duplicate accepted: %v", err)
	}
	if err := svc.Save(ctx, "op", templates.Template{Name: "pytorch", Kind: "jupyterlab", Image: "quay.io/jupyter/pytorch-notebook:2026-11-03" + digest, Title: "PyTorch", Enabled: true}, true); err != nil {
		t.Fatal(err)
	}
	if err := svc.Save(ctx, "op", templates.Template{Name: "private", Kind: "jupyterlab", Image: "registry.example.org/lab:1" + digest, Title: "Private", Enabled: true}, true); err != nil {
		t.Fatal(err)
	}
	if err := svc.Save(ctx, "op", templates.Template{Name: "desk", Kind: "desktop", Image: "docker.io/x/desk:1" + digest, Title: "Desktop", Enabled: true}, true); err != nil {
		t.Fatal(err)
	}

	// A site from its offer: two kinds, two sizes, three registries.
	caps := templates.ParseCaps(json.RawMessage(`{"kinds":["jupyterlab","terminal"],"flavors":[{"name":"small"},{"name":"large"}],"allowedRegistries":["quay.io","docker.io","ghcr.io"]}`))
	names := func() map[string][]string {
		ts, err := svc.Launchable(ctx, "site-a", caps)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string][]string{}
		for _, x := range ts {
			out[x.Name] = x.Sizes
		}
		return out
	}
	got := names()
	if len(got) != 2 || len(got["jupyterlab"]) != 2 || len(got["pytorch"]) != 2 {
		t.Fatalf("launchable: %v (desktop: no kind; private: registry not allowed)", got)
	}
	all, _ := svc.ForSite(ctx, "site-a", caps)
	for _, x := range all {
		if (x.Name == "private" || x.Name == "desk") && x.Blocked == "" {
			t.Errorf("%s should be blocked here", x.Name)
		}
	}
	// ADR-0026: a site that lists no registries allows none; one that
	// requires digests gets only digest-pinned images; an agent from before
	// ADR-0019 (no list at all) decides for itself.
	launchable := func(offer string) map[string]bool {
		ts, err := svc.Launchable(ctx, "site-a", templates.ParseCaps(json.RawMessage(offer)))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, x := range ts {
			out[x.Name] = true
		}
		return out
	}
	if got := launchable(`{"kinds":["jupyterlab"],"flavors":[{"name":"small"}],"allowedRegistries":[]}`); len(got) != 0 {
		t.Errorf("empty allowlist: %v", got)
	}
	if got := launchable(`{"kinds":["jupyterlab"],"flavors":[{"name":"small"}]}`); !got["private"] {
		t.Errorf("older agent (no list): %v", got)
	}
	// A template saved before images had to be pinned (ADR-0028 §1) isn't
	// offered where the site requires digests.
	if _, err := svc.Store.Pool.Exec(ctx, `INSERT INTO engine.templates (name, kind, image, title, enabled, updated_at, updated_by)
		VALUES ('legacy', 'jupyterlab', 'quay.io/jupyter/old:1', 'Legacy', true, now(), 'test')`); err != nil {
		t.Fatal(err)
	}
	if got := launchable(`{"kinds":["jupyterlab"],"flavors":[{"name":"small"}],"allowedRegistries":["quay.io"],"requireDigest":true}`); got["legacy"] || !got["jupyterlab"] {
		t.Errorf("requireDigest: tag-only images must not be offered, pinned ones must: %v", got)
	}
	if _, err := svc.Store.Pool.Exec(ctx, "DELETE FROM engine.templates WHERE name = 'legacy'"); err != nil {
		t.Fatal(err)
	}

	// The operator turns one off pool-wide.
	pt, _ := svc.Get(ctx, "pytorch")
	pt.Enabled = false
	if err := svc.Save(ctx, "op", pt, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := names()["pytorch"]; ok {
		t.Fatal("disabled in the catalog, still launchable")
	}
}

func TestSiteChoices(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	svc := &templates.Service{Store: st}
	if _, err := svc.Seed(ctx, []templates.Template{{Name: "jupyterlab", Kind: "jupyterlab", Image: "quay.io/jupyter/minimal-notebook:lab-4.6.6" + digest, Title: "JupyterLab"}}); err != nil {
		t.Fatal(err)
	}
	joinSite(t, st, "site-a")
	caps := templates.Caps{Kinds: []string{"jupyterlab"}, Sizes: []string{"small", "large"},
		Flavors: []engineconfig.Flavor{{Name: "small", CPU: "1", Memory: "2Gi", EphemeralStorage: "5Gi"}, {Name: "large", CPU: "4", Memory: "8Gi", EphemeralStorage: "5Gi"}},
		Limits:  engineconfig.SizeLimits{MaxCPU: "8", MaxMemory: "32Gi", MaxEphemeralStorage: "50Gi", MaxGPUs: 1, GPUResources: []string{"nvidia.com/gpu"}}}
	if err := svc.SetSite(ctx, "admin", "site-a", "jupyterlab", true, []string{"small"}); err != nil {
		t.Fatal(err)
	}
	ts, _ := svc.Launchable(ctx, "site-a", caps)
	if len(ts) != 1 || len(ts[0].Sizes) != 1 || ts[0].Sizes[0] != "small" {
		t.Fatalf("sizes limited: %+v", ts)
	}
	if err := svc.SetSite(ctx, "admin", "site-a", "jupyterlab", false, nil); err != nil {
		t.Fatal(err)
	}
	if ts, _ := svc.Launchable(ctx, "site-a", caps); len(ts) != 0 {
		t.Fatalf("turned off at the site, still launchable: %+v", ts)
	}
	if err := svc.SetSite(ctx, "admin", "site-a", "nope", true, nil); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("unknown template: %v", err)
	}

	// Sizes set in the hub (ADR-0021): the first change takes over the chart's sizes.
	if err := svc.SetSite(ctx, "admin", "site-a", "jupyterlab", true, nil); err != nil {
		t.Fatal(err)
	}
	gpu := engineconfig.Flavor{Name: "gpu", CPU: "4", Memory: "16Gi", EphemeralStorage: "20Gi", GPU: engineconfig.GPU{Count: 1, ResourceName: "nvidia.com/gpu"}}
	if err := svc.SaveSize(ctx, "admin", "site-a", gpu, caps); err != nil {
		t.Fatal(err)
	}
	sizes, custom, _ := svc.SiteSizes(ctx, "site-a", caps)
	if !custom || len(sizes) != 3 || sizes[2].Name != "gpu" {
		t.Fatalf("sizes after adding one: %+v", sizes)
	}
	ts, _ = svc.Launchable(ctx, "site-a", caps)
	if len(ts) != 1 || len(ts[0].Sizes) != 3 {
		t.Fatalf("templates get the new size: %+v", ts)
	}
	var ve templates.ValidationError
	big := gpu
	big.GPU.Count = 2
	if err := svc.SaveSize(ctx, "admin", "site-a", big, caps); !errors.As(err, &ve) {
		t.Fatalf("over the site's limits: %v", err)
	}
	// Limits lowered at the site: a size over them drops out until fixed.
	lower := caps
	lower.Limits.MaxGPUs = 0
	if sizes, _, _ := svc.SiteSizes(ctx, "site-a", lower); len(sizes) != 2 {
		t.Fatalf("size over new limits still offered: %+v", sizes)
	}
	for _, n := range []string{"small", "large"} {
		if err := svc.DeleteSize(ctx, "admin", "site-a", n, caps); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.DeleteSize(ctx, "admin", "site-a", "gpu", caps); !errors.As(err, &ve) {
		t.Fatalf("removing the last size: %v", err)
	}
}

// Networks set in the hub (ADR-0023): only inside the site's hubAllowedWithin.
func TestSiteNetworks(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	joinSite(t, st, "site-a")
	svc := &templates.Service{Store: st}
	var ve templates.ValidationError
	closed := templates.ParseCaps(json.RawMessage(`{"kinds":["terminal"]}`))
	hpc := engineconfig.AllowedNetwork{Name: "hpc-login", CIDR: "10.20.0.0/24", Ports: []engineconfig.NetworkPort{{Port: 22}}}
	if err := svc.SaveNetwork(ctx, "admin", "site-a", hpc, closed); !errors.As(err, &ve) {
		t.Fatalf("site allows none, but saved: %v", err)
	}
	open := templates.ParseCaps(json.RawMessage(`{"kinds":["terminal"],"hubAllowedWithin":["10.20.0.0/16"]}`))
	if err := svc.SaveNetwork(ctx, "admin", "site-a", hpc, open); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []engineconfig.AllowedNetwork{
		{Name: "wide", CIDR: "10.0.0.0/8"},
		{Name: "metadata", CIDR: "169.254.169.254/32"},
		{Name: "bad port", CIDR: "10.20.1.0/24", Ports: []engineconfig.NetworkPort{{Port: 70000}}},
	} {
		if err := svc.SaveNetwork(ctx, "admin", "site-a", bad, open); !errors.As(err, &ve) {
			t.Fatalf("%s saved: %v", bad.Name, err)
		}
	}
	if nets, err := svc.LaunchNetworks(ctx, "site-a", open); err != nil || len(nets) != 1 || nets[0].CIDR != "10.20.0.0/24" {
		t.Fatalf("launch networks: %+v %v", nets, err)
	}
	// The site narrows its range: the entry stays listed, with why, but isn't sent.
	if nets, _ := svc.LaunchNetworks(ctx, "site-a", closed); len(nets) != 0 {
		t.Fatalf("sent outside the site's range: %+v", nets)
	}
	if rows, _ := svc.SiteNetworks(ctx, "site-a", closed); len(rows) != 1 || rows[0].Problem == "" {
		t.Fatalf("rows: %+v", rows)
	}
	if err := svc.DeleteNetwork(ctx, "admin", "site-a", "hpc-login"); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteNetwork(ctx, "admin", "site-a", "hpc-login"); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("delete again: %v", err)
	}
}

// joinSite joins a site the real way (invitation, code, confirmation, approval).
func joinSite(t *testing.T, st *store.Store, name string) {
	t.Helper()
	ctx := context.Background()
	if _, err := st.SeedOperators(ctx, []string{"op"}); err != nil {
		t.Fatal(err)
	}
	e := &enrollment.Service{Store: st, DefaultTTL: time.Hour, VerificationURI: "https://pool.test/join"}
	if err := e.SignedIn(ctx, enrollment.Person{Sub: "admin", Email: "admin@uni.example", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	key, _ := proof.NewKey()
	jwk := proof.PublicJWK(key)
	fp, _ := proof.Thumbprint(jwk)
	inv, err := e.CreateInvitation(ctx, "op", name, "admin", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	dev, err := e.StartDevice(ctx, api.DeviceEnrollmentRequest{SiteName: name, PublicKey: jwk}, fp, "test")
	if err != nil {
		t.Fatal(err)
	}
	q, err := e.ConfirmDevice(ctx, "admin", dev.UserCode, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Approve(ctx, "op", q.ID, ""); err != nil {
		t.Fatal(err)
	}
}

func TestOfficialTemplates(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	svc := &templates.Service{Store: st}
	// An operator's older template of the same name becomes the official one;
	// a custom template stays as it is.
	if err := svc.Save(ctx, "op", templates.Template{Name: "jupyterlab", Kind: "jupyterlab", Image: "quay.io/jupyter/minimal-notebook:lab-4.0.0" + digest, Title: "Old Jupyter", Enabled: false}, true); err != nil {
		t.Fatal(err)
	}
	if err := svc.Save(ctx, "op", templates.Template{Name: "pytorch", Kind: "jupyterlab", Image: "quay.io/jupyter/pytorch-notebook:2026-11-03" + digest, Title: "PyTorch", Enabled: true}, true); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncOfficial(ctx, templates.Official); err != nil {
		t.Fatal(err)
	}
	jl, _ := svc.Get(ctx, "jupyterlab")
	if !jl.Official || jl.Image != templates.Official[0].Image || jl.Title != "JupyterLab" || jl.Enabled || jl.Icon != "/static/icons/jupyter.svg" {
		t.Fatalf("jupyterlab after sync (keeps off): %+v", jl)
	}
	if rs, _ := svc.Get(ctx, "rstudio"); !rs.Official || rs.Kind != "rstudio" || rs.Icon != "/static/icons/rstudio.png" {
		t.Fatalf("official RStudio: %+v", rs)
	}
	if vs, _ := svc.Get(ctx, "code-server"); !vs.Official || !vs.Enabled || vs.Icon != "/static/icons/vscode.png" {
		t.Fatalf("a new official template is added on: %+v", vs)
	}
	if rs, _ := svc.Get(ctx, "pytorch"); rs.Official || rs.Icon != "" {
		t.Fatalf("custom: %+v", rs)
	}
	// Official templates are only turned on or off.
	var ve templates.ValidationError
	if err := svc.Save(ctx, "op", templates.Template{Name: "jupyterlab", Kind: "jupyterlab", Image: "quay.io/jupyter/x:1" + digest, Title: "Mine", Enabled: true}, false); !errors.As(err, &ve) {
		t.Fatalf("editing an official template: %v", err)
	}
	if err := svc.Delete(ctx, "op", "jupyterlab"); !errors.As(err, &ve) {
		t.Fatalf("deleting an official template: %v", err)
	}
	if err := svc.SetEnabled(ctx, "op", "jupyterlab", true); err != nil {
		t.Fatal(err)
	}
	// Syncing again keeps the operator's on/off.
	if err := svc.SyncOfficial(ctx, templates.Official); err != nil {
		t.Fatal(err)
	}
	if jl, _ := svc.Get(ctx, "jupyterlab"); !jl.Enabled {
		t.Fatal("sync turned jupyterlab back off")
	}
	// A template dropped from the official list becomes a custom one.
	if err := svc.SyncOfficial(ctx, templates.Official[:2]); err != nil {
		t.Fatal(err)
	}
	if tm, _ := svc.Get(ctx, "terminal"); tm.Official {
		t.Fatal("terminal should be custom once no longer official")
	}
}

func TestIcons(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	svc := &templates.Service{Store: st}
	if err := svc.Save(ctx, "op", templates.Template{Name: "rstudio", Kind: "rstudio", Image: "docker.io/rocker/rstudio:4.5.2" + digest, Title: "RStudio", Enabled: true}, true); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 64, 64)))
	icon := buf.Bytes()
	var ve templates.ValidationError
	for name, bad := range map[string][]byte{
		"svg":   []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"big":   append(append([]byte{}, icon...), make([]byte, templates.MaxIconBytes)...),
		"tiny":  pngOf(8),
		"huge":  pngOf(2048),
		"plain": []byte("hello"),
	} {
		if err := svc.SetIcon(ctx, "op", "rstudio", bad); !errors.As(err, &ve) {
			t.Errorf("%s icon accepted: %v", name, err)
		}
	}
	if err := svc.SetIcon(ctx, "op", "rstudio", icon); err != nil {
		t.Fatal(err)
	}
	rs, _ := svc.Get(ctx, "rstudio")
	data, ctype, err := svc.Icon(ctx, "rstudio")
	if err != nil || ctype != "image/png" || !bytes.Equal(data, icon) || !strings.HasPrefix(rs.Icon, "/template-icons/rstudio?v=") {
		t.Fatalf("icon: %v %s %q", err, ctype, rs.Icon)
	}
	if err := svc.SetIcon(ctx, "op", "rstudio", nil); err != nil {
		t.Fatal(err)
	}
	if rs, _ := svc.Get(ctx, "rstudio"); rs.Icon != "" {
		t.Fatalf("removed icon: %q", rs.Icon)
	}
}

func pngOf(side int) []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewGray(image.Rect(0, 0, side, side)))
	return buf.Bytes()
}

// TestSuggestions: a site's admins suggest; nothing changes until an
// operator merges; official templates aren't the catalog's to change
// (ADR-0028 §1).
func TestSuggestions(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	svc := &templates.Service{Store: st}
	if err := svc.SyncOfficial(ctx, templates.Official); err != nil {
		t.Fatal(err)
	}
	if err := svc.Save(ctx, "op", templates.Template{Name: "pytorch", Kind: "jupyterlab", Image: "quay.io/jupyter/pytorch-notebook:1" + digest, Title: "PyTorch", Enabled: true}, true); err != nil {
		t.Fatal(err)
	}
	var ve templates.ValidationError
	// The same rules as the catalog: pinned by digest.
	if _, err := svc.Suggest(ctx, "ann", "alpha", templates.Template{Name: "rlang", Kind: "rstudio", Image: "docker.io/rocker/rstudio:4.5", Title: "R"}, ""); !errors.As(err, &ve) {
		t.Fatalf("tag-only suggestion: %v", err)
	}
	// Official templates come with the release.
	if _, err := svc.Suggest(ctx, "ann", "alpha", templates.Template{Name: "jupyterlab", Kind: "jupyterlab", Image: "quay.io/x/y:1" + digest, Title: "Mine"}, ""); !errors.As(err, &ve) {
		t.Fatalf("suggestion for an official template: %v", err)
	}
	// A new image for the pool's own template, and a new template.
	upd, err := svc.Suggest(ctx, "ann", "alpha", templates.Template{Name: "pytorch", Kind: "jupyterlab", Image: "quay.io/jupyter/pytorch-notebook:2" + digest, Title: "PyTorch 2"}, "CUDA 13")
	if err != nil || upd.State != "pending" || upd.Current == nil || upd.Current.Title != "PyTorch" {
		t.Fatalf("suggest an update: %+v %v", upd, err)
	}
	add, err := svc.Suggest(ctx, "ann", "alpha", templates.Template{Name: "rlang", Kind: "rstudio", Image: "docker.io/rocker/rstudio:4.5" + digest, Title: "R"}, "")
	if err != nil || add.Current != nil {
		t.Fatalf("suggest a new one: %+v %v", add, err)
	}
	// Nothing changed yet.
	if cur, _ := svc.Get(ctx, "pytorch"); cur.Title != "PyTorch" {
		t.Fatalf("a suggestion changed the catalog: %+v", cur)
	}
	if _, err := svc.Get(ctx, "rlang"); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("a suggestion added a template: %v", err)
	}
	if p, _ := svc.PendingSuggestions(ctx); len(p) != 2 {
		t.Fatalf("pending: %+v", p)
	}
	// Merge the update: the image changes, the template stays on.
	if err := svc.Decide(ctx, "op", upd.ID, true, "thanks"); err != nil {
		t.Fatal(err)
	}
	if cur, _ := svc.Get(ctx, "pytorch"); cur.Title != "PyTorch 2" || !strings.Contains(cur.Image, ":2@sha256:") || !cur.Enabled {
		t.Fatalf("merged: %+v", cur)
	}
	if err := svc.Decide(ctx, "op", upd.ID, false, ""); !errors.As(err, &ve) {
		t.Fatalf("decide twice: %v", err)
	}
	// Decline the new one: nothing added.
	if err := svc.Decide(ctx, "op", add.ID, false, "use the official RStudio"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Get(ctx, "rlang"); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("a declined suggestion added a template: %v", err)
	}
	got, _ := svc.Suggestion(ctx, add.ID)
	if got.State != "declined" || got.DecisionMsg != "use the official RStudio" {
		t.Fatalf("declined: %+v", got)
	}
	// A merged new template starts off: the operator turns it on.
	add2, _ := svc.Suggest(ctx, "ann", "alpha", templates.Template{Name: "rlang", Kind: "rstudio", Image: "docker.io/rocker/rstudio:4.5" + digest, Title: "R"}, "")
	if err := svc.Decide(ctx, "op", add2.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	if cur, err := svc.Get(ctx, "rlang"); err != nil || cur.Enabled {
		t.Fatalf("merged new template: %+v %v", cur, err)
	}
	if list, _ := svc.SiteSuggestions(ctx, "alpha", 10); len(list) != 3 {
		t.Fatalf("site's suggestions: %d", len(list))
	}
	// At most a few waiting per person.
	for i := 0; i < templates.MaxPendingSuggestions; i++ {
		if _, err := svc.Suggest(ctx, "bob", "alpha", templates.Template{Name: fmt.Sprintf("t%d", i), Kind: "terminal", Image: "docker.io/x/y:1" + digest, Title: "T"}, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Suggest(ctx, "bob", "alpha", templates.Template{Name: "one-more", Kind: "terminal", Image: "docker.io/x/y:1" + digest, Title: "T"}, ""); !errors.As(err, &ve) {
		t.Fatalf("over the limit: %v", err)
	}
	if _, err := svc.Suggestion(ctx, "not-a-uuid"); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("bad id: %v", err)
	}
}
