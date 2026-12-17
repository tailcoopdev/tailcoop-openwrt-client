// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDetectPlatform(t *testing.T) {
	none := func(string) bool { return false }
	noUci := func(string) (string, error) { return "", errors.New("nf") }
	uci := func(string) (string, error) { return "/sbin/uci", nil }
	opkg := func(string) (string, error) { return "", errors.New("nf") }
	opkgFound := func(string) (string, error) { return "/opt/bin/opkg", nil }
	noNvram := func(string) string { return "" }
	noTomato := func() bool { return false }
	nvramBuild := func(v string) func(string) string { return func(string) string { return v } }
	has := func(paths ...string) func(string) bool {
		return func(p string) bool {
			for _, x := range paths {
				if p == x {
					return true
				}
			}
			return false
		}
	}
	cases := []struct {
		override string
		exists   func(string) bool
		lookPath func(string) (string, error)
		nvram    func(string) string
		want     string
		kind     string
	}{
		{"", has("/etc/openwrt_release"), noUci, noNvram, "openwrt", "*main.openwrtPlatform"},
		{"", has("/etc/config"), uci, noNvram, "openwrt", "*main.openwrtPlatform"},          // derivative without release file
		{"", has("/opt/etc/init.d"), opkgFound, noNvram, "keenetic", "*main.linuxPlatform"}, // Entware layout + opkg
		{"", has("/opt/etc/init.d"), opkg, noNvram, "linux", "*main.linuxPlatform"},         // no opkg → not keenetic
		{"", has("/jffs/scripts"), noUci, noNvram, "merlin", "*main.linuxPlatform"},         // jffs without a tomato build name → Merlin
		{"", has("/jffs/scripts"), noUci, nvramBuild("freshtomato 2026.5"), "tomato", "*main.linuxPlatform"},
		{"", has("/jffs/scripts"), noUci, nvramBuild(""), "merlin", "*main.linuxPlatform"},
		{"", has("/etc/nvram"), noUci, noNvram, "ddwrt", "*main.linuxPlatform"},
		{"", has("/etc/storage", "/etc/storage/started_script.sh"), noUci, noNvram, "padavan", "*main.linuxPlatform"}, // Padavan has a nvram-like layout too
		{"", none, noUci, noNvram, "linux", "*main.linuxPlatform"},
		{"ddwrt", has("/etc/openwrt_release"), uci, noNvram, "ddwrt", "*main.linuxPlatform"}, // override wins
		{"padavan", none, noUci, noNvram, "padavan", "*main.linuxPlatform"},
		{"tomato", has("/opt/etc/init.d"), opkgFound, noNvram, "tomato", "*main.linuxPlatform"},
		{"keenetic", has("/etc/openwrt_release"), uci, noNvram, "keenetic", "*main.linuxPlatform"},
	}
	for _, c := range cases {
		p := detectPlatformWith(c.override, c.exists, c.lookPath, c.nvram, noTomato)
		if p.Name() != c.want {
			t.Errorf("detect(%q) = %s, want %s", c.override, p.Name(), c.want)
		}
		if k := typeName(p); k != c.kind {
			t.Errorf("detect(%q) type = %s, want %s", c.override, k, c.kind)
		}
	}
}

func typeName(v any) string {
	switch v.(type) {
	case *openwrtPlatform:
		return "*main.openwrtPlatform"
	case *linuxPlatform:
		return "*main.linuxPlatform"
	case *vyosPlatform:
		return "*main.vyosPlatform"
	case *opnsensePlatform:
		return "*main.opnsensePlatform"
	}
	return "other"
}

func TestRenderResolvFile(t *testing.T) {
	got := renderResolvFile([]string{"100.99.0.1", " 1.1.1.1 "})
	if !strings.Contains(got, "nameserver 100.99.0.1\n") || !strings.Contains(got, "nameserver 1.1.1.1\n") {
		t.Fatalf("renderResolvFile = %q", got)
	}
	if strings.Contains(got, "nameserver  1.1.1.1") {
		t.Fatalf("whitespace not trimmed: %q", got)
	}
}

