// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package templates_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Gin-G/public-pool/engine/api"
	engineconfig "github.com/Gin-G/public-pool/engine/config"
	"github.com/Gin-G/public-pool/engine/hub/enrollment"
	"github.com/Gin-G/public-pool/engine/hub/store"
	"github.com/Gin-G/public-pool/engine/proof"

	"github.com/Gin-G/public-pool/engine/hub/store/storetest"
	"github.com/Gin-G/public-pool/engine/hub/templates"
	"github.com/Gin-G/public-pool/engine/imageref"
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

// caps is a site's offer: its own templates (ADR-0034), kinds, sizes and
// what its console takes.
func caps(t *testing.T, offer string) templates.Caps {
	t.Helper()
	return templates.ParseCaps(json.RawMessage(offer))
}

const offerA = `{"kinds":["codeServer","terminal","desktop","web"],
	"templates":[
		{"name":"code-server","kind":"codeServer","image":"docker.io/codercom/code-server:4.145.2` + digest + `","title":"VS Code"},
		{"name":"arcade","kind":"web","image":"registry.example.org/arcade:2","title":"Arcade","port":8000},
		{"name":"rstudio","kind":"rstudio","image":"docker.io/rocker/rstudio:4","title":"RStudio"}],
	"console":{"enabled":true,"kinds":[]},
	"allowedRegistries":["ghcr.io/lab","docker.io"],"requireDigest":true,
	"flavors":[{"name":"small"},{"name":"large"}]}`

func names(ts []templates.SiteTemplate) map[string]templates.SiteTemplate {
	out := map[string]templates.SiteTemplate{}
	for _, x := range ts {
		out[x.Name] = x
	}
	return out
}

// TestSiteTemplates: a site hosts its chart's templates as written, from
// any registry, and its console ones within its limits (ADR-0034).
func TestSiteTemplates(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	svc := &templates.Service{Store: st}
	joinSite(t, st, "site-a")
	c := caps(t, offerA)
	all, err := svc.ForSite(ctx, "site-a", c)
	if err != nil {
		t.Fatal(err)
	}
	got := names(all)
	if len(all) != 3 || !got["code-server"].Launchable() || !got["arcade"].Launchable() || got["arcade"].Port != 8000 ||
		got["arcade"].Source != templates.SourceSite || got["code-server"].Icon != "/static/icons/code.svg" {
		t.Fatalf("chart templates (any registry, tag or digest): %+v", all)
	}
	if got["rstudio"].Blocked == "" || got["rstudio"].Launchable() {
		t.Fatalf("a kind the agent doesn't run: %+v", got["rstudio"])
	}

	// Console templates: within the site's kinds, registries and digests.
	var ve templates.ValidationError
	for name, bad := range map[string]templates.Template{
		"registry":     {Name: "miner", Kind: "terminal", Image: "evil.example/miner:1" + digest, Title: "Miner"},
		"tag only":     {Name: "tagonly", Kind: "terminal", Image: "docker.io/x/y:1", Title: "Tag"},
		"latest":       {Name: "latest", Kind: "terminal", Image: "docker.io/x/y:latest", Title: "Latest"},
		"unknown kind": {Name: "rs", Kind: "rstudio", Image: "docker.io/rocker/rstudio:4" + digest, Title: "R"},
		"web, no port": {Name: "app", Kind: "web", Image: "ghcr.io/lab/app:1" + digest, Title: "App"},
		"web, port 80": {Name: "app", Kind: "web", Image: "ghcr.io/lab/app:1" + digest, Title: "App", Port: 80},
		"chart name":   {Name: "arcade", Kind: "web", Image: "ghcr.io/lab/app:1" + digest, Title: "App", Port: 8080},
		"bad name":     {Name: "Bad Name", Kind: "terminal", Image: "docker.io/x/y:1" + digest, Title: "Bad"},
	} {
		if err := svc.SaveConsole(ctx, "admin", "site-a", bad, c, true); !errors.As(err, &ve) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
	steam := templates.Template{Name: "steam", Kind: "desktop", Image: "ghcr.io/lab/steam-desktop:1" + digest, Title: "Steam"}
	if err := svc.SaveConsole(ctx, "admin", "site-a", steam, c, true); err != nil {
		t.Fatal(err)
	}
	if err := svc.SaveConsole(ctx, "admin", "site-a", steam, c, true); !errors.As(err, &ve) {
		t.Fatalf("duplicate: %v", err)
	}
	ts, _ := svc.Launchable(ctx, "site-a", c)
	if s := names(ts)["steam"]; s.Source != templates.SourceConsole || s.Image != steam.Image || s.Icon != "/static/icons/desktop.svg" || len(s.Sizes) != 2 {
		t.Fatalf("console template: %+v", s)
	}
	steam.Title = "Steam (beta)"
	if err := svc.SaveConsole(ctx, "admin", "site-a", steam, c, false); err != nil {
		t.Fatal(err)
	}
	if err := svc.SaveConsole(ctx, "admin", "site-a", templates.Template{Name: "nope", Kind: "terminal", Image: "docker.io/x/y:1" + digest, Title: "N"}, c, false); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("edit of a template that isn't there: %v", err)
	}
	// The site narrows what its console takes: the template stays but can't run.
	narrow := caps(t, `{"kinds":["desktop"],"console":{"enabled":true,"kinds":[]},"allowedRegistries":["docker.io"],"flavors":[{"name":"small"}]}`)
	if s := names(mustForSite(t, svc, "site-a", narrow))["steam"]; s.Blocked == "" || s.Title != "Steam (beta)" {
		t.Fatalf("console template from a registry the site no longer allows: %+v", s)
	}
	off := caps(t, `{"kinds":["desktop"],"console":{"enabled":false},"allowedRegistries":["*"],"flavors":[{"name":"small"}]}`)
	if s := names(mustForSite(t, svc, "site-a", off))["steam"]; s.Blocked == "" {
		t.Fatalf("console off at the site: %+v", s)
	}
	if err := svc.SaveConsole(ctx, "admin", "site-a", templates.Template{Name: "x", Kind: "desktop", Image: "docker.io/x/y:1", Title: "X"}, off, true); !errors.As(err, &ve) {
		t.Fatalf("console off, still saved: %v", err)
	}
	// An agent from before ADR-0034 says nothing about its console: none.
	if s := names(mustForSite(t, svc, "site-a", caps(t, `{"kinds":["desktop"],"flavors":[{"name":"small"}]}`)))["steam"]; s.Blocked == "" {
		t.Fatalf("older agent: %+v", s)
	}
	// The site's chart takes the name over: its own runs, the console one is shadowed.
	over := caps(t, `{"kinds":["desktop"],"templates":[{"name":"steam","kind":"desktop","image":"ghcr.io/lab/steam:2","title":"Steam"}],
		"console":{"enabled":true},"allowedRegistries":["*"],"flavors":[{"name":"small"}]}`)
	var shadowed, launch int
	for _, x := range mustForSite(t, svc, "site-a", over) {
		if x.Name == "steam" && x.Shadowed {
			shadowed++
		}
		if x.Name == "steam" && x.Launchable() {
			launch++
		}
	}
	if shadowed != 1 || launch != 1 {
		t.Fatalf("shadowed %d, launchable %d", shadowed, launch)
	}
	if err := svc.DeleteConsole(ctx, "admin", "site-a", "steam"); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteConsole(ctx, "admin", "site-a", "code-server"); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("deleted a chart template: %v", err)
	}
}

