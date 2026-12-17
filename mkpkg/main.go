// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: Apache-2.0

// Command mkpkg builds OpenWrt installation artifacts for the TailCoop client without the
// OpenWrt SDK: opkg-format .ipk packages (a gzip-compressed tar of ./debian-binary +
// ./control.tar.gz + ./data.tar.gz, the container ipkg-build writes since 23.05) and the
// prebuilt-binary tarball the SDK package Makefile downloads (tailcoop-<version>-bin.tar.gz).
//
//	mkpkg ipk    -version 0.1.0 -arch x86_64 -bin dist/tailcoop-amd64 -init tailcoop/files/tailcoop.init -out dist/tailcoop_0.1.0-1_x86_64.ipk
//	          (prerm / postrm are read next to the init script: tailcoop/files/tailcoop.prerm,
//	           tailcoop/files/tailcoop.postrm; -prerm / -postrm override the paths)
//	mkpkg luci   -version 0.1.0 -src luci-app-tailcoop -out dist/luci-app-tailcoop_0.1.0-1_all.ipk
//	mkpkg i18n   -version 0.1.0 -lang zh-cn -label '简体中文 (Simplified Chinese)' -po luci-app-tailcoop/po/zh-cn/tailcoop.po -out dist/luci-i18n-tailcoop-zh-cn_0.1.0-1_all.ipk -root-out dist/i18n-root
//	          (-root-out: the package's file tree, so apk-mkpkg.sh packs the very same files)
//	mkpkg bintar -version 0.1.0 -dir dist -out dist/tailcoop-0.1.0-bin.tar.gz
//	mkpkg ksp    -version 0.1.0 -platform hnd -bin dist/tailcoop-arm -src ksp-plugin/tailcoop -out dist/tailcoop-ksp-arm-0.1.0.tar.gz
//
// apk-based releases (25.12+) build from tailcoop/ + luci-app-tailcoop/ with the SDK (luci.mk
// gives that package the same postinst as luciPostinst below).
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"flag"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const maintainer = "Junjun Zhang <dev@tailcoop.uk>"

