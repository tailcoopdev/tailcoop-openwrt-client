// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// Linux router integration for ASUSWrt-Merlin / DD-WRT / generic Linux boxes (no uci, no
// procd, no LuCI):
//
//	routes   identical to OpenWrt (configureNetwork / teardownNetwork are shared).
//	DNS      dnsmasq reads its upstream servers from one resolver file, discovered from the
//	         running dnsmasq's config: `resolv-file=` (Merlin 386 and older, DD-WRT:
//	         /tmp/resolv.dnsmasq) or `servers-file=` (ASUSWrt/Merlin 388: /tmp/resolv.dnsmasq).
//	         The file is backed up once, replaced with the tunnel resolvers and dnsmasq is
//	         HUP'ed (SIGHUP re-reads it). Disconnect restores the original. Firmware
//	         regenerates that file on WAN events, so the maintain loop re-applies it
//	         (Reassert) while connected.
//	NAT      iptables rules (-I …, checked with -C so re-adding is idempotent):
//	         MASQUERADE out of tailcoop0 + FORWARD accept both ways. A firewall restart
//	         flushes them → re-asserted on every maintain tick while connected.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type linuxPlatform struct {
	flavor string // merlin | ddwrt | linux
	// resolvOverride pins the dnsmasq resolv-file (tests); empty = discover.
	resolvOverride string
}

func (p *linuxPlatform) Name() string { return p.flavor }

// StateDir lives in the firmware's persistent user partition (/jffs on Merlin/DD-WRT,
// /etc/storage on Padavan); /etc is volatile on those firmwares. Other boxes keep
// /etc/tailcoop. Mirrors layoutFor() in install.go.
func (p *linuxPlatform) StateDir() string {
	if l := layoutFor(p.flavor); l.root != "/etc" {
		if st, err := os.Stat(l.root); err == nil && st.IsDir() {
			return filepath.Join(l.root, "tailcoop")
		}
	}
	return "/etc/tailcoop"
}

const resolvAbsentMarker = "# tailcoop: the resolver file did not exist before connecting\n"

// resolverFile is where the running dnsmasq takes its upstream servers from, and the syntax
// that file is read in:
//
//	servers-file  dnsmasq >= 2.90 names the directive servers-file and reads the file as
//	              dnsmasq config: `server=<ip>` lines (ASUSWrt/Merlin 388: /tmp/resolv.dnsmasq).
//	              A `nameserver` line is a config error there - measured on an RT-AX58U with
//	              dnsmasq 2.91: "config error is REFUSED (EDE: not ready)", no upstream at all.
//	resolv-file   the classic directive: resolv.conf syntax, `nameserver <ip>` (Merlin 386,
//	              DD-WRT, Padavan, Tomato).
//
// Discovered from the config of the running dnsmasq (its -C file, else /etc/dnsmasq.conf);
// TAILCOOP_RESOLV_FILE / resolvOverride pin the path (unusual setups).
type resolverFile struct {
	path        string
	serversFile bool
}

func (p *linuxPlatform) resolverFile() resolverFile {
	file, serversFile := resolvFileFromConf(p.dnsmasqConf())
	pinned := p.resolvOverride
	if pinned == "" {
		pinned = os.Getenv("TAILCOOP_RESOLV_FILE")
	}
	switch {
	case pinned != "":
		if file == pinned {
			return resolverFile{path: pinned, serversFile: serversFile} // pinned to the file the config names
		}
		return resolverFile{path: pinned, serversFile: false}
	case file != "":
		return resolverFile{path: file, serversFile: serversFile}
	}
	return resolverFile{path: p.firmwareResolvFile(), serversFile: false}
}

func (p *linuxPlatform) dnsmasqResolvFile() string { return p.resolverFile().path }

