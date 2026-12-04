// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"bytes"
	"context"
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

	"github.com/Gin-G/public-pool-src/engine/hub/templates"
)

func TestTemplatesTabAndIcons(t *testing.T) {
	e := newEnv(t)
	if err := e.c.cfg.Templates.SyncOfficial(context.Background(), templates.Official); err != nil {
		t.Fatal(err)
	}
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	tab := op.get("/?tab=templates").Body.String()
	for _, want := range []string{"Official templates", `src="/static/icons/vscode.png"`, "Your templates", "None yet. Add one below.", `enctype="multipart/form-data"`, `name="icon"`} {
		if !strings.Contains(tab, want) {
			t.Errorf("Templates tab lacks %q", want)
		}
	}

	// Add a template with an icon (multipart), then fetch the icon.
	var img bytes.Buffer
	_ = png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 128, 128)))
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range map[string]string{"csrf": op.csrf, "name": "pytorch", "title": "PyTorch", "kind": "jupyterlab", "image": "quay.io/jupyter/pytorch-notebook:2026-11-03@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "enabled": "1"} {
		_ = mw.WriteField(k, v)
	}
	fw, _ := mw.CreateFormFile("icon", "pytorch.png")
	_, _ = fw.Write(img.Bytes())
	_ = mw.Close()
	r := httptest.NewRequest("POST", "https://pool.test/templates", &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("Origin", "https://pool.test")
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: op.cookie})
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, r)
	if !strings.Contains(w.Header().Get("Location"), "flash=Added") {
		t.Fatalf("add with icon: %d %s", w.Code, w.Header().Get("Location"))
	}
	rs, err := e.c.cfg.Templates.Get(context.Background(), "pytorch")
	if err != nil || !strings.HasPrefix(rs.Icon, "/template-icons/pytorch?v=") {
		t.Fatalf("icon URL: %v %q", err, rs.Icon)
	}
	got := op.get(rs.Icon)
	if got.Code != 200 || got.Header().Get("Content-Type") != "image/png" || got.Header().Get("X-Content-Type-Options") != "nosniff" || !bytes.Equal(got.Body.Bytes(), img.Bytes()) {
		t.Fatalf("serving the icon: %d %s", got.Code, got.Header().Get("Content-Type"))
	}
	if w := e.do(nil, "GET", rs.Icon, nil, ""); w.Code != http.StatusFound {
		t.Fatalf("icon without sign-in: %d", w.Code)
	}

	// Official templates: on/off only.
	if w := op.post("/templates/jupyterlab/enabled", map[string][]string{"enabled": {"0"}}); !strings.Contains(w.Header().Get("Location"), "flash=Turned+off") {
		t.Fatalf("turn off: %s", w.Header().Get("Location"))
	}
	if w := op.post("/templates/jupyterlab/delete", nil); !strings.Contains(w.Header().Get("Location"), "error=") {
		t.Fatalf("delete official: %s", w.Header().Get("Location"))
	}
	// Non-operators can't.
	jane := e.signIn("jane-sub", "jane@uni.example", time.Minute)
	if w := jane.post("/templates/jupyterlab/enabled", map[string][]string{"enabled": {"1"}}); w.Code != http.StatusForbidden {
		t.Fatalf("jane: %d", w.Code)
	}
}

// TestTemplateSuggestions: a site's admin suggests a catalog change from the
// site's page; only operators merge or decline it (ADR-0028 §1).
func TestTemplateSuggestions(t *testing.T) {
	e := newEnv(t)
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	jane := e.signIn("jane-sub", "jane@uni.example", time.Minute)
	mallory := e.signIn("mallory-sub", "mallory@else.example", time.Minute)
	e.activeSite("site-a", "jane-sub")
	img := "quay.io/jupyter/pytorch-notebook:2026-11-03@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	form := url.Values{"name": {"pytorch"}, "title": {"PyTorch"}, "kind": {"jupyterlab"}, "image": {img}, "note": {"for the ML group"}}

	if b := jane.get("/sites/site-a?tab=apps").Body.String(); !strings.Contains(b, "Suggest a change to the catalog") {
		t.Fatal("the site's admin isn't offered suggestions")
	}
	// Someone who doesn't manage the site can't suggest for it.
	if w := mallory.post("/sites/site-a/template-suggestions", form); w.Code != http.StatusNotFound {
		t.Fatalf("mallory suggests: %d", w.Code)
	}
	// A tag alone is refused, like in the catalog.
	tagOnly := url.Values{"name": {"pytorch"}, "title": {"PyTorch"}, "kind": {"jupyterlab"}, "image": {"quay.io/jupyter/pytorch-notebook:2026-11-03"}}
	if w := jane.post("/sites/site-a/template-suggestions", tagOnly); !strings.Contains(w.Header().Get("Location"), "error=Pin") {
		t.Fatalf("tag-only suggestion: %s", w.Header().Get("Location"))
	}
	if w := jane.post("/sites/site-a/template-suggestions", form); !strings.Contains(w.Header().Get("Location"), "flash=Suggestion+sent") {
		t.Fatalf("suggest: %d %s", w.Code, w.Header().Get("Location"))
	}
	if _, err := e.c.cfg.Templates.Get(context.Background(), "pytorch"); err == nil {
		t.Fatal("a suggestion changed the catalog")
	}
	tab := op.get("/?tab=templates").Body.String()
	id := regexp.MustCompile(`/template-suggestions/([0-9a-f-]+)/merge`).FindStringSubmatch(tab)
	if id == nil || !strings.Contains(tab, "Suggested changes") || !strings.Contains(tab, "for the ML group") || !strings.Contains(tab, img) {
		t.Fatal("the suggestion isn't on the operator's Templates tab")
	}
	// Only operators decide.
	if w := jane.post("/template-suggestions/"+id[1]+"/merge", nil); w.Code == http.StatusSeeOther && strings.Contains(w.Header().Get("Location"), "flash=Merged") {
		t.Fatal("a site admin merged their own suggestion")
	}
	if w := op.post("/template-suggestions/"+id[1]+"/merge", url.Values{"note": {"ok"}}); !strings.Contains(w.Header().Get("Location"), "flash=Merged") {
		t.Fatalf("merge: %s", w.Header().Get("Location"))
	}
	got, err := e.c.cfg.Templates.Get(context.Background(), "pytorch")
	if err != nil || got.Image != img || got.Enabled {
		t.Fatalf("merged template: %+v %v", got, err)
	}
	if b := jane.get("/sites/site-a?tab=apps").Body.String(); !strings.Contains(b, ">merged<") {
		t.Fatal("the site's page doesn't show the decision")
	}
}
