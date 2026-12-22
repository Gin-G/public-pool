// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

// siteOffer publishes an offer for site: a Ready site with its own chart
// templates, a console that takes any kind it runs, from any registry.
func (e *env) siteOffer(site string, extra map[string]any) {
	e.t.Helper()
	o := map[string]any{"phase": "Ready", "kinds": []string{"codeServer", "desktop", "web"},
		"templates": []map[string]any{
			{"name": "code-server", "kind": "codeServer", "title": "VS Code", "image": "docker.io/codercom/code-server:4.145.2@sha256:" + strings.Repeat("1", 64)},
			{"name": "arcade", "kind": "web", "title": "Arcade", "image": "registry.example.org/arcade:2", "port": 8000}},
		"console":           map[string]any{"enabled": true, "kinds": []string{}},
		"allowedRegistries": []string{"*"},
		"flavors":           []map[string]string{{"name": "small", "cpu": "1", "memory": "1Gi"}}}
	for k, v := range extra {
		o[k] = v
	}
	b, _ := json.Marshal(o)
	if _, err := e.svc.Store.Pool.Exec(context.Background(), "UPDATE engine.sites SET offer = $1, last_seen = now() WHERE name = $2", b, site); err != nil {
		e.t.Fatal(err)
	}
}

// postMultipart posts a form with an optional icon, as u.
func (e *env) postMultipart(u *user, path string, fields map[string]string, icon []byte) *httptest.ResponseRecorder {
	e.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("csrf", u.csrf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	if icon != nil {
		fw, _ := mw.CreateFormFile("icon", "icon.png")
		_, _ = fw.Write(icon)
	}
	_ = mw.Close()
	r := httptest.NewRequest("POST", "https://pool.test"+path, &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("Origin", "https://pool.test")
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: u.cookie})
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, r)
	return w
}

// ADR-0034: a site's admins add templates on its page (within what the site
// allows), with icons; operators see every site's and may only ban.
func TestSiteTemplatesAndBans(t *testing.T) {
	e := newEnv(t)
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	jane := e.signIn("jane-sub", "jane@uni.example", time.Minute)
	mallory := e.signIn("mallory-sub", "mallory@else.example", time.Minute)
	e.activeSite("site-a", "jane-sub")
	e.siteOffer("site-a", nil)

	page := jane.get("/sites/site-a?tab=apps").Body.String()
	for _, want := range []string{"What site-a hosts", "Arcade", "in the site's chart", `src="/static/icons/vscode.png"`, "Add a template", "any registry"} {
		if !strings.Contains(page, want) {
			t.Errorf("site's Apps tab lacks %q", want)
		}
	}
	var img bytes.Buffer
	_ = png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 128, 128)))
	steam := map[string]string{"template": "steam", "title": "Steam", "kind": "desktop", "image": "ghcr.io/lab/steam-desktop:1"}
	// Only those who manage the site.
	if w := e.postMultipart(mallory, "/sites/site-a/templates", steam, nil); w.Code != http.StatusNotFound {
		t.Fatalf("mallory adds: %d", w.Code)
	}
	if w := e.postMultipart(jane, "/sites/site-a/templates", map[string]string{"template": "app", "title": "App", "kind": "web", "image": "ghcr.io/lab/app:1", "port": "80"}, nil); !strings.Contains(w.Header().Get("Location"), "error=") {
		t.Fatalf("web template on port 80: %s", w.Header().Get("Location"))
	}
	if w := e.postMultipart(jane, "/sites/site-a/templates", steam, img.Bytes()); !strings.Contains(w.Header().Get("Location"), "flash=Added") {
		t.Fatalf("add: %d %s", w.Code, w.Header().Get("Location"))
	}
	page = jane.get("/sites/site-a?tab=apps").Body.String()
	icon := regexp.MustCompile(`/template-icons/site-a/steam\?v=[0-9a-f]+`).FindString(page)
	if icon == "" || !strings.Contains(page, "added here") {
		t.Fatal("the console template or its icon isn't on the site's page")
	}
	got := op.get(icon)
	if got.Code != 200 || got.Header().Get("Content-Type") != "image/png" || got.Header().Get("X-Content-Type-Options") != "nosniff" || !bytes.Equal(got.Body.Bytes(), img.Bytes()) {
		t.Fatalf("serving the icon: %d %s", got.Code, got.Header().Get("Content-Type"))
	}
	if w := e.do(nil, "GET", icon, nil, ""); w.Code != http.StatusFound {
		t.Fatalf("icon without sign-in: %d", w.Code)
	}

	// Operators see it, and may ban it; site admins may not ban.
	tab := op.get("/?tab=templates").Body.String()
	for _, want := range []string{"What sites host", "Steam", "Arcade", "Nothing is banned."} {
		if !strings.Contains(tab, want) {
			t.Errorf("Templates tab lacks %q", want)
		}
	}
	ban := url.Values{"site": {"site-a"}, "template": {"steam"}, "reason": {"account sharing complaints"}}
	if w := jane.post("/template-bans", ban); w.Code != http.StatusForbidden {
		t.Fatalf("a site admin banned: %d", w.Code)
	}
	if w := op.post("/template-bans", ban); !strings.Contains(w.Header().Get("Location"), "flash=Banned") {
		t.Fatalf("ban: %s", w.Header().Get("Location"))
	}
	if page := jane.get("/sites/site-a?tab=apps").Body.String(); !strings.Contains(page, "account sharing complaints") {
		t.Fatal("the site's admins don't see the ban and its reason")
	}
	id := regexp.MustCompile(`/template-bans/([0-9]+)/lift`).FindStringSubmatch(op.get("/?tab=templates").Body.String())
	if id == nil {
		t.Fatal("no Lift button")
	}
	if w := op.post("/template-bans/"+id[1]+"/lift", nil); !strings.Contains(w.Header().Get("Location"), "flash=Ban+lifted") {
		t.Fatalf("lift: %s", w.Header().Get("Location"))
	}
	if w := op.post("/template-bans", url.Values{"repository": {"ghcr.io/lab/steam-desktop"}, "reason": {"pool policy"}}); !strings.Contains(w.Header().Get("Location"), "flash=Banned") {
		t.Fatalf("repository ban: %s", w.Header().Get("Location"))
	}
	if tab := op.get("/?tab=templates").Body.String(); !strings.Contains(tab, "every site") || !strings.Contains(tab, "ghcr.io/lab/steam-desktop") {
		t.Fatal("the repository ban isn't listed")
	}

	// The site's own (chart) templates can't be deleted from the console;
	// console ones can.
	if w := jane.post("/sites/site-a/templates/code-server/delete", nil); w.Code != http.StatusNotFound {
		t.Fatalf("deleted a chart template: %d", w.Code)
	}
	if w := jane.post("/sites/site-a/templates/steam/delete", nil); !strings.Contains(w.Header().Get("Location"), "flash=Deleted") {
		t.Fatalf("delete: %s", w.Header().Get("Location"))
	}

	// A site that takes nothing from the console says so, and refuses.
	e.siteOffer("site-a", map[string]any{"console": map[string]any{"enabled": false}})
	if page := jane.get("/sites/site-a?tab=apps").Body.String(); !strings.Contains(page, "takes templates from its chart values only") {
		t.Fatal("console off isn't explained")
	}
	if w := e.postMultipart(jane, "/sites/site-a/templates", steam, nil); !strings.Contains(w.Header().Get("Location"), "error=") {
		t.Fatalf("added with the console off: %s", w.Header().Get("Location"))
	}
}