type fileEntry struct {
	name     string // path inside the package, e.g. "usr/bin/tailcoop"
	data     []byte
	mode     int64
	dir      bool
	symlinks map[string]string // for directories: none
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: mkpkg ipk|luci|lmo|i18n|bintar|ksp ...")
		os.Exit(2)
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	ver := fs.String("version", "", "package version")
	release := fs.String("release", "1", "package release")
	arch := fs.String("arch", "", "OpenWrt Architecture (ipk)")
	bin := fs.String("bin", "", "client binary (ipk: installed as /usr/bin/tailcoop; ksp: bin/tailcoop)")
	init := fs.String("init", "", "procd init script (ipk)")
	prerm := fs.String("prerm", "", "pre-removal script (ipk; default: tailcoop.prerm next to -init)")
	postrm := fs.String("postrm", "", "post-removal script (ipk; default: tailcoop.postrm next to -init)")
	src := fs.String("src", "", "source dir (luci: luci-app-tailcoop; ksp: ksp-plugin/tailcoop)")
	dir := fs.String("dir", "", "directory holding tailcoop-<goarch> binaries (bintar)")
	platform := fs.String("platform", "", "koolcenter platform tag written to .valid, e.g. hnd (ksp)")
	po := fs.String("po", "", "gettext .po file (lmo, i18n)")
	lang := fs.String("lang", "", "LuCI language code, e.g. zh-cn (i18n)")
	label := fs.String("label", "", "language as luci.mk names it, e.g. '简体中文 (Simplified Chinese)' (i18n)")
	rootOut := fs.String("root-out", "", "also write the i18n package's file tree here (i18n)")
	out := fs.String("out", "", "output file")
	_ = fs.Parse(os.Args[2:])
	if *out == "" || (*ver == "" && os.Args[1] != "lmo") {
		fmt.Fprintln(os.Stderr, "-version and -out are required")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "ipk":
		err = buildTailcoopIPKWith(*ver, *release, *arch, *bin, *init, *prerm, *postrm, *out)
	case "luci":
		err = buildLuciIPK(*ver, *release, *src, *out)
	case "lmo":
		err = buildLMO(*po, *out)
	case "i18n":
		err = buildI18nIPK(*ver, *release, *lang, *label, *po, *out, *rootOut)
	case "bintar":
		err = buildBinTar(*ver, *dir, *out)
	case "ksp":
		err = buildKSP(*ver, *platform, *bin, *src, *out)
	default:
		err = fmt.Errorf("unknown subcommand %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "mkpkg:", err)
		os.Exit(1)
	}
	fmt.Println("wrote", *out)
}

func buildTailcoopIPK(ver, release, arch, bin, init, out string) error {
	return buildTailcoopIPKWith(ver, release, arch, bin, init, "", "", out)
}

// buildTailcoopIPKWith is buildTailcoopIPK with the removal scripts given explicitly; empty
// prerm / postrm mean the files next to the init script, where the package keeps them.
//
// Lifecycle: postinst enables and starts the service; prerm stops the daemon and tears the
// tunnel down while the binary is still installed (opkg/apk run postrm after the files are
// gone); postrm removes the dnsmasq include, the firewall zone, the autostart links and the
// /tmp and /var/run leftovers, and keeps /etc/tailcoop (user state, see the script).
func buildTailcoopIPKWith(ver, release, arch, bin, init, prerm, postrm, out string) error {
	if arch == "" || bin == "" || init == "" {
		return fmt.Errorf("ipk needs -arch, -bin, -init")
	}
	b, err := os.ReadFile(bin)
	if err != nil {
		return err
	}
	ini, err := os.ReadFile(init)
	if err != nil {
		return err
	}
	if prerm == "" {
		prerm = filepath.Join(filepath.Dir(init), "tailcoop.prerm")
	}
	if postrm == "" {
		postrm = filepath.Join(filepath.Dir(init), "tailcoop.postrm")
	}
	pre, err := readControlScript(prerm, "prerm")
	if err != nil {
		return err
	}
	post, err := readControlScript(postrm, "postrm")
	if err != nil {
		return err
	}
	data := []fileEntry{
		{name: "usr", mode: 0o755, dir: true},
		{name: "usr/bin", mode: 0o755, dir: true},
		{name: "usr/bin/tailcoop", data: b, mode: 0o755},
		{name: "etc", mode: 0o755, dir: true},
		{name: "etc/init.d", mode: 0o755, dir: true},
		{name: "etc/init.d/tailcoop", data: ini, mode: 0o755},
		{name: "etc/tailcoop", mode: 0o700, dir: true},
	}
	control := fmt.Sprintf("Package: tailcoop\nVersion: %s-%s\nDepends: kmod-tun, ip-full, ca-bundle, dnsmasq\nProvides: tailcoop\nSection: net\nArchitecture: %s\nInstalled-Size: %d\nMaintainer: %s\nDescription: TailCoop VPN client (userspace WireGuard + router integration)\n  Static multi-call binary (tunneld / rpc / cli) on wireguard-go with the wgbind\n  obfuscation layer; split routes keep LAN direct, dnsmasq upstream follows the tunnel,\n  masquerading firewall zone for LAN clients, procd service with unattended reconnect.\n",
		ver, release, arch, (len(b)+4095)/4096*4, maintainer)
	// The same script as Package/tailcoop/postinst in tailcoop/Makefile (a test compares the two).
	// On an upgrade (PKG_UPGRADE, set by apk) the daemon of the old version is still running with
	// its file replaced: start does not restart it, so it is restarted here. opkg stops it with
	// the old package's prerm before this runs.
	postinst := "#!/bin/sh\n[ -n \"$IPKG_INSTROOT\" ] || {\n\tchmod 0700 /etc/tailcoop 2>/dev/null\n\t/etc/init.d/tailcoop enable\n" +
		"\t# An upgrade (apk sets PKG_UPGRADE) puts the new binary under the running daemon, and\n" +
		"\t# start does not restart a service that runs: restart it, so that the new binary is\n" +
		"\t# what runs. opkg stops the daemon with the old package's prerm before this runs.\n" +
		"\tif [ -n \"$PKG_UPGRADE\" ] && /etc/init.d/tailcoop running; then\n" +
		"\t\t/etc/init.d/tailcoop restart\n" +
		"\tfi\n" +
		"\t/etc/init.d/tailcoop start\n}\n"
	return writeIPK(out, data, control,
		fileEntry{name: "postinst", data: []byte(postinst), mode: 0o755},
		fileEntry{name: "prerm", data: pre, mode: 0o755},
		fileEntry{name: "postrm", data: post, mode: 0o755},
	)
}

// readControlScript reads a maintainer script as the package ships it (shebang kept: opkg runs
// it through /bin/sh, apk's wrapper appends it after its own header).
func readControlScript(path, name string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s script: %w", name, err)
	}
	if len(b) == 0 || !strings.HasPrefix(string(b), "#!") {
		return nil, fmt.Errorf("%s script %s: must start with a shebang", name, path)
	}
	return b, nil
}

// luciPostinst is what luci.mk gives every LuCI package: drop the LuCI caches and make rpcd
// re-read its ACL files. rpcd loads /usr/share/rpcd/acl.d only when it starts, so without the
// reload a freshly installed page answers "Access denied" until the next reboot. The reload
// is a restart through procd: open LuCI sessions are logged out.
const luciPostinst = "#!/bin/sh\n[ \"${IPKG_NO_SCRIPT}\" = \"1\" ] && exit 0\n[ -n \"${IPKG_INSTROOT}\" ] || {\n\trm -f /tmp/luci-indexcache.*\n\trm -rf /tmp/luci-modulecache/\n\t/etc/init.d/rpcd reload 2>/dev/null\n\texit 0\n}\n"