func mustForSite(t *testing.T, svc *templates.Service, site string, c templates.Caps) []templates.SiteTemplate {
	t.Helper()
	ts, err := svc.ForSite(context.Background(), site, c)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

// TestBans: operators hide a site's template, or an image repository at
// every site or one; the site's settings stay (ADR-0034).
func TestBans(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	svc := &templates.Service{Store: st}
	joinSite(t, st, "site-a")
	c := caps(t, offerA)
	var ve templates.ValidationError
	for name, bad := range map[string]templates.Ban{
		"nothing":            {Reason: "x"},
		"no reason":          {Site: "site-a", Template: "arcade"},
		"template, no site":  {Template: "arcade", Reason: "x"},
		"not a repository":   {Repository: "not an image!", Reason: "x"},
		"template and image": {Site: "site-a", Template: "arcade", Repository: "docker.io/x/y", Reason: "x"},
	} {
		if err := svc.AddBan(ctx, "op", bad); !errors.As(err, &ve) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := svc.AddBan(ctx, "op", templates.Ban{Site: "nowhere", Template: "arcade", Reason: "x"}); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("ban at a site that doesn't exist: %v", err)
	}
	if err := svc.AddBan(ctx, "op", templates.Ban{Site: "site-a", Template: "arcade", Reason: "copyright complaint"}); err != nil {
		t.Fatal(err)
	}
	// Repository bans match any version, however the image is written.
	if err := svc.AddBan(ctx, "op", templates.Ban{Repository: "codercom/code-server", Reason: "pool policy"}); err != nil {
		t.Fatal(err)
	}
	all := names(mustForSite(t, svc, "site-a", c))
	if all["arcade"].Banned != "copyright complaint" || all["arcade"].Launchable() || all["code-server"].Banned != "pool policy" {
		t.Fatalf("bans: %+v", all)
	}
	if ts, _ := svc.Launchable(ctx, "site-a", c); len(ts) != 0 {
		t.Fatalf("banned templates launchable: %+v", ts)
	}
	bans, _ := svc.Bans(ctx)
	if len(bans) != 2 || bans[0].Repository != "docker.io/codercom/code-server" { // newest first
		t.Fatalf("ban list: %+v", bans)
	}
	for _, b := range bans {
		if err := svc.LiftBan(ctx, "op", strconv.FormatInt(b.ID, 10)); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.LiftBan(ctx, "op", "999"); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("lift unknown: %v", err)
	}
	if ts, _ := svc.Launchable(ctx, "site-a", c); len(ts) != 2 {
		t.Fatalf("after lifting: %+v", ts)
	}
}

func TestSiteChoices(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	svc := &templates.Service{Store: st}
	joinSite(t, st, "site-a")
	caps := templates.Caps{Kinds: []string{"jupyterlab"}, Sizes: []string{"small", "large"},
		Templates: []templates.Template{{Name: "jupyterlab", Kind: "jupyterlab", Image: "quay.io/jupyter/minimal-notebook:lab-4.6.6" + digest, Title: "JupyterLab", Source: templates.SourceSite}},
		Flavors:   []engineconfig.Flavor{{Name: "small", CPU: "1", Memory: "2Gi", EphemeralStorage: "5Gi"}, {Name: "large", CPU: "4", Memory: "8Gi", EphemeralStorage: "5Gi"}},
		Limits:    engineconfig.SizeLimits{MaxCPU: "8", MaxMemory: "32Gi", MaxEphemeralStorage: "50Gi", MaxGPUs: 1, GPUResources: []string{"nvidia.com/gpu"}}}
	if err := svc.SetSite(ctx, "admin", "site-a", "jupyterlab", caps, true, []string{"small"}); err != nil {
		t.Fatal(err)
	}
	ts, _ := svc.Launchable(ctx, "site-a", caps)
	if len(ts) != 1 || len(ts[0].Sizes) != 1 || ts[0].Sizes[0] != "small" {
		t.Fatalf("sizes limited: %+v", ts)
	}
	if err := svc.SetSite(ctx, "admin", "site-a", "jupyterlab", caps, false, nil); err != nil {
		t.Fatal(err)
	}
	if ts, _ := svc.Launchable(ctx, "site-a", caps); len(ts) != 0 {
		t.Fatalf("turned off at the site, still launchable: %+v", ts)
	}
	if err := svc.SetSite(ctx, "admin", "site-a", "nope", caps, true, nil); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("unknown template: %v", err)
	}

	// Sizes set in the hub (ADR-0021): the first change takes over the chart's sizes.
	if err := svc.SetSite(ctx, "admin", "site-a", "jupyterlab", caps, true, nil); err != nil {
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

func TestIcons(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	svc := &templates.Service{Store: st}
	joinSite(t, st, "site-a")
	c := caps(t, offerA)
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
		if err := svc.SetIcon(ctx, "admin", "site-a", "arcade", c, bad); !errors.As(err, &ve) {
			t.Errorf("%s icon accepted: %v", name, err)
		}
	}
	// A chart template's icon: kept with the site's settings for it.
	if err := svc.SetIcon(ctx, "admin", "site-a", "arcade", c, icon); err != nil {
		t.Fatal(err)
	}
	arcade := names(mustForSite(t, svc, "site-a", c))["arcade"]
	data, ctype, err := svc.Icon(ctx, "site-a", "arcade")
	if err != nil || ctype != "image/png" || !bytes.Equal(data, icon) || !strings.HasPrefix(arcade.Icon, "/template-icons/site-a/arcade?v=") || !arcade.Launchable() {
		t.Fatalf("icon: %v %s %+v", err, ctype, arcade)
	}
	if err := svc.SetIcon(ctx, "admin", "site-a", "arcade", c, nil); err != nil {
		t.Fatal(err)
	}
	if a := names(mustForSite(t, svc, "site-a", c))["arcade"]; a.Icon != "" {
		t.Fatalf("removed icon (a web template has no built-in one): %q", a.Icon)
	}
	if err := svc.SetIcon(ctx, "admin", "site-a", "nope", c, icon); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("icon for a template that isn't there: %v", err)
	}
}