// dnsmasqConf is the config file of the running dnsmasq: its -C argument, else its default.
func (p *linuxPlatform) dnsmasqConf() string {
	if out, err := exec.Command("ps", "w").Output(); err == nil {
		if conf := dnsmasqConfFromPS(string(out)); conf != "" {
			return conf
		}
	}
	return "/etc/dnsmasq.conf"
}

// firmwareResolvFile is the resolver file of each firmware when its dnsmasq names none (the
// running daemon's config always wins over this table).
func (p *linuxPlatform) firmwareResolvFile() string {
	switch p.flavor {
	case "merlin":
		return "/etc/resolv.dnsmasq" // Merlin 386 and older
	case "ddwrt":
		return "/tmp/resolv.dnsmasq"
	case "padavan":
		return "/etc/resolv.conf" // Padavan's dnsmasq.conf points resolv-file here
	case "tomato":
		return "/etc/resolv.conf" // Tomato's dnsmasq default; TAILCOOP_RESOLV_FILE if the build differs
	}
	return "/etc/resolv.conf"
}

// dnsmasqConfFromPS extracts the -C / --conf-file argument of the dnsmasq process from
// `ps w` output ("" when not given).
func dnsmasqConfFromPS(psOut string) string {
	for _, line := range strings.Split(psOut, "\n") {
		if !strings.Contains(line, "dnsmasq") || strings.Contains(line, "tailcoop") {
			continue
		}
		f := strings.Fields(line)
		for i := 0; i < len(f); i++ {
			if v, ok := strings.CutPrefix(f[i], "--conf-file="); ok {
				return v
			}
			if (f[i] == "-C" || f[i] == "--conf-file") && i+1 < len(f) {
				return f[i+1]
			}
		}
	}
	return ""
}

// resolvFileFromConf reads the resolver file out of a dnsmasq config: `resolv-file=` (read in
// resolv.conf syntax) or `servers-file=` - the name ASUSWrt 388 gives the directive, which is
// what an RT-AX58U on Merlin 388.11 really reads (/tmp/resolv.dnsmasq). Reading only
// `resolv-file=` put the override into a file dnsmasq never reads, so lookups quietly kept
// going to the WAN resolvers while the tunnel was up. When both appear, the last one wins,
// as in dnsmasq. The bool says whether the file is a servers-file.
func resolvFileFromConf(path string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	found, servers := "", false
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		for _, key := range []string{"resolv-file=", "servers-file="} {
			if v, ok := strings.CutPrefix(line, key); ok {
				if v = strings.Trim(v, `"'`); strings.HasPrefix(v, "/") {
					found, servers = v, key == "servers-file="
				}
			}
		}
	}
	return found, servers
}

// renderResolverFile builds the file that makes the tunnel resolvers the only upstream, in
// the syntax dnsmasq reads that file in (see resolverFile). Entries that are not literal IP
// addresses are dropped (validateDNS): a newline in one would inject a dnsmasq config line.
func renderResolverFile(dns []string, serversFile bool) string {
	var sb strings.Builder
	sb.WriteString("# generated by tailcoop tunneld: resolve via the tunnel only (restored on disconnect)\n")
	for _, d := range validateDNS(dns) {
		if serversFile {
			fmt.Fprintf(&sb, "server=%s\n", strings.TrimSpace(d))
		} else {
			fmt.Fprintf(&sb, "nameserver %s\n", strings.TrimSpace(d))
		}
	}
	return sb.String()
}

func renderResolvFile(dns []string) string { return renderResolverFile(dns, false) }

func (p *linuxPlatform) DNSApply(dns []string) error {
	if len(dns) == 0 || p.dnsManual() {
		return nil
	}
	rf := p.resolverFile()
	want := renderResolverFile(dns, rf.serversFile)
	orig := rf.path + ".tailcoop.orig"
	if _, err := os.Stat(orig); err != nil {
		// first apply: remember what the firmware had (or that there was nothing)
		if b, err := os.ReadFile(rf.path); err == nil {
			_ = os.WriteFile(orig, b, 0o644)
		} else {
			_ = os.WriteFile(orig, []byte(resolvAbsentMarker), 0o644)
		}
	} else if b, err := os.ReadFile(rf.path); err == nil && string(b) == want {
		return nil // already in effect (WAN has not regenerated it since)
	}
	if err := os.WriteFile(rf.path, []byte(want), 0o644); err != nil {
		return err
	}
	return hupDnsmasq()
}

