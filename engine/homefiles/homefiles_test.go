// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package homefiles

import (
	"strings"
	"testing"
)

func TestCheckPath(t *testing.T) {
	for _, p := range []string{".bashrc", ".config/code-server/config.yaml", "bin/hi", ".local/share/code-server/User/settings.json", "a..b", "-x"} {
		if err := CheckPath(p); err != nil {
			t.Errorf("%q refused: %v", p, err)
		}
	}
	for _, p := range []string{"", ".", "..", "../x", "a/../../x", "/etc/passwd", "~/.bashrc", "a//b", "a/", "./a", "a/./b", "a b", "a\nb", "$(id)", `a\b`, "é", strings.Repeat("a", 201)} {
		if CheckPath(p) == nil {
			t.Errorf("%q accepted", p)
		}
	}
}

func TestCheck(t *testing.T) {
	ok := []File{{".bashrc", "PS1='\x1b[1m$ \x1b[0m'\n\talias ll='ls -l'\n"}, {".vimrc", ""}}
	if err := Check(ok); err != nil {
		t.Fatal(err)
	}
	many := make([]File, MaxFiles+1)
	for i := range many {
		many[i].Path = strings.Repeat("a", i+1)
	}
	for name, fs := range map[string][]File{
		"twice":           {{"a", ""}, {"a", ""}},
		"file and dir":    {{".config", ""}, {".config/x", ""}},
		"dir and file":    {{".config/x", ""}, {".config", ""}},
		"nul":             {{"a", "x\x00y"}},
		"carriage return": {{"a", "x\ry"}},
		"not UTF-8":       {{"a", "\xff"}},
		"too big":         {{"a", strings.Repeat("x", MaxTotal)}, {"b", "x"}},
		"too many":        many,
		"private key":     {{"key", "-----BEGIN OPENSSH PRIVATE KEY-----\n"}},
		"PGP key":         {{"key", "x\n-----BEGIN PGP PRIVATE KEY BLOCK-----\n"}},
	} {
		if Check(fs) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCleanAndForLogin(t *testing.T) {
	if got := Clean("a\r\nb"); got != "a\nb\n" {
		t.Errorf("%q", got)
	}
	if Clean("") != "" {
		t.Error("an empty file grew")
	}
	if got := ForLogin([]File{{".bashrc", "x"}}); len(got) != 2 || got[1].Path != ".bash_profile" {
		t.Errorf("%+v", got)
	}
	for _, own := range []string{".bash_profile", ".bash_login", ".profile"} {
		if got := ForLogin([]File{{".bashrc", "x"}, {own, "y"}}); len(got) != 2 || got[1].Content != "y" {
			t.Errorf("%s: %+v", own, got)
		}
	}
	if got := ForLogin([]File{{".vimrc", "x"}}); len(got) != 1 {
		t.Errorf("no .bashrc: %+v", got)
	}
}