func pngOf(side int) []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewGray(image.Rect(0, 0, side, side)))
	return buf.Bytes()
}

// TestMachineTemplate: a machine (ADR-0041) has the one size its site gave
// it, whatever sizes the site has, and only the site's chart can define one.
func TestMachineTemplate(t *testing.T) {
	st := storetest.New(t)
	ctx := context.Background()
	svc := &templates.Service{Store: st}
	joinSite(t, st, "site-a")
	c := caps(t, `{"kinds":["desktop","machine"],"templates":[{"name":"steam","kind":"machine","image":"docker.io/x/steam`+digest+`","title":"Steam",
			"size":{"name":"machine","cpu":"6","memory":"12Gi","gpu":{"count":1,"resourceName":"nvidia.com/gpu"}}}],
		"console":{"enabled":true,"kinds":[]},"allowedRegistries":["*"],"flavors":[{"name":"small"}]}`)
	s := names(mustForSite(t, svc, "site-a", c))["steam"]
	if !s.Launchable() || len(s.Sizes) != 1 || s.Sizes[0] != "machine" || s.Size.GPU.Count != 1 || s.Icon != "/static/icons/machine.svg" {
		t.Fatalf("%+v", s)
	}
	var ve templates.ValidationError
	if err := svc.SaveConsole(ctx, "admin", "site-a", templates.Template{Name: "mine", Kind: "machine", Image: "docker.io/x/y:1", Title: "Mine"}, c, true); !errors.As(err, &ve) {
		t.Fatalf("a console machine was accepted: %v", err)
	}
	// Even if the site's values list the kind for its console.
	c.Console.Kinds = []string{"machine"}
	if k := c.ConsoleKinds(); len(k) != 0 {
		t.Fatalf("console kinds %v", k)
	}
}
