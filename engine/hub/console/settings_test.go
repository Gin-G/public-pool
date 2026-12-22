// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Gin-G/public-pool/engine/homefiles"
)

func TestSettings(t *testing.T) {
	e := newEnv(t)
	ann := e.signIn("ann-sub", "ann@uni.example", 5*time.Hour) // an old login is enough
	bob := e.signIn("bob-sub", "bob@uni.example", time.Minute)

	if b := ann.get("/settings").Body.String(); !strings.Contains(b, "None yet.") || !strings.Contains(b, `href="/settings?file=.bashrc"`) {
		t.Fatalf("empty page:\n%s", b)
	}
	// Browsers drop the first newline in a textarea and send CRLF.
	text := "\n# <mine> & \"yours\"\nPS1='$(whoami) $ '\n"
	w := ann.post("/settings", url.Values{"new": {"1"}, "path": {".bashrc"}, "content": {strings.ReplaceAll(text, "\n", "\r\n")}})
	if w.Code != 303 || !strings.Contains(w.Header().Get("Location"), "file=.bashrc") {
		t.Fatalf("save: %d %s", w.Code, w.Header().Get("Location"))
	}
	files, err := e.c.homeFiles.List(context.Background(), "ann-sub")
	if err != nil || len(files) != 1 || files[0].Content != text {
		t.Fatalf("stored: %+v %v", files, err)
	}
	b := ann.get("/settings?file=.bashrc").Body.String()
	if !strings.Contains(b, "aria-label=\"Contents\">\n\n# &lt;mine&gt; &amp;") {
		t.Fatalf("editor must keep a leading blank line and escape:\n%s", b)
	}

	// Someone else's files are out of reach.
	if b := bob.get("/settings?file=.bashrc").Body.String(); strings.Contains(b, "mine") {
		t.Fatal("bob sees ann's file")
	}
	bob.post("/settings/delete", url.Values{"path": {".bashrc"}, "sub": {"ann-sub"}})
	if files, _ := e.c.homeFiles.List(context.Background(), "ann-sub"); len(files) != 1 {
		t.Fatal("bob deleted ann's file")
	}

	// A refused save says why and keeps what was typed.
	for name, form := range map[string]url.Values{
		"bad path":    {"new": {"1"}, "path": {"../x"}, "content": {"typed text"}},
		"same name":   {"new": {"1"}, "path": {".bashrc"}, "content": {"typed text"}},
		"private key": {"new": {"1"}, "path": {"k"}, "content": {"typed text -----BEGIN PRIVATE KEY-----"}},
		"too big":     {"new": {"1"}, "path": {"big"}, "content": {"typed text" + strings.Repeat("é", homefiles.MaxTotal/2)}},
	} {
		w := ann.post("/settings", form)
		if w.Code != 422 || !strings.Contains(w.Body.String(), `role="alert"`) || !strings.Contains(w.Body.String(), "typed text") {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	// A new file that shares a saved one's name stays new: saving again must
	// not replace the saved one.
	if b := ann.post("/settings", url.Values{"new": {"1"}, "path": {".bashrc"}, "content": {"other"}}).Body.String(); !strings.Contains(b, `name="new" value="1"`) {
		t.Fatal("a refused new file came back as the existing one")
	}
	if w := ann.post("/settings", url.Values{"new": {"1"}, "path": {"big"}, "content": {strings.Repeat("x", homefiles.MaxTotal*4)}}); w.Code != 413 {
		t.Fatalf("far too big: %d", w.Code)
	}
	if w := e.do(ann, "POST", "/settings", url.Values{"path": {"x"}, "content": {"y"}}, "https://pool.test"); w.Code != 403 {
		t.Fatalf("no CSRF token: %d", w.Code)
	}
	if w := ann.post("/settings/delete", url.Values{"path": {".bashrc"}}); w.Code != 303 {
		t.Fatalf("delete: %d", w.Code)
	}
	if files, _ := e.c.homeFiles.List(context.Background(), "ann-sub"); len(files) != 0 {
		t.Fatal("not deleted")
	}
}

// An operator can make themselves a site admin in one click, and approve
// from then on; unless a site admin removed them.
func TestOperatorBecomesSiteAdmin(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	op := e.signIn("op-sub", "op@example.org", time.Minute)
	ann := e.signIn("ann-sub", "ann@uni.example", time.Minute)
	e.activeSite("alpha", "ann-sub")
	e.activeSite("beta", "ann-sub")
	const button = "Make me a site admin"
	if !strings.Contains(op.get("/sites/alpha?tab=access").Body.String(), button) || strings.Contains(ann.get("/sites/alpha?tab=access").Body.String(), button) {
		t.Fatal("the button is for operators who aren't admins there")
	}
	form := url.Values{"who": {"op-sub"}, "role": {"admin"}, "return": {"/sites/alpha?tab=access"}}
	if loc := op.post("/sites/alpha/access", form).Header().Get("Location"); strings.Contains(loc, "error=") {
		t.Fatal(loc)
	}
	if roles, err := e.c.access.Roles(ctx, "op-sub"); err != nil || !roles.IsAdmin("alpha") || roles.IsAdmin("beta") {
		t.Fatalf("roles: %+v %v", roles, err)
	}
	if strings.Contains(op.get("/sites/alpha?tab=access").Body.String(), button) {
		t.Fatal("the button is still there")
	}
	// ann removes the operator from beta: they can't let themselves back in.
	ann.post("/sites/beta/access/remove", url.Values{"sub": {"op-sub"}, "role": {"user"}, "return": {"/sites/beta?tab=access"}})
	op.post("/sites/beta/access", url.Values{"who": {"op-sub"}, "role": {"admin"}, "return": {"/sites/beta?tab=access"}})
	if roles, _ := e.c.access.Roles(ctx, "op-sub"); roles.IsAdmin("beta") {
		t.Fatal("an operator undid a site admin's removal")
	}
}
