// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The SDK build takes the removal scripts from tailcoop/Makefile (make-expanded: $ is written
// $$, comments are dropped), the ipk build from tailcoop/files. Both must carry the same script.
func TestMakefileRemovalScriptsMatchFiles(t *testing.T) {
	mk, err := os.ReadFile(filepath.Join("tailcoop", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"prerm", "postrm"} {
		body, ok := makefileDefine(string(mk), "Package/tailcoop/"+name)
		if !ok {
			t.Fatalf("tailcoop/Makefile: define Package/tailcoop/%s is missing", name)
		}
		src, err := os.ReadFile(filepath.Join("tailcoop", "files", "tailcoop."+name))
		if err != nil {
			t.Fatal(err)
		}
		want := scriptLines(strings.ReplaceAll(string(src), "$", "$$"))
		if got := scriptLines(body); got != want {
			t.Errorf("tailcoop/Makefile %s differs from files/tailcoop.%s", name, name)
			t.Logf("Makefile:\n%s\nfiles:\n%s", got, want)
		}
	}
}

// makefileDefine returns the body of `define <name>` ... `endef`, if present.
func makefileDefine(mk, name string) (string, bool) {
	const nl = "\n"
	_, body, ok := strings.Cut(mk, "define "+name+nl)
	if !ok {
		return "", false
	}
	body, _, ok = strings.Cut(body, nl+"endef"+nl)
	return body, ok
}

// scriptLines keeps what the shell executes: no comment lines, no blank lines.
func scriptLines(s string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}