func buildLuciIPK(ver, release, src, out string) error {
	if src == "" {
		return fmt.Errorf("luci needs -src")
	}
	var data []fileEntry
	// htdocs/<path> → /www/<path>, root/<path> → /<path> (exactly how luci.mk installs).
	for _, m := range [][2]string{{"htdocs", "www"}, {"root", ""}} {
		base := filepath.Join(src, m[0])
		err := filepath.Walk(base, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(src, path)
			parts := strings.Split(filepath.ToSlash(rel), "/")
			dest := strings.TrimPrefix(m[1]+"/"+strings.Join(parts[1:], "/"), "/")
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			data = append(data, fileEntry{name: dest, data: b, mode: 0o644})
			return nil
		})
		if err != nil {
			return fmt.Errorf("walk %s: %w", base, err)
		}
	}
	sort.Slice(data, func(i, j int) bool { return data[i].name < data[j].name })
	control := fmt.Sprintf("Package: luci-app-tailcoop\nVersion: %s-%s\nDepends: luci-base, tailcoop, rpcd-mod-file\nSection: luci\nArchitecture: all\nMaintainer: %s\nDescription: LuCI app for the TailCoop VPN client\n  Login (email code / account device code / token), connect switch, exit region,\n  usage, activation codes, diagnostics and logs.\n",
		ver, release, maintainer)
	return writeIPK(out, data, control, fileEntry{name: "postinst", data: []byte(luciPostinst), mode: 0o755})
}

// writeIPK assembles the package: data.tar.gz (every directory a file is written into
// included), control.tar.gz (control, the maintainer scripts in the given order, md5sums) and
// the outer tar that ipkg-build writes since 23.05.
func writeIPK(out string, data []fileEntry, control string, scripts ...fileEntry) error {
	data = withParentDirs(data)
	dataTgz, err := tgz(data, true)
	if err != nil {
		return err
	}
	ctrl := []fileEntry{{name: "control", data: []byte(control), mode: 0o644}}
	ctrl = append(ctrl, scripts...)
	// md5sums over data files (opkg verifies when present).
	var md bytes.Buffer
	for _, f := range data {
		if !f.dir {
			fmt.Fprintf(&md, "%x  %s\n", md5sum(f.data), f.name)
		}
	}
	ctrl = append(ctrl, fileEntry{name: "md5sums", data: md.Bytes(), mode: 0o644})
	ctrlTgz, err := tgz(ctrl, false)
	if err != nil {
		return err
	}
	// The container is what ipkg-build writes since OpenWrt 23.05: a gzip-compressed tar. opkg of
	// these releases reads only this one. The Debian-style "ar" container it no longer understands:
	// such a package installs without an error and without a single file, because the metadata
	// comes from the feed index and the data archive is simply never found.
	return plainTGZ([]fileEntry{
		{name: "./debian-binary", data: []byte("2.0\n"), mode: 0o644},
		{name: "./control.tar.gz", data: ctrlTgz, mode: 0o644},
		{name: "./data.tar.gz", data: dataTgz, mode: 0o644},
	}, out)
}

// withParentDirs adds a directory entry (0755) for every directory a file is written into that
// the package does not list already, parents first. opkg of 23.05/24.10 extracts without creating
// leading directories and ignores the error, so a file in a directory the package does not carry
// is silently not installed (the LuCI view was, while files next to it in existing directories
// were). ipkg-build's packages carry every directory of their staging tree.
func withParentDirs(entries []fileEntry) []fileEntry {
	have := map[string]bool{}
	for _, e := range entries {
		if e.dir {
			have[e.name] = true
		}
	}
	var dirs []fileEntry
	for _, e := range entries {
		if e.dir {
			continue
		}
		for d := path.Dir(e.name); d != "." && d != "/" && !have[d]; d = path.Dir(d) {
			have[d] = true
			dirs = append(dirs, fileEntry{name: d, mode: 0o755, dir: true})
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].name < dirs[j].name })
	return append(dirs, entries...)
}