func (p *linuxPlatform) DNSRestore() {
	if p.dnsManual() {
		return
	}
	rf := p.dnsmasqResolvFile()
	orig := rf + ".tailcoop.orig"
	b, err := os.ReadFile(orig)
	if err != nil {
		return
	}
	_ = os.Remove(orig)
	if string(b) == resolvAbsentMarker {
		_ = os.Remove(rf)
	} else if err := os.WriteFile(rf, b, 0o644); err != nil {
		logf("dns restore: %s: %v", rf, err)
		return
	}
	_ = hupDnsmasq()
	logf("dns restored: %s back to the firmware resolvers", rf)
}

// hupDnsmasq makes dnsmasq re-read its resolv-file (SIGHUP). Only the resolver file is
// re-read on HUP, which is exactly what this backend changes. Swappable in tests.
var hupDnsmasq = func() error {
	if _, err := exec.Command("killall", "-HUP", "dnsmasq").CombinedOutput(); err != nil {
		out, err2 := exec.Command("pkill", "-HUP", "-x", "dnsmasq").CombinedOutput()
		if err2 != nil {
			return fmt.Errorf("dnsmasq HUP: %v / %v: %s", err, err2, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// firewallRules are the iptables rules that let LAN clients use the tunnel (masquerade,
// because the exit's cryptokey routing drops RFC1918 sources) and its replies come back.
var firewallRules = []struct{ table, chain, rule string }{
	{"nat", "POSTROUTING", "-o tailcoop0 -j MASQUERADE"},
	{"filter", "FORWARD", "-o tailcoop0 -j ACCEPT"},
	{"filter", "FORWARD", "-i tailcoop0 -j ACCEPT"},
}

func iptablesBin() string {
	if _, err := exec.LookPath("iptables"); err == nil {
		return "iptables"
	}
	return ""
}

func (p *linuxPlatform) EnsureFirewall() {
	ipt := iptablesBin()
	if ipt == "" {
		logf("firewall: iptables not found, LAN forwarding not configured")
		return
	}
	for _, r := range firewallRules {
		args := append([]string{"-t", r.table, "-C", r.chain}, strings.Fields(r.rule)...)
		if err := exec.Command(ipt, args...).Run(); err == nil {
			continue // present
		}
		args = append([]string{"-t", r.table, "-I", r.chain, "1"}, strings.Fields(r.rule)...)
		if out, err := exec.Command(ipt, args...).CombinedOutput(); err != nil {
			logf("firewall: iptables -t %s -I %s: %v: %s", r.table, r.chain, err, strings.TrimSpace(string(out)))
			return
		}
	}
	logf("firewall: masquerade + forwarding for %s ensured", ifaceName)
}

// ---- TUN ------------------------------------------------------------------------------

// tunDevicePath: Linux exposes /dev/net/tun, FreeBSD the cloning node /dev/tun.
func tunDevicePath() string {
	if isFreeBSD() {
		return "/dev/tun"
	}
	return "/dev/net/tun"
}

// tunReady reports whether the TUN device node exists as a character device.
func tunReady() bool {
	fi, err := os.Stat(tunDevicePath())
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func tunMissingError(hint string) error {
	return biErrf("%s 不存在（需要 TUN 支持：%s）", "%s does not exist (TUN support is needed: %s)", tunDevicePath(), sided{zh: hint, en: tunHintEn(hint)})
}

// tunHintEn is the English of the hints the platforms hand to tunMissingError (they are worded
// once, in Chinese, for the log and the CLI).
func tunHintEn(hint string) string {
	if hint == "OpenWrt 安装 kmod-tun" {
		return "on OpenWrt install kmod-tun"
	}
	return hint
}

// tunModuleCandidates lists where vendor firmwares keep the tun module: the running kernel's
// tree first (an older tree can remain after a firmware upgrade), then any tree. Only files
// that exist are listed.
func tunModuleCandidates() []string {
	rel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	first := "/lib/modules/" + strings.TrimSpace(string(rel)) + "/kernel/drivers/net/tun.ko"
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	if fileExists(first) {
		add(first)
	}
	for _, pattern := range []string{"/lib/modules/*/kernel/drivers/net/tun.ko", "/lib/modules/*/tun.ko"} {
		m, _ := filepath.Glob(pattern)
		for _, p := range m {
			add(p)
		}
	}
	return out
}

// tunModuleLoaded: the kernel shows a loaded (or built-in) module under /sys/module/<name>.
func tunModuleLoaded() bool { return fileExists("/sys/module/tun") }

// tunProvisionable: a tun module exists on disk, so EnsureTUN can load it on demand.
func tunProvisionable() bool { return tunModuleLoaded() || len(tunModuleCandidates()) > 0 }

// EnsureTUN provisions /dev/net/tun on firmwares that ship the module but do not load it
// until their own VPN features need it - measured on the bench: ASUSWrt-Merlin 388.11 on an
// RT-AX58U keeps /lib/modules/4.1.52/kernel/drivers/net/tun.ko with neither the module nor
// /dev/net present, so a fresh router could not connect at all. Each step is skipped when
// already true: load the module (modprobe, else insmod of the firmware's own tun.ko), then
// create the node (no udev there: char 10:200).
func (p *linuxPlatform) EnsureTUN() error {
	if tunReady() || isFreeBSD() {
		return nil
	}
	var errs []string
	if !tunModuleLoaded() {
		if _, err := exec.LookPath("modprobe"); err == nil {
			if out, err := exec.Command("modprobe", "tun").CombinedOutput(); err != nil {
				errs = append(errs, "modprobe tun: "+firstLine(string(out)))
			}
		}
		if !tunModuleLoaded() {
			for _, ko := range tunModuleCandidates() {
				out, err := exec.Command("insmod", ko).CombinedOutput()
				if err == nil {
					break
				}
				errs = append(errs, "insmod "+ko+": "+firstLine(string(out)))
			}
		}
	}
	if !tunReady() {
		_ = os.MkdirAll("/dev/net", 0o755)
		if out, err := exec.Command("mknod", "-m", "666", tunDevicePath(), "c", "10", "200").CombinedOutput(); err != nil {
			errs = append(errs, "mknod: "+firstLine(string(out)))
		}
	}
	if !tunReady() {
		return biErrf("无法提供 %s：%s", "%s cannot be provided: %s", tunDevicePath(), strings.Join(errs, "; "))
	}
	logf("tun: %s provisioned (module loaded, device node created)", tunDevicePath())
	return nil
}

func firstLine(s string) string {
	if s = strings.TrimSpace(s); s == "" {
		return "no output"
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

// Reassert re-adds the iptables rules (a firewall restart flushes them) and re-applies
// the resolver override if the firmware regenerated dnsmasq's resolver file.
func (p *linuxPlatform) Reassert(dns []string) {
	p.EnsureFirewall()
	if len(dns) > 0 {
		_ = p.DNSApply(dns)
	}
}

func (p *linuxPlatform) FirewallCheck() check {
	if iptablesBin() == "" {
		return check{tr("防火墙 NAT", "Firewall NAT"), false, tr("缺失 iptables：LAN 设备将无法经隧道出网", "iptables is missing: LAN devices cannot leave through the tunnel")}
	}
	out, _ := exec.Command(iptablesBin(), "-t", "nat", "-S", "POSTROUTING").Output()
	ok := strings.Contains(string(out), "-o tailcoop0 -j MASQUERADE") || strings.Contains(string(out), "--out-interface tailcoop0 --jump MASQUERADE")
	return check{tr("防火墙 NAT", "Firewall NAT"), ok, map[bool]string{true: tr("已配置（tailcoop0 masq + 转发）", "Configured (tailcoop0 masq + forwarding)"), false: tr("未配置：首次连接时自动添加", "Not configured: added on first connect")}[ok]}
}

func (p *linuxPlatform) DNSCheck() check {
	if p.dnsManual() {
		return check{"DNS", false, tr("未接管：Keenetic 用自带 DNS 代理（非 dnsmasq）。请在 Web 界面把上网连接的 DNS 服务器指向隧道 DNS，否则局域网设备的域名查询不走隧道", "Not taken over: Keenetic uses its own DNS proxy (not dnsmasq). Point the DNS servers of the Internet connection at the tunnel DNS in the web interface, or the domain lookups of the LAN devices do not go through the tunnel")}
	}
	out, err := exec.Command("pidof", "dnsmasq").Output()
	if err != nil || strings.TrimSpace(string(out)) == "" {
		return check{"dnsmasq", false, tr("未运行：路由器自身 DNS 不会切到隧道", "Not running: the router's own DNS does not switch to the tunnel")}
	}
	return check{"dnsmasq", true, fmt.Sprintf(tr("可用（上游文件 %s，连接后切到隧道 DNS）", "Available (upstream file %s; switches to the tunnel DNS once connected)"), p.dnsmasqResolvFile())}
}

// dnsManual: firmwares whose resolver is not dnsmasq (Keenetic's ndns). The tunnel DNS must be
// set by the admin in the firmware UI; the daemon neither touches nor reports it.
func (p *linuxPlatform) dnsManual() bool { return p.flavor == "keenetic" }

func (p *linuxPlatform) DaemonStartHint() string {
	switch p.flavor {
	case "merlin":
		return tr("/jffs/tailcoop/start.sh（开机由 /jffs/scripts/nat-start 自动执行）", "/jffs/tailcoop/start.sh (started at boot by /jffs/scripts/nat-start)")
	case "ddwrt":
		return tr("/jffs/tailcoop/start.sh（命令 → 启动；或重启路由器）", "/jffs/tailcoop/start.sh (Administration > Commands > Startup; or reboot the router)")
	case "padavan":
		return tr("/etc/storage/tailcoop/start.sh（开机由 started_script.sh 自动执行）", "/etc/storage/tailcoop/start.sh (started at boot by started_script.sh)")
	case "tomato":
		return tr("/jffs/tailcoop/start.sh（开机由 nvram script_init 自动执行：系统管理 → 脚本 → 初始化）", "/jffs/tailcoop/start.sh (started at boot through nvram script_init: Administration > Scripts > Init)")
	case "keenetic":
		return tr("/opt/tailcoop/start.sh（开机由 /opt/etc/init.d/S99tailcoop start 自动执行）", "/opt/tailcoop/start.sh (started at boot by /opt/etc/init.d/S99tailcoop start)")
	}
	return "tailcoop tunneld"
}

// LoginHint names the port the console really listens on: a default port that the firmware
// itself holds makes the daemon move to the next one (koolcenter cfg_server on 7788, measured
// on an RT-AX58U), and the default would send the user to that other service.
func (p *linuxPlatform) LoginHint() string {
	return fmt.Sprintf(tr("尚未登录：打开 Web 界面 http://<路由器 IP>:%d 登录（或 tailcoop login）", "Not signed in: open the web interface http://<router IP>:%d and sign in (or run tailcoop login)"), webReportedPort())
}

func (*linuxPlatform) WebUIDefault() bool { return true }
