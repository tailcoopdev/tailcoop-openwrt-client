// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

type member struct {
	header *tar.Header
	body   []byte
}

// ipkMembers splits an .ipk into member name -> body. Since OpenWrt 23.05 ipkg-build writes the
// package as a gzip-compressed tar of ./debian-binary, ./control.tar.gz and ./data.tar.gz, and
// opkg reads nothing else: with the older Debian-style "ar" container it installs a package
// that has no file at all (the metadata comes from the feed index).
func ipkMembers(t *testing.T, b []byte) map[string][]byte {
	t.Helper()
	if len(b) >= 8 && string(b[:8]) == "!<arch>\n" {
		t.Fatal("the ipk is an ar archive: opkg (23.05 and later) cannot read it")
	}
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("the ipk is not a gzip-compressed tar: %v", err)
	}
	out := map[string][]byte{}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("bad tar header in the ipk: %v", err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("reading %s: %v", h.Name, err)
		}
		out[h.Name] = body
	}
	return out
}

// tgzMembers splits a tar.gz into entry name → header + body.
func tgzMembers(t *testing.T, b []byte) map[string]member {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]member{}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		var body []byte
		if h.Typeflag == tar.TypeReg {
			body = make([]byte, h.Size)
			if _, err := io.ReadFull(tr, body); err != nil {
				t.Fatalf("read %s: %v", h.Name, err)
			}
		}
		out[h.Name] = member{header: h, body: body}
	}
}

// checkClean is what a package may contain: directories and regular files only, all owned by
// root, each below "./" (a tarball carrying "." or a foreign uid is how a manual install once
// reset permissions on /usr/share of the bench router).
func checkClean(t *testing.T, members map[string]member) {
	t.Helper()
	for name, m := range members {
		h := m.header
		if name == "./" || name == "./." || !strings.HasPrefix(name, "./") {
			t.Fatalf("unexpected entry %q", name)
		}
		if h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg {
			t.Fatalf("%s: only directories and regular files belong in a package, got type %q", name, h.Typeflag)
		}
		if h.Uid != 0 || h.Gid != 0 {
			t.Fatalf("%s: owned by %d:%d, packages install as root", name, h.Uid, h.Gid)
		}
	}
}

