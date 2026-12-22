// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"errors"
	"net/http"
	"net/url"
	"slices"

	"github.com/Gin-G/public-pool/engine/homefiles"
	"github.com/Gin-G/public-pool/engine/hub/homestore"
)

// Settings: the files a person gets in every session they launch (ADR-0039).
// Everyone sees and changes only their own: the person always comes from
// the login, never from the form.

const settingsPath = "/settings"

func fileURL(path string) string { return settingsPath + "?file=" + url.QueryEscape(path) }

// suggestion is a file people often want, offered while they don't have it.
type suggestion struct{ Path, What string }

var suggestions = []suggestion{
	{".bashrc", "aliases, prompt and environment for Bash"},
	{".gitconfig", "your name and email for Git"},
	{".vimrc", "Vim"},
	{".tmux.conf", "tmux"},
	{".local/share/code-server/User/settings.json", "VS Code settings"},
}

type settingsData struct {
	Files   []homefiles.File
	Suggest []suggestion
	Used    int // KiB
	Max     int // KiB
	// Open: the editor shows Edit; New: it isn't saved yet.
	Open, New bool
	Edit      homefiles.File
}

func (c *Console) registerSettings(mux *http.ServeMux) {
	mux.HandleFunc("GET "+settingsPath, c.signedIn(func(w http.ResponseWriter, r *http.Request, s *Session) {
		c.settings(w, r, s, http.StatusOK, r.URL.Query().Get("error"), nil)
	}))
	mux.HandleFunc("POST "+settingsPath, c.bigForm(homefiles.MaxTotal*4, c.saveFile))
	mux.HandleFunc("POST "+settingsPath+"/delete", c.form(c.deleteFile))
}

// settings draws the page. draft is what someone typed that couldn't be
// saved: it goes back into the editor, so nothing typed is lost. A draft of a
// new file stays one, or saving it again could replace a file it only shares
// its name with.
func (c *Console) settings(w http.ResponseWriter, r *http.Request, s *Session, status int, problem string, draft *homefiles.File) {
	files, err := c.homeFiles.List(r.Context(), s.Sub)
	if err != nil {
		c.internal(w, "settings", err)
		return
	}
	d := settingsData{Files: files, Max: homefiles.MaxTotal >> 10}
	want := r.URL.Query().Get("file")
	if draft != nil {
		want, d.Edit = draft.Path, *draft
	}
	at := func(p string) int {
		return slices.IndexFunc(files, func(f homefiles.File) bool { return f.Path == p })
	}
	if want != "" || r.URL.Query().Has("new") {
		d.Open, d.New = true, at(want) < 0 || (draft != nil && r.FormValue("new") != "")
		if draft == nil {
			d.Edit.Path = want
			if !d.New {
				d.Edit = files[at(want)]
			}
		}
	}
	total := 0
	for _, f := range files {
		total += len(f.Content)
	}
	d.Used = (total + 1023) >> 10
	for _, g := range suggestions {
		if at(g.Path) < 0 {
			d.Suggest = append(d.Suggest, g)
		}
	}
	c.render(w, status, "settings", page{Session: s, Title: "Settings", Flash: r.URL.Query().Get("flash"), Error: problem, Data: d})
}

func (c *Console) saveFile(w http.ResponseWriter, r *http.Request, s *Session) {
	f := homefiles.File{Path: r.FormValue("path"), Content: r.FormValue("content")}
	err := c.homeFiles.Save(r.Context(), s.Sub, f, r.FormValue("new") != "")
	var ve homestore.ValidationError
	if errors.As(err, &ve) {
		c.settings(w, r, s, http.StatusUnprocessableEntity, ve.Msg, &f)
		return
	}
	if err != nil {
		c.internal(w, "saveFile", err)
		return
	}
	http.Redirect(w, r, withFlash(fileURL(f.Path), "Saved "+f.Path+". Sessions you launch from now on have it."), http.StatusSeeOther)
}

func (c *Console) deleteFile(w http.ResponseWriter, r *http.Request, s *Session) {
	if err := c.homeFiles.Delete(r.Context(), s.Sub, r.FormValue("path")); err != nil {
		c.internal(w, "deleteFile", err)
		return
	}
	http.Redirect(w, r, withFlash(settingsPath, "Deleted "+r.FormValue("path")+". Running sessions keep their copy."), http.StatusSeeOther)
}