func tgz(entries []fileEntry, withDirs bool) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := &tar.Header{Name: "./" + e.name, Mode: e.mode, ModTime: time.Unix(0, 0), Format: tar.FormatGNU}
		if e.dir {
			if !withDirs {
				continue
			}
			h.Typeflag = tar.TypeDir
			if err := tw.WriteHeader(h); err != nil {
				return nil, err
			}
			continue
		}
		h.Typeflag = tar.TypeReg
		h.Size = int64(len(e.data))
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if _, err := tw.Write(e.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func buildBinTar(ver, dir, out string) error {
	arches := []string{"amd64", "arm64", "mipsle", "mips", "arm", "riscv64"}
	var entries []fileEntry
	for _, a := range arches {
		b, err := os.ReadFile(filepath.Join(dir, "tailcoop-"+a))
		if err != nil {
			continue
		}
		entries = append(entries, fileEntry{name: "tailcoop-" + a, data: b, mode: 0o755})
	}
	if len(entries) == 0 {
		return fmt.Errorf("no tailcoop-* binaries in %s", dir)
	}
	return plainTGZ(entries, out)
}

// plainTGZ writes entries as one gzipped tar: plain names (no "./" prefix), GNU headers, a
// fixed timestamp - the same layout the SDK-produced tarballs use.
func plainTGZ(entries []fileEntry, out string) error {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: e.mode, Size: int64(len(e.data)), ModTime: time.Unix(0, 0), Format: tar.FormatGNU}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := tw.Write(e.data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return os.WriteFile(out, buf.Bytes(), 0o644)
}

// kspDescription is the one-line text the koolcenter software center lists under the plugin.
const kspDescription = "路由器VPN客户端：页面内登录、一键连接、切换出口、流量与套餐、激活码兑换"

// buildKSP packs a koolcenter (ASUSWrt-Merlin 388 软件中心) offline-install package. The
// firmware's installer untars the archive under /tmp, insists on install.sh, webs/Module_<name>.asp
// and scripts/ next to it, checks the platform tag in .valid, then runs install.sh. The package
// file name must start with the module name (xxx[_-]...tar.gz): that is how the installer finds
// the directory.
func buildKSP(ver, platform, bin, src, out string) error {
	entries, err := kspEntries(ver, platform, bin, src)
	if err != nil {
		return err
	}
	return plainTGZ(entries, out)
}

// kspEntries is the package listing in a stable order: generated metadata, the client binary
// and the plugin source tree, after the checks that would otherwise fail half way through an
// install on the router.
func kspEntries(ver, platform, bin, src string) ([]fileEntry, error) {
	name, err := kspName(platform, bin, src)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(bin)
	if err != nil {
		return nil, err
	}
	entries := []fileEntry{
		{name: name + "/.valid", data: []byte(platform + "\n"), mode: 0o644},
		{name: name + "/version", data: []byte(ver + "\n"), mode: 0o644},
		{name: name + "/description", data: []byte(kspDescription + "\n"), mode: 0o644},
		{name: name + "/bin/tailcoop", data: b, mode: 0o755},
	}
	files, err := kspSourceFiles(src, name)
	if err != nil {
		return nil, err
	}
	entries = append(entries, files...)
	err = kspRequire(entries, name)
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	return entries, err
}

// kspName is the module name: the base of the source directory, which must also start the
// package file name. The command line is validated here so one message covers it all.
func kspName(platform, bin, src string) (string, error) {
	if platform == "" || bin == "" || src == "" {
		return "", fmt.Errorf("ksp needs -platform, -bin and -src")
	}
	name := filepath.Base(filepath.Clean(src))
	if name == "." || name == ".." || strings.ContainsAny(name, `-_ `) {
		return "", fmt.Errorf("ksp module name %q must be a plain directory name (no separators, - or _)", name)
	}
	return name, nil
}

// kspSourceFiles is the plugin source tree as package entries (dot files are skipped).
func kspSourceFiles(src, name string) ([]fileEntry, error) {
	var files []fileEntry
	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || strings.HasPrefix(info.Name(), ".") {
			return nil
		}
		f, err := kspFile(src, name, path)
		files = append(files, f)
		return err
	})
	return files, err
}

// kspFile is one source-tree file; scripts and *.sh stay executable in the archive.
func kspFile(src, name, path string) (fileEntry, error) {
	rel, err := filepath.Rel(src, path)
	if err != nil {
		return fileEntry{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fileEntry{}, err
	}
	rel = filepath.ToSlash(rel)
	mode := int64(0o644)
	if strings.HasPrefix(rel, "scripts/") || strings.HasSuffix(rel, ".sh") {
		mode = 0o755
	}
	return fileEntry{name: name + "/" + rel, data: data, mode: mode}, nil
}

// kspRequire fails when something the firmware's installer insists on is missing.
func kspRequire(entries []fileEntry, name string) error {
	need := []string{name + "/install.sh", name + "/webs/Module_" + name + ".asp", name + "/scripts/tailcoop_status.sh"}
	have := map[string]bool{}
	for _, e := range entries {
		have[e.name] = true
	}
	for _, n := range need {
		if !have[n] {
			return fmt.Errorf("%s is missing: the koolcenter installer requires it", n)
		}
	}
	return nil
}

func md5sum(b []byte) []byte {
	sum := md5.Sum(b) // #nosec G401 -- opkg's md5sums format is defined as MD5
	return sum[:]
}