func TestLuciIPKIsCleanAndReloadsRpcd(t *testing.T) {
	src := t.TempDir()
	for _, p := range []string{
		"htdocs/luci-static/resources/view/tailcoop.js",
		"root/usr/share/rpcd/acl.d/luci-app-tailcoop.json",
		"root/usr/share/luci/menu.d/luci-app-tailcoop.json",
	} {
		if err := os.MkdirAll(filepath.Join(src, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, p), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(t.TempDir(), "luci.ipk")
	if err := buildLuciIPK("0.1.0", "1", src, out); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	ar := ipkMembers(t, raw)
	data := tgzMembers(t, ar["./data.tar.gz"])
	checkClean(t, data)
	for _, want := range []string{"./www/luci-static/resources/view/tailcoop.js", "./usr/share/rpcd/acl.d/luci-app-tailcoop.json", "./usr/share/luci/menu.d/luci-app-tailcoop.json"} {
		if data[want].header == nil {
			t.Fatalf("%s missing from the package", want)
		}
		if data[want].header.Mode != 0o644 {
			t.Fatalf("%s has mode %o", want, data[want].header.Mode)
		}
	}
	ctrl := tgzMembers(t, ar["./control.tar.gz"])
	post := ctrl["./postinst"]
	if post.header == nil {
		t.Fatal("the LuCI package has no postinst: rpcd would not load the new ACL file")
	}
	if post.header.Mode != 0o755 {
		t.Fatalf("postinst mode %o", post.header.Mode)
	}
	for _, want := range []string{"/etc/init.d/rpcd reload", "luci-indexcache"} {
		if !strings.Contains(string(post.body), want) {
			t.Fatalf("postinst lacks %q:\n%s", want, post.body)
		}
	}
	if !strings.Contains(string(ctrl["./control"].body), "Depends: luci-base, tailcoop, rpcd-mod-file") {
		t.Fatalf("unexpected control:\n%s", ctrl["./control"].body)
	}
}

// opkg (23.05/24.10) does not create leading directories and ignores the error: the LuCI view
// in its own new directory was not installed while files in existing directories were.
func TestIPKCarriesEveryDirectoryItWritesInto(t *testing.T) {
	for name, build := range map[string]func(out string) error{
		"luci": func(out string) error { return buildLuciIPK("0.1.0", "1", "../luci-app-tailcoop", out) },
		"tailcoop": func(out string) error {
			dir := t.TempDir()
			for _, p := range []string{"tailcoop", "tailcoop.init"} {
				if err := os.WriteFile(filepath.Join(dir, p), []byte("#!/bin/sh\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			return buildTailcoopIPK("0.1.0", "1", "x86_64", filepath.Join(dir, "tailcoop"), filepath.Join(dir, "tailcoop.init"), out)
		},
	} {
		out := filepath.Join(t.TempDir(), name+".ipk")
		if err := build(out); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		data := tgzMembers(t, ipkMembers(t, raw)["./data.tar.gz"])
		have := map[string]bool{}
		for n, m := range data {
			if m.header.Typeflag == tar.TypeDir {
				have[strings.TrimPrefix(n, "./")] = true
			}
		}
		for n, m := range data {
			if m.header.Typeflag == tar.TypeDir {
				continue
			}
			for d := path.Dir(strings.TrimPrefix(n, "./")); d != "."; d = path.Dir(d) {
				if !have[d] {
					t.Fatalf("%s: %s is installed, but the package carries no directory %s", name, n, d)
				}
			}
		}
		if name == "luci" && !have["www/luci-static/resources/view/tailcoop"] {
			t.Fatalf("luci: the view's directory is not in the package: %v", have)
		}
	}
}

func TestIPKContainerIsTheOneOpkgReads(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"tailcoop", "tailcoop.init"} {
		if err := os.WriteFile(filepath.Join(dir, p), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "tailcoop.ipk")
	if err := buildTailcoopIPK("0.1.0", "1", "x86_64", filepath.Join(dir, "tailcoop"), filepath.Join(dir, "tailcoop.init"), out); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	// Exactly what ipkg-build writes: the three members, debian-binary saying 2.0.
	pk := ipkMembers(t, raw)
	if len(pk) != 3 || string(pk["./debian-binary"]) != "2.0\n" || len(pk["./control.tar.gz"]) == 0 || len(pk["./data.tar.gz"]) == 0 {
		names := []string{}
		for n := range pk {
			names = append(names, n)
		}
		t.Fatalf("unexpected ipk members %v", names)
	}
	// The same bytes for the same content: a feed index carries the file's hash.
	again := filepath.Join(dir, "again.ipk")
	if err := buildTailcoopIPK("0.1.0", "1", "x86_64", filepath.Join(dir, "tailcoop"), filepath.Join(dir, "tailcoop.init"), again); err != nil {
		t.Fatal(err)
	}
	raw2, err := os.ReadFile(again)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, raw2) {
		t.Fatal("two builds of the same package differ")
	}
}

func TestTailcoopIPKIsClean(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"tailcoop", "tailcoop.init"} {
		if err := os.WriteFile(filepath.Join(dir, p), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "tailcoop.ipk")
	if err := buildTailcoopIPK("0.1.0", "1", "mipsel_24kc", filepath.Join(dir, "tailcoop"), filepath.Join(dir, "tailcoop.init"), out); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	ar := ipkMembers(t, raw)
	data := tgzMembers(t, ar["./data.tar.gz"])
	checkClean(t, data)
	for name, want := range map[string]int64{"./usr/bin/tailcoop": 0o755, "./etc/init.d/tailcoop": 0o755, "./etc/tailcoop": 0o700} {
		if data[name].header == nil || data[name].header.Mode != want {
			t.Fatalf("%s: got %+v", name, data[name].header)
		}
	}
	post := tgzMembers(t, ar["./control.tar.gz"])["./postinst"]
	if !strings.Contains(string(post.body), "/etc/init.d/tailcoop start") {
		t.Fatalf("postinst does not start the service:\n%s", post.body)
	}
}
