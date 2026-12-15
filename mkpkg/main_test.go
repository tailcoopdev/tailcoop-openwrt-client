// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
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

// buildRealIPK builds the tailcoop ipk the way build.sh does, from the package's real init and
// control scripts (tailcoop/files/), with a stub binary.
func buildRealIPK(t *testing.T, arch, out string) error {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "tailcoop")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return buildTailcoopIPK("0.1.0", "1", arch, bin, "../tailcoop/files/tailcoop.init", out)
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
		"luci":     func(out string) error { return buildLuciIPK("0.1.0", "1", "../luci-app-tailcoop", out) },
		"tailcoop": func(out string) error { return buildRealIPK(t, "x86_64", out) },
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
	out := filepath.Join(dir, "tailcoop.ipk")
	if err := buildRealIPK(t, "x86_64", out); err != nil {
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
	if err := buildRealIPK(t, "x86_64", again); err != nil {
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
	out := filepath.Join(dir, "tailcoop.ipk")
	if err := buildRealIPK(t, "mipsel_24kc", out); err != nil {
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

// Uninstalling used to leave everything behind: no prerm / postrm in the ipk, so the daemon kept
// running, dnsmasq kept the tunnel resolver and the firewall zone stayed in uci. The control
// archive carries both scripts now, as clean as the data (regular files, root, under ./), and
// they do the two halves: prerm stops the daemon and tears the tunnel down while the binary is
// still there, postrm removes the include / zone / autostart links / runtime files in plain
// shell - and keeps /etc/tailcoop so a reinstall finds the user signed in.
func TestTailcoopIPKRemovalScripts(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "tailcoop.ipk")
	if err := buildRealIPK(t, "mipsel_24kc", out); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	ctrl := tgzMembers(t, ipkMembers(t, raw)["./control.tar.gz"])
	checkClean(t, ctrl)
	for _, name := range []string{"./prerm", "./postrm"} {
		m := ctrl[name]
		if m.header == nil {
			t.Fatalf("the ipk has no %s: opkg removes the package without stopping the daemon or restoring DNS", name)
		}
		if m.header.Mode != 0o755 || !strings.HasPrefix(string(m.body), "#!/bin/sh\n") {
			t.Fatalf("%s: mode %o, body:\n%s", name, m.header.Mode, m.body)
		}
		if !strings.Contains(string(m.body), "${IPKG_INSTROOT}") {
			t.Fatalf("%s does not skip image builds (IPKG_INSTROOT)", name)
		}
	}
	prerm, postrm := string(ctrl["./prerm"].body), string(ctrl["./postrm"].body)
	// prerm: stop the service (procd would respawn a plain kill), then the daemon's own teardown.
	for _, want := range []string{"/etc/init.d/tailcoop stop", "tailcoop cleanup"} {
		if !strings.Contains(prerm, want) {
			t.Fatalf("prerm lacks %q:\n%s", want, prerm)
		}
	}
	// postrm: DNS back, firewall zone and forwardings gone, autostart links and runtime files.
	for _, want := range []string{"/tmp/dnsmasq*/tailcoop.conf", "/etc/init.d/dnsmasq restart", "delete firewall.tailcoop", "/etc/init.d/firewall reload", "/etc/rc.d/S*tailcoop", "/var/run/tailcoop"} {
		if !strings.Contains(postrm, want) {
			t.Fatalf("postrm lacks %q:\n%s", want, postrm)
		}
	}
	// User state survives the removal (reinstall restores it); the trade-off is written down.
	if strings.Contains(postrm, "rm -rf /etc/tailcoop") || !strings.Contains(postrm, "/etc/tailcoop is KEPT") {
		t.Fatalf("postrm must keep /etc/tailcoop and say so:\n%s", postrm)
	}
	// The ipk and the apk carry the same script text (apk-mkpkg.sh reads the same files).
	for name, body := range map[string]string{"../tailcoop/files/tailcoop.prerm": prerm, "../tailcoop/files/tailcoop.postrm": postrm} {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != body {
			t.Fatalf("%s differs from the ipk's copy", name)
		}
	}
}

// The maintainer scripts run under busybox ash on the router: at least make sure they parse.
func TestControlScriptsParse(t *testing.T) {
	for _, name := range []string{"../tailcoop/files/tailcoop.init", "../tailcoop/files/tailcoop.prerm", "../tailcoop/files/tailcoop.postrm"} {
		if out, err := exec.Command("sh", "-n", name).CombinedOutput(); err != nil {
			t.Fatalf("sh -n %s: %v: %s", name, err, out)
		}
	}
}

// An upgrade puts the new binary under the running daemon, and `start` does not restart a
// service that runs. Found on a router when 0.1.1 was released: after `apk upgrade` the daemon
// of 0.1.0 went on running, with its file deleted. The postinst restarts a running service
// when it runs as an upgrade (apk sets PKG_UPGRADE); a fresh install is only started, and on
// opkg the old package's prerm has stopped the daemon before this runs.
func TestPostinstRestartsRunningDaemonOnUpgrade(t *testing.T) {
	post := realPostinst(t)
	want := "if [ -n \"$PKG_UPGRADE\" ] && /etc/init.d/tailcoop running; then\n" +
		"\t\t/etc/init.d/tailcoop restart\n\tfi\n\t/etc/init.d/tailcoop start\n}\n"
	if !strings.HasSuffix(post, want) {
		t.Fatalf("the postinst does not end with the upgrade branch and the start:\n%s", post)
	}
	// counted on what the shell executes: the comment names both words as well
	if run := shellLines(post); strings.Count(run, "restart") != 1 || strings.Count(run, "/etc/init.d/tailcoop start") != 1 {
		t.Fatalf("restart belongs to the upgrade branch only, and the start comes after it:\n%s", run)
	}
	file := filepath.Join(t.TempDir(), "postinst")
	if err := os.WriteFile(file, []byte(post), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("sh", "-n", file).CombinedOutput(); err != nil {
		t.Fatalf("sh -n postinst: %v: %s", err, out)
	}
}

// The SDK build takes the postinst from tailcoop/Makefile, the ipk from main.go: what the shell
// executes has to be the same in both.
func TestMakefilePostinstMatchesIPK(t *testing.T) {
	mk, err := os.ReadFile("../tailcoop/Makefile")
	if err != nil {
		t.Fatal(err)
	}
	const head = "define Package/tailcoop/postinst\n"
	start := strings.Index(string(mk), head)
	if start < 0 {
		t.Fatalf("tailcoop/Makefile has no %q", head)
	}
	rest := string(mk)[start+len(head):]
	end := strings.Index(rest, "\nendef")
	if end < 0 {
		t.Fatalf("tailcoop/Makefile: define Package/tailcoop/postinst has no endef")
	}
	if got, want := shellLines(realPostinst(t)), shellLines(rest[:end]); got != want {
		t.Fatalf("the postinst of the ipk and Package/tailcoop/postinst of the Makefile differ:\nipk:\n%s\nMakefile:\n%s", got, want)
	}
}

// realPostinst is the postinst of the tailcoop ipk as build.sh packs it.
func realPostinst(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "tailcoop.ipk")
	if err := buildRealIPK(t, "x86_64", out); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(tgzMembers(t, ipkMembers(t, raw)["./control.tar.gz"])["./postinst"].body)
}

var bracedVar = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// shellLines keeps what the shell executes: no comment lines, no blank lines, and $ as the
// shell sees it (make escapes it as $$; the Makefile writes ${IPKG_INSTROOT}, the ipk
// $IPKG_INSTROOT - the same to the shell).
func shellLines(s string) string {
	var b strings.Builder
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(bracedVar.ReplaceAllString(strings.ReplaceAll(l, "$$", "$"), "$$$1"))
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		b.WriteString(l)
		b.WriteString("\n")
	}
	return b.String()
}
