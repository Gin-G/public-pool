// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

// Package homefiles is the settings files a person keeps at the hub (their
// .bashrc, .gitconfig, editor settings) and gets in the home directory of
// every session they launch, at every site (ADR-0039). The hub checks them
// when they are saved, and the site's agent checks them again.
//
// Boundary: engine package; must never import product/... (ADR-0001).
package homefiles

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Limits. The files travel in a signed work order and start the session's
// setup container, so they stay small.
const (
	MaxFiles = 20
	MaxTotal = 64 << 10 // bytes, of all files together
	MaxPath  = 200
)

// File is one text file. Path is relative to the home directory.
type File struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// privateKey matches the header of a PEM, OpenSSH or PGP private key.
var privateKey = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)

var segment = regexp.MustCompile(`^[A-Za-z0-9._+@-]+$`)

// CheckPath: a plain relative path that stays inside the home directory.
func CheckPath(p string) error {
	switch {
	case p == "":
		return fmt.Errorf("give the file a name, such as .bashrc")
	case len(p) > MaxPath:
		return fmt.Errorf("%.40s…: a file's name can be at most %d characters", p, MaxPath)
	case strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~"):
		return fmt.Errorf("%s: name it from your home directory, such as .bashrc or .config/app/settings.json", p)
	case path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../"):
		return fmt.Errorf("%s: that isn't a file inside your home directory", p)
	}
	for _, s := range strings.Split(p, "/") {
		if !segment.MatchString(s) {
			return fmt.Errorf("%s: use only letters, digits and . _ + @ - in names", p)
		}
	}
	return nil
}

// Clean makes text what a Unix tool expects: browsers send CRLF line ends,
// and a last line should end.
func Clean(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return text
}

// Check validates one person's whole set.
func Check(files []File) error {
	if len(files) > MaxFiles {
		return fmt.Errorf("at most %d files", MaxFiles)
	}
	total := 0
	var seen []string
	for _, f := range files {
		if err := CheckPath(f.Path); err != nil {
			return err
		}
		for _, o := range seen {
			if o == f.Path {
				return fmt.Errorf("%s is there twice", f.Path)
			}
			if strings.HasPrefix(o, f.Path+"/") || strings.HasPrefix(f.Path, o+"/") {
				return fmt.Errorf("%s and %s can't both exist: one would be a directory", o, f.Path)
			}
		}
		seen = append(seen, f.Path)
		if !utf8.ValidString(f.Content) || strings.ContainsFunc(f.Content, func(r rune) bool {
			return r != '\n' && r != '\t' && r != '\x1b' && (r < ' ' || r == 0x7f)
		}) {
			return fmt.Errorf("%s: only text files", f.Path)
		}
		if privateKey.MatchString(f.Content) {
			return fmt.Errorf("%s holds a private key. Don't keep keys here: the admins of every site you launch at can read these files", f.Path)
		}
		total += len(f.Content)
	}
	if total > MaxTotal {
		return fmt.Errorf("your files come to %d KiB together, over the %d KiB limit", (total+1023)>>10, MaxTotal>>10)
	}
	return nil
}

// ForLogin adds a .bash_profile that loads .bashrc, when there is a .bashrc
// and nothing a login shell would read: web terminals start login shells,
// which don't read .bashrc on their own.
func ForLogin(files []File) []File {
	has := func(p string) bool { return slices.ContainsFunc(files, func(f File) bool { return f.Path == p }) }
	if !has(".bashrc") || has(".bash_profile") || has(".bash_login") || has(".profile") {
		return files
	}
	return append(slices.Clone(files), File{Path: ".bash_profile",
		Content: "# Added by Public Pool: login shells don't read .bashrc on their own.\n. ~/.bashrc\n"})
}