// Merlin / DD-WRT DNS mechanism: back up dnsmasq's resolv-file, replace it, HUP; restore on
// teardown — including the "file did not exist before" case and the firmware regenerating
// the file behind our back (re-apply must win again).
func TestLinuxDNSApplyRestore(t *testing.T) {
	dir := t.TempDir()
	rf := filepath.Join(dir, "resolv.dnsmasq")
	orig := "nameserver 192.168.1.1\n"
	if err := os.WriteFile(rf, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	hups := 0
	oldHup := hupDnsmasq
	hupDnsmasq = func() error { hups++; return nil }
	defer func() { hupDnsmasq = oldHup }()

	p := &linuxPlatform{flavor: "merlin", resolvOverride: rf}
	if err := p.DNSApply([]string{"100.99.0.1"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(rf)
	if string(b) != renderResolvFile([]string{"100.99.0.1"}) {
		t.Fatalf("resolv-file not replaced: %q", b)
	}
	if ob, _ := os.ReadFile(rf + ".tailcoop.orig"); string(ob) != orig {
		t.Fatalf("original not backed up: %q", ob)
	}
	// idempotent while in effect: no extra HUP
	if err := p.DNSApply([]string{"100.99.0.1"}); err != nil || hups != 1 {
		t.Fatalf("re-apply: err=%v hups=%d, want nil/1", err, hups)
	}
	// firmware regenerates the file (WAN reconnect) → re-apply restores the override
	_ = os.WriteFile(rf, []byte("nameserver 10.0.0.1\n"), 0o644)
	if err := p.DNSApply([]string{"100.99.0.1"}); err != nil || hups != 2 {
		t.Fatalf("re-apply after regen: err=%v hups=%d, want nil/2", err, hups)
	}
	if b, _ := os.ReadFile(rf + ".tailcoop.orig"); string(b) != orig {
		t.Fatalf("backup must not be overwritten by a regenerated file: %q", b)
	}
	p.DNSRestore()
	if b, _ := os.ReadFile(rf); string(b) != orig {
		t.Fatalf("not restored: %q", b)
	}
	if _, err := os.Stat(rf + ".tailcoop.orig"); !os.IsNotExist(err) {
		t.Fatalf("backup not removed: %v", err)
	}
	if hups != 3 {
		t.Fatalf("restore must HUP dnsmasq, hups=%d", hups)
	}
	p.DNSRestore() // nothing left: no-op, no panic
	if hups != 3 {
		t.Fatalf("second restore must not HUP, hups=%d", hups)
	}
}

func TestLinuxDNSApplyAbsentFile(t *testing.T) {
	dir := t.TempDir()
	rf := filepath.Join(dir, "resolv.dnsmasq")
	oldHup := hupDnsmasq
	hupDnsmasq = func() error { return nil }
	defer func() { hupDnsmasq = oldHup }()
	p := &linuxPlatform{flavor: "ddwrt", resolvOverride: rf}
	if err := p.DNSApply([]string{"100.99.0.1"}); err != nil {
		t.Fatal(err)
	}
	p.DNSRestore()
	if _, err := os.Stat(rf); !os.IsNotExist(err) {
		t.Fatalf("file that did not exist before must be removed again: %v", err)
	}
}

// The resolver file is whatever the running dnsmasq's config points at. ASUSWrt/Merlin 388
// names the directive `servers-file` (measured on an RT-AX58U, 388.11: /tmp/resolv.dnsmasq,
// next to no-resolv); reading only `resolv-file=` put the override into a file dnsmasq never
// reads, so lookups kept using the WAN resolvers while connected.
func TestResolvFileFromConfServersFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cases := []struct {
		name, conf, want string
		servers          bool
	}{
		{"servers-file (388)", "no-resolv\nservers-file=/tmp/resolv.dnsmasq\nno-poll\n", "/tmp/resolv.dnsmasq", true},
		{"resolv-file (386 and older)", "resolv-file=/etc/resolv.dnsmasq\n", "/etc/resolv.dnsmasq", false},
		{"quoted", "servers-file=\"/tmp/resolv.dnsmasq\"\n", "/tmp/resolv.dnsmasq", true},
		{"both: the last one wins, as in dnsmasq", "resolv-file=/etc/resolv.dnsmasq\nservers-file=/tmp/resolv.dnsmasq\n", "/tmp/resolv.dnsmasq", true},
		{"both, other order", "servers-file=/tmp/resolv.dnsmasq\nresolv-file=/etc/resolv.dnsmasq\n", "/etc/resolv.dnsmasq", false},
		{"none", "no-resolv\nserver=1.1.1.1\n", "", false},
		{"indented", "  servers-file=/tmp/resolv.dnsmasq\n", "/tmp/resolv.dnsmasq", true},
		// verbatim shape of /etc/dnsmasq.conf on the bench router (ASUSWrt-Merlin 388.11)
		{"measured on the RT-AX58U", "pid-file=/var/run/dnsmasq.pid\nuser=nobody\nbind-dynamic\ninterface=br0\nno-resolv\nservers-file=/tmp/resolv.dnsmasq\nno-poll\nconf-dir=/jffs/configs/dnsmasq.d\n", "/tmp/resolv.dnsmasq", true},
	}
	for _, c := range cases {
		got, servers := resolvFileFromConf(write("dnsmasq.conf", c.conf))
		if got != c.want || servers != c.servers {
			t.Errorf("%s: resolvFileFromConf = %q, servers-file=%v; want %q, %v", c.name, got, servers, c.want, c.servers)
		}
	}
	if got, _ := resolvFileFromConf(filepath.Join(dir, "missing")); got != "" {
		t.Errorf("missing config: got %q, want empty", got)
	}
}

func TestStripHook(t *testing.T) {
	user := "#!/bin/sh\nlogger hello\n"
	script := user + "\n" + hookBlock("sh /jffs/tailcoop/start.sh # start TailCoop VPN") + "logger after\n"
	if got := stripHook(script); got != user+"logger after\n" {
		t.Fatalf("stripHook = %q", got)
	}
	if got := stripHook(user); got != user {
		t.Fatalf("untouched script changed: %q", got)
	}
	if got := stripHook(hookBlock("x")); got != "" {
		t.Fatalf("only-hook script = %q", got)
	}
}

func TestHookBlockRoundTrip(t *testing.T) {
	b := hookBlock("sh start.sh")
	if !strings.HasPrefix(b, beginMarker+"\nsh start.sh\n"+endMarker+"\n") {
		t.Fatalf("hookBlock = %q", b)
	}
}

func TestWebAllowMatchesRPCSurface(t *testing.T) {
	// every mutating rpc command the LuCI ACL grants must be in the console allow-list
	for _, c := range []string{"up", "down", "region", "logout", "redeem", "login-email-request", "login-activate", "login-device-poll"} {
		if !webAllow[c] {
			t.Errorf("webAllow missing %q", c)
		}
	}
	if webAllow["cleanup"] || webAllow["tunneld"] || webAllow["install"] {
		t.Fatal("internal commands must not be reachable from the web console")
	}
}

func TestURLParse(t *testing.T) {
	for in, want := range map[string]string{"http://192.168.1.1:7788": "192.168.1.1:7788", "https://router.lan/x/y": "router.lan", "ftp://x": ""} {
		got, err := urlParse(in)
		if got != want || (want == "") != (err != nil) {
			t.Errorf("urlParse(%q) = %q, %v", in, got, err)
		}
	}
}

func TestIsPrivateIP(t *testing.T) {
	for ip, want := range map[string]bool{"192.168.1.1": true, "10.1.2.3": true, "172.16.0.1": true, "172.32.0.1": false, "8.8.8.8": false, "127.0.0.1": true, "169.254.1.1": true, "fd00::1": true, "2001:db8::1": false} {
		if got := isPrivateIP(net.ParseIP(ip)); got != want {
			t.Errorf("isPrivateIP(%s) = %v", ip, got)
		}
	}
}

func TestRenderWebPage(t *testing.T) {
	html := renderWebPage("标题", "徽标", "<p>body</p>")
	if !strings.Contains(html, "<title>TailCoop · 标题</title>") || !strings.Contains(html, "<p>body</p>") {
		t.Fatal("shell did not render title/body")
	}
	// the body must be rendered exactly once (it used to appear before and after the helpers)
	if n := strings.Count(webConsoleHTML, `id="content"`); n != 1 {
		t.Fatalf("console body rendered %d times, want 1", n)
	}
	if n := strings.Count(webLoginHTML, `id="key"`); n != 1 {
		t.Fatalf("login body rendered %d times, want 1", n)
	}
	for _, s := range []string{webLoginHTML, webConsoleHTML} {
		if !strings.Contains(s, "X-Requested-With") || !strings.Contains(s, "TailCoop") {
			t.Fatal("page lost its api helper")
		}
		if strings.Contains(s, "{{") {
			t.Fatal("unrendered template directive in page")
		}
	}
}

func TestDnsmasqConfFromPS(t *testing.T) {
	ps := ` 2123 dnsmasq   S /usr/sbin/dnsmasq -C /var/etc/dnsmasq.conf.cfg01411c -k -x /var/run/dnsmasq.pid
 2317 nobody    S dnsmasq --conf-file=/tmp/merlin/dnsmasq.conf
`
	if got := dnsmasqConfFromPS(ps); got != "/var/etc/dnsmasq.conf.cfg01411c" {
		t.Fatalf("dnsmasqConfFromPS = %q", got)
	}
	if got := dnsmasqConfFromPS("2317 nobody S dnsmasq --conf-file=/tmp/merlin/dnsmasq.conf\n"); got != "/tmp/merlin/dnsmasq.conf" {
		t.Fatalf("long form = %q", got)
	}
	if got := dnsmasqConfFromPS("1 root S /usr/bin/tailcoop rpc status\n"); got != "" {
		t.Fatalf("no dnsmasq = %q", got)
	}
}

func TestResolvFileFromConf(t *testing.T) {
	p := filepath.Join(t.TempDir(), "dnsmasq.conf")
	_ = os.WriteFile(p, []byte("# c\nresolv-file=\"/etc/resolv.dnsmasq\"\nno-resolv\n"), 0o644)
	if got, servers := resolvFileFromConf(p); got != "/etc/resolv.dnsmasq" || servers {
		t.Fatalf("resolvFileFromConf = %q, servers=%v", got, servers)
	}
	if got, _ := resolvFileFromConf(filepath.Join(t.TempDir(), "missing")); got != "" {
		t.Fatalf("missing file = %q", got)
	}
	// no absolute path → ignored, caller falls back to the firmware default
	_ = os.WriteFile(p, []byte("resolv-file=resolv.dnsmasq\n"), 0o644)
	if got, _ := resolvFileFromConf(p); got != "" {
		t.Fatalf("relative path = %q", got)
	}
}

// The override has to be written in the syntax the discovered directive is read in: dnsmasq
// 2.91 on the RT-AX58U logs "config error is REFUSED (EDE: not ready)" for a `nameserver` line
// in a servers-file (no upstream at all) and forwards normally with `server=` lines.
func TestRenderResolverFileSyntax(t *testing.T) {
	dns := []string{"100.99.0.1", " fd99::1 "}
	if got := renderResolverFile(dns, true); got != "# generated by tailcoop tunneld: resolve via the tunnel only (restored on disconnect)\nserver=100.99.0.1\nserver=fd99::1\n" {
		t.Errorf("servers-file syntax = %q", got)
	}
	if got := renderResolverFile(dns, false); got != "# generated by tailcoop tunneld: resolve via the tunnel only (restored on disconnect)\nnameserver 100.99.0.1\nnameserver fd99::1\n" {
		t.Errorf("resolv-file syntax = %q", got)
	}
}

func TestFirmwareLayouts(t *testing.T) {
	// every installable flavour has a persistent root and a boot hook; generic Linux has no hook
	for flavor, root := range map[string]string{"merlin": "/jffs", "ddwrt": "/jffs", "padavan": "/etc/storage", "tomato": "/jffs", "keenetic": "/opt"} {
		l := layoutFor(flavor)
		if l.root != root || l.hook.path == "" || l.rootHint == "" {
			t.Errorf("layoutFor(%s) = %+v", flavor, l)
		}
	}
	if l := layoutFor("linux"); l.hook.path != "" {
		t.Errorf("generic linux must not write a boot hook: %+v", l)
	}
	if l := layoutFor("padavan"); l.hook.path != "/etc/storage/started_script.sh" {
		t.Errorf("padavan hook = %q", l.hook.path)
	}
	if l := layoutFor("tomato"); l.hook.path != "/jffs/scripts/wan-start" || l.standaloneHook {
		t.Errorf("tomato layout = %+v", l)
	}
	if l := layoutFor("keenetic"); l.hook.path != "/opt/etc/init.d/S99tailcoop" || !l.standaloneHook {
		t.Errorf("keenetic layout = %+v", l)
	}
}

// 安装程序文件：内容相同就不重写（同版本重装不往闪存里再写 10 MB，运行中的进程也不会指向被替换的文件）；
// 内容不同、或原来的文件不可执行，才替换。
func TestInstallBinary(t *testing.T) {
	dir := t.TempDir()
	self, dst := filepath.Join(dir, "self"), filepath.Join(dir, "tailcoop")
	if err := os.WriteFile(self, []byte("program-v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := installBinary(self, dst); err != nil {
		t.Fatalf("first install: %v", err)
	}
	st, _ := os.Stat(dst)
	if got, _ := os.ReadFile(dst); string(got) != "program-v1" || st.Mode().Perm() != 0o755 {
		t.Fatalf("installed = %q mode %v", got, st.Mode().Perm())
	}
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(dst, old, old); err != nil {
		t.Fatal(err)
	}
	if err := installBinary(self, dst); err != nil {
		t.Fatalf("same program: %v", err)
	}
	if st, _ := os.Stat(dst); !st.ModTime().Equal(old) {
		t.Errorf("same program must not be rewritten: mtime = %v", st.ModTime())
	}
	if _, err := os.Stat(dst + ".new"); !os.IsNotExist(err) {
		t.Errorf("leftover %s.new", dst)
	}
	if err := os.WriteFile(self, []byte("program-v2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := installBinary(self, dst); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "program-v2" {
		t.Errorf("upgrade not applied: %q", got)
	}
	// 内容相同但丢了可执行位：照样重装（否则启动脚本的 -x 检查过不去）
	if err := os.Chmod(dst, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := installBinary(self, dst); err != nil {
		t.Fatalf("restore exec bit: %v", err)
	}
	if st, _ := os.Stat(dst); st.Mode().Perm() != 0o755 {
		t.Errorf("exec bit not restored: %v", st.Mode().Perm())
	}
}

func TestStartScriptContentGuardsDoubleStart(t *testing.T) {
	code := scriptCode(startScriptContent())
	// stop_daemon must also find a daemon that left no pid file (one started by an older
	// launcher): by name, keeping only the process whose command line says tunneld.
	for _, want := range []string{pidFile, installDir + "/tailcoop tunneld", "stop)", "restart)",
		"$(pidof tailcoop 2>/dev/null)", "grep -q tunneld /proc/$p/cmdline"} {
		if !strings.Contains(code, want) {
			t.Errorf("start script missing %q", want)
		}
	}
	// Whether the daemon runs is read off the process, never asked from it: `tailcoop rpc version`
	// was a second program next to the daemon and the installer, and on a router with little
	// memory that third one died without a word.
	if strings.Contains(code, "rpc version") {
		t.Error("the start script must not run a second program to ask whether the daemon runs")
	}
	// A daemon still running a program that was replaced since is stopped: the link to its
	// program then no longer names the installed file.
	for _, want := range []string{"readlink -f $BIN", "readlink /proc/$p/exe"} {
		if !strings.Contains(code, want) {
			t.Errorf("start script missing %q", want)
		}
	}
}

func TestEntwareInitContent(t *testing.T) {
	s := entwareInitContent()
	if !strings.HasPrefix(s, "#!/bin/sh\n") {
		t.Fatalf("init script must start with a shebang: %q", s[:20])
	}
	for _, want := range []string{beginMarker, endMarker, "start) sh " + startScript + " start", "stop) sh " + startScript + " stop", "restart)"} {
		if !strings.Contains(s, want) {
			t.Errorf("init script missing %q", want)
		}
	}
}

// Keenetic: the resolver is Keenetic's own proxy, the daemon must not touch any resolver file.
func TestKeeneticDNSIsManual(t *testing.T) {
	rf := filepath.Join(t.TempDir(), "resolv.dnsmasq")
	_ = os.WriteFile(rf, []byte("nameserver 192.168.1.1\n"), 0o644)
	p := &linuxPlatform{flavor: "keenetic", resolvOverride: rf}
	if err := p.DNSApply([]string{"100.99.0.1"}); err != nil {
		t.Fatal(err)
	}
	p.DNSRestore()
	if b, _ := os.ReadFile(rf); string(b) != "nameserver 192.168.1.1\n" {
		t.Fatalf("keenetic must not rewrite the resolver file: %q", b)
	}
	if _, err := os.Stat(rf + ".tailcoop.orig"); !os.IsNotExist(err) {
		t.Fatal("keenetic must not create a backup")
	}
	if c := p.DNSCheck(); c.OK || !strings.Contains(c.Detail, "Keenetic") {
		t.Fatalf("DNSCheck = %+v", c)
	}
}

func TestIsDaemonPid(t *testing.T) {
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "10"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "10", "cmdline"), []byte("tailcoop\x00install\x00--uninstall\x00"), 0o644)
	_ = os.MkdirAll(filepath.Join(root, "11"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "11", "cmdline"), []byte("/jffs/tailcoop/tailcoop\x00tunneld\x00"), 0o644)
	if isDaemonPidIn(root, "10") {
		t.Fatal("a non-daemon tailcoop process must not count as the daemon")
	}
	if !isDaemonPidIn(root, "11") {
		t.Fatal("tunneld process must count as the daemon")
	}
	if !isDaemonPidIn(root, "999999999") {
		t.Fatal("unreadable cmdline must count as the daemon (best effort)")
	}
}

// DD-WRT: the boot hook lives in nvram rc_startup (the real x86 firmware runs that one, not
// /jffs/etc/config/*.startup). A fake `nvram` on PATH stands in for the firmware binary.
func TestDDWRTNvramHookLifecycle(t *testing.T) {
	dir := t.TempDir()
	fake := "#!/bin/sh\ncase \"$1\" in\nget) cat \"" + dir + "/store_$2\" 2>/dev/null ;;\nset) k=${2%%=*}; printf '%s' \"${2#*=}\" > \"" + dir + "/store_$k\" ;;\nesac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "nvram"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	oldInstall, oldStart := installDir, startScript
	installDir, startScript = filepath.Join(dir, "tailcoop"), filepath.Join(dir, "tailcoop", "start.sh")
	defer func() { installDir, startScript = oldInstall, oldStart }()

	l := firmwareLayout{root: dir, hook: bootHook{filepath.Join(dir, "config", "tailcoop.startup"), filepath.Join(dir, "config"), "", "rc_startup"}}
	if err := nvramSet("rc_startup", "date > /tmp/x # user's own startup\n"); err != nil {
		t.Fatal(err)
	}
	desc, err := installBootHook(l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(desc, "nvram rc_startup") {
		t.Fatalf("hook description = %q", desc)
	}
	got := nvramGet("rc_startup")
	for _, want := range []string{"date > /tmp/x # user's own startup", beginMarker, "sh " + startScript + " # start TailCoop VPN", endMarker} {
		if !strings.Contains(got, want) {
			t.Errorf("rc_startup missing %q:\n%s", want, got)
		}
	}
	// idempotent: a second install neither duplicates the block nor loses the user's line
	if _, err := installBootHook(l); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(nvramGet("rc_startup"), beginMarker); n != 1 {
		t.Fatalf("hook block count = %d, want 1", n)
	}
	// the best-effort file hook got the same block
	if b, err := os.ReadFile(l.hook.path); err != nil || !strings.Contains(string(b), beginMarker) {
		t.Fatalf("file hook not written: %v", err)
	}
	if err := uninstallSelf(l); err != nil {
		t.Fatal(err)
	}
	if got := nvramGet("rc_startup"); got != "date > /tmp/x # user's own startup" {
		t.Fatalf("uninstall left rc_startup = %q", got)
	}
	if b, err := os.ReadFile(l.hook.path); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	} else if err == nil && strings.Contains(string(b), beginMarker) {
		t.Fatalf("file hook still has the block: %q", b)
	}
}

// The endpoint /32 pin must be the path the kernel used BEFORE the tunnel existed: an exit
// node on the LAN is on-link (dev br0), a public one via the physical gateway; a route that
// already points at the TUN is discarded so the caller falls back to the gateway.
func TestEndpointPins(t *testing.T) {
	routes := map[string]string{
		"192.168.1.2":  "192.168.1.2 dev br0 src 192.168.1.1\n    cache 2 2 br0\n",
		"203.0.113.9":  "203.0.113.9 via 10.0.2.2 dev eth0 src 10.0.2.15\n    cache 2 2 eth0\n",
		"198.51.100.7": "198.51.100.7 dev tailcoop0 table unspec\n",
		"192.0.2.55":   "",
	}
	pins := endpointPins([]string{"192.168.1.2:51820", "203.0.113.9:51820", "198.51.100.7:51820", "192.0.2.55:51820"}, func(ip string) string { return routes[ip] })
	if len(pins) != 4 {
		t.Fatalf("got %d pins: %+v", len(pins), pins)
	}
	want := map[string]gw{
		"192.168.1.2":  {"", "br0"},
		"203.0.113.9":  {"10.0.2.2", "eth0"},
		"198.51.100.7": {},
		"192.0.2.55":   {},
	}
	for _, p := range pins {
		if p.g != want[p.ip.String()] {
			t.Errorf("pin %s = %+v, want %+v", p.ip, p.g, want[p.ip.String()])
		}
	}
}

// Tomato64 (the x86_64 FreshTomato build) leaves build_name/os_name empty and ships an empty
// /jffs: only nvram's script slots identify it. Merlin's nvram has none, so it must stay Merlin.
func TestDetectTomatoByScriptSlots(t *testing.T) {
	nothing := func(string) bool { return false }
	merlinJffs := func(p string) bool { return p == "/jffs/scripts" }
	noNvram := func(string) string { return "" }
	noTomato := func() bool { return false }
	if p := detectPlatformWith("", nothing, func(string) (string, error) { return "", exec.ErrNotFound }, noNvram, func() bool { return true }); p.Name() != "tomato" {
		t.Errorf("Tomato64 layout detected as %q, want tomato", p.Name())
	}
	if p := detectPlatformWith("", merlinJffs, func(string) (string, error) { return "", exec.ErrNotFound }, noNvram, noTomato); p.Name() != "merlin" {
		t.Errorf("Merlin without script slots detected as %q, want merlin", p.Name())
	}
	// Tomato64 ships OpenWrt's uci and our own openwrt path may leave /etc/config behind: the
	// vendor markers must win over the generic uci check.
	uci := func(string) (string, error) { return "/usr/bin/uci", nil }
	tomato64 := func(p string) bool { return p == "/etc/config" || p == "/jffs" }
	if p := detectPlatformWith("", tomato64, uci, noNvram, func() bool { return true }); p.Name() != "tomato" {
		t.Errorf("Tomato64 with uci detected as %q, want tomato", p.Name())
	}
	if p := detectPlatformWith("", func(p string) bool { return p == "/etc/config" }, uci, noNvram, noTomato); p.Name() != "openwrt" {
		t.Errorf("OpenWrt derivative detected as %q, want openwrt", p.Name())
	}
	if tomatoScriptSlots() { // the dev machine has no nvram
		t.Error("tomatoScriptSlots() = true without nvram")
	}
}

func TestDetectPlatformVyosOpnsense(t *testing.T) {
	none := func(string) bool { return false }
	noUci := func(string) (string, error) { return "", errors.New("nf") }
	noNvram := func(string) string { return "" }
	noTomato := func() bool { return false }
	has := func(paths ...string) func(string) bool {
		return func(p string) bool {
			for _, x := range paths {
				if p == x {
					return true
				}
			}
			return false
		}
	}
	cases := []struct {
		override string
		exists   func(string) bool
		want     string
		kind     string
	}{
		{"", has("/usr/libexec/vyos/init/vyos-router"), "vyos", "*main.vyosPlatform"},
		{"", has("/conf/config.xml", "/usr/local/opnsense"), "opnsense", "*main.opnsensePlatform"},
		{"", has("/conf/config.xml"), "linux", "*main.linuxPlatform"}, // half the OPNsense signature is not enough
		{"vyos", none, "vyos", "*main.vyosPlatform"},
		{"opnsense", has("/etc/openwrt_release"), "opnsense", "*main.opnsensePlatform"},
	}
	for _, c := range cases {
		p := detectPlatformWith(c.override, c.exists, noUci, noNvram, noTomato)
		if p.Name() != c.want {
			t.Errorf("detect(%q) = %s, want %s", c.override, p.Name(), c.want)
		}
		if k := typeName(p); k != c.kind {
			t.Errorf("detect(%q) type = %s, want %s", c.override, k, c.kind)
		}
	}
}

func TestFreebsdCommands(t *testing.T) {
	cases := []struct {
		args []string
		want [][]string
	}{
		{[]string{"addr", "add", "100.99.0.2/32", "dev", "tailcoop0"}, [][]string{{"ifconfig", "tailcoop0", "inet", "100.99.0.2/32"}}},
		{[]string{"link", "set", "tailcoop0", "up", "mtu", "1280"}, [][]string{{"ifconfig", "tailcoop0", "mtu", "1280", "up"}}},
		{[]string{"route", "replace", "0.0.0.0/1", "dev", "tailcoop0"}, [][]string{
			{"route", "-n", "-4", "del", "-net", "0.0.0.0/1"}, {"route", "-n", "-4", "add", "-net", "0.0.0.0/1", "-iface", "tailcoop0"}}},
		{[]string{"route", "replace", "::/1", "dev", "tailcoop0", "metric", "1"}, [][]string{
			{"route", "-n", "-6", "del", "-net", "::/1"}, {"route", "-n", "-6", "add", "-net", "::/1", "-iface", "tailcoop0"}}},
		{[]string{"route", "replace", "10.0.0.0/8", "via", "10.0.2.2", "dev", "em1"}, [][]string{
			{"route", "-n", "-4", "del", "-net", "10.0.0.0/8"}, {"route", "-n", "-4", "add", "-net", "10.0.0.0/8", "10.0.2.2"}}},
		{[]string{"route", "replace", "192.168.1.2/32", "dev", "em0"}, [][]string{
			{"route", "-n", "-4", "del", "-net", "192.168.1.2/32"}, {"route", "-n", "-4", "add", "-net", "192.168.1.2/32", "-iface", "em0"}}},
		{[]string{"route", "del", "128.0.0.0/1", "dev", "tailcoop0"}, [][]string{{"route", "-n", "-4", "del", "-net", "128.0.0.0/1"}}},
		{[]string{"route", "del", "fd00::1/128"}, [][]string{{"route", "-n", "-6", "del", "-net", "fd00::1/128"}}},
	}
	for _, c := range cases {
		got := freebsdCommands(c.args)
		if len(got) != len(c.want) {
			t.Fatalf("freebsdCommands(%q) = %v, want %d commands", c.args, got, len(c.want))
		}
		for i := range got {
			if strings.Join(got[i].argv, " ") != strings.Join(c.want[i], " ") {
				t.Errorf("freebsdCommands(%q)[%d] = %q, want %q", c.args, i, got[i].argv, c.want[i])
			}
			if got[i].ignore != strings.Contains(strings.Join(c.want[i], " "), " del ") {
				t.Errorf("freebsdCommands(%q)[%d] ignore=%v", c.args, i, got[i].ignore)
			}
		}
	}
	// the leading delete of a replace ignores its result; the add does not
	if !freebsdCommands([]string{"route", "replace", "0.0.0.0/1", "dev", "tailcoop0"})[0].ignore {
		t.Error("replace's del must ignore errors")
	}
	if unsupported := freebsdCommands([]string{"neigh"})[0].argv[0]; unsupported != "false" {
		t.Errorf("unsupported command should fail explicitly, got %q", unsupported)
	}
}

func TestParseRouteGetFreeBSD(t *testing.T) {
	via := "   route to: 1.1.1.1\ndestination: default\n       mask: default\n    gateway: 10.0.2.2\n        fib: 0\n  interface: em1\n"
	if g := parseRouteGetFreeBSD(via); g.via != "10.0.2.2" || g.dev != "em1" {
		t.Errorf("gateway route = %+v", g)
	}
	onlink := "   route to: 192.168.1.2\ndestination: 192.168.1.0\n       mask: 255.255.255.0\n        fib: 0\n  interface: em0\n      flags: <UP,DONE,PINNED>\n"
	if g := parseRouteGetFreeBSD(onlink); g.via != "" || g.dev != "em0" {
		t.Errorf("on-link route = %+v", g)
	}
	if g := parseRouteGetFreeBSD("route: writing to routing socket: not in table\n"); g.dev != "" {
		t.Errorf("no route = %+v", g)
	}
}

func TestRenderersVyosOpnsense(t *testing.T) {
	if got := renderForwardZones([]string{"100.99.0.1", " 100.99.0.2 "}); got != "+.=100.99.0.1,100.99.0.2\n" && !strings.HasSuffix(got, "+.=100.99.0.1,100.99.0.2\n") {
		t.Errorf("renderForwardZones = %q", got)
	}
	u := renderUnboundForward([]string{"100.99.0.1"})
	if !strings.Contains(u, "forward-zone:\n    name: \".\"\n    forward-addr: 100.99.0.1\n") {
		t.Errorf("renderUnboundForward = %q", u)
	}
	if !strings.Contains(opnPluginContent, `registerAnchor("tailcoop", "fw", 0, "head", true)`) || !strings.Contains(opnPluginContent, beginMarker) {
		t.Errorf("plugin .inc must register the quick fw anchor and carry the marker: %q", opnPluginContent)
	}
	if !strings.Contains(rcdInitContent("/x"), "rcvar=tailcoop_enable") || !strings.Contains(rcdInitContent("/x"), "# PROVIDE: tailcoop") {
		t.Error("rc.d script must be a real rc.subr service")
	}
	vy, op := layoutFor("vyos"), layoutFor("opnsense")
	if vy.root != "/config" || vy.hook.path != "/config/scripts/vyos-postconfig-bootup.script" || !vy.syncAfter || vy.standaloneHook {
		t.Errorf("vyos layout = %+v", vy)
	}
	if op.root != "/usr/local" || op.hook.path != opnRCD || !op.standaloneHook || op.rcVar != "tailcoop_enable" {
		t.Errorf("opnsense layout = %+v", op)
	}
	if v := newVyosPlatform(); v.Name() != "vyos" || v.DaemonStartHint() == "" {
		t.Errorf("vyos platform name/hint: %q %q", v.Name(), v.DaemonStartHint())
	}
	var _ platform = &opnsensePlatform{}
	var _ platform = newVyosPlatform()
}
