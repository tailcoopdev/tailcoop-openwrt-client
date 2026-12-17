// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// Router platform layer: ONE static binary serves several router operating systems.
//
//	openwrt   OpenWrt and its derivatives (ImmortalWrt, iStoreOS, GL.iNet, Xiaomi/OpenWrt
//	          builds …): procd service, uci/fw4 firewall zone, dnsmasq conf-dir includes,
//	          LuCI app for the UI (clients/openwrt/luci-app-tailcoop).
//	merlin    ASUSWrt-Merlin (and koolshare 梅林改版): /jffs hooks, iptables, dnsmasq
//	          resolv-file override. No plugin UI → the daemon's built-in web console.
//	ddwrt     DD-WRT: same mechanism as Merlin, different startup hook / resolv default.
//	tomato    FreshTomato: same mechanism as Merlin, boot hook in nvram script_init.
//	keenetic  Keenetic OS + OPKG (Entware): /opt install + init script, iptables; the DNS
//	          proxy is Keenetic's own (not dnsmasq) → no automatic DNS takeover.
//	padavan   Padavan (老毛子/Hanwa, ASUS-derived): /etc/storage started_script.sh hook,
//	          iptables, dnsmasq resolv-file override; built-in web console.
//	vyos      VyOS (1.5 / rolling): /config/scripts/vyos-postconfig-bootup.script hook, nftables
//	          inside VyOS's own chains, DNS through pdns-recursor's forward-zones (1.4 LTS: dnsmasq).
//	opnsense  OPNsense (FreeBSD): rc.d service, pf anchors registered by a core plugin file,
//	          Unbound custom include. Built with GOOS=freebsd.
//	linux     any other Linux router box (x86 软路由, Debian/OpenWrt-less): same as merlin.
//
// Detection runs once at start (detectPlatform); everything platform specific goes
// through this interface so the daemon/CLI/rpc code stays shared.

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

type platform interface {
	// Name is sent to the server as the platform tag and shown in status output.
	Name() string
	// StateDir is the persistent device-state directory (0700).
	StateDir() string
	// DNSApply points the router's resolver (dnsmasq / pdns-recursor / Unbound) at the tunnel
	// DNS; DNSRestore undoes it.
	DNSApply(dns []string) error
	DNSRestore()
	// EnsureFirewall installs NAT + forwarding so LAN clients can use the tunnel
	// (idempotent; cheap enough to call on every reconnect).
	EnsureFirewall()
	// EnsureTUN makes the TUN device usable before the tunnel device is created. Firmwares
	// that ship the tun module but never load it get it loaded and the device node created;
	// systems that ship it ready only check. Called before every connect.
	EnsureTUN() error
	// Reassert is called by the maintain loop while connected: re-applies whatever the
	// platform may have lost (firewall restarts flush iptables, WAN events regenerate
	// dnsmasq's resolver file). nil dns = nothing to do.
	Reassert(dns []string)
	// Checks for doctor.
	FirewallCheck() check
	DNSCheck() check
	// Hints for the CLI / rpc status.
	DaemonStartHint() string
	LoginHint() string
	// WebUIDefault says whether the built-in web console is started unless configured off.
	WebUIDefault() bool
}

var plat platform = detectPlatform()

// detectPlatform picks the integration layer. TAILCOOP_PLATFORM
// (openwrt|merlin|ddwrt|padavan|tomato|keenetic|vyos|opnsense|linux) overrides detection
// (derivatives the probes do not know, tests).
func detectPlatform() platform {
	return detectPlatformWith(os.Getenv("TAILCOOP_PLATFORM"), fileExists, exec.LookPath, nvramGet, tomatoScriptSlots)
}

// tomatoScriptSlots reports whether nvram carries Tomato's user-script slots
// (script_init / script_wanup …). FreshTomato runs them at boot; Merlin, DD-WRT and
// Padavan have no such variables.
func tomatoScriptSlots() bool {
	if _, err := exec.LookPath("nvram"); err != nil {
		return false
	}
	out, err := nvramCall(false, "show")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		if name, _, ok := strings.Cut(line, "="); ok && (name == "script_init" || name == "script_wanup") {
			return true
		}
	}
	return false
}

// nvramGet reads an nvram variable (ASUS / Tomato / DD-WRT firmwares) verbatim (trimmed);
// "" when nvram is unavailable or the variable is unset. Case folding is the caller's job:
// rc_startup holds a shell script.
func nvramGet(key string) string {
	if _, err := exec.LookPath("nvram"); err != nil {
		return ""
	}
	b, err := nvramCall(false, "get", key)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// nvramLimit bounds every call of nvram. The program runs `nvram show` once at start (it tells
// FreshTomato from Merlin), and on the test router that call got no answer once: the process
// never returned, and neither did any `tailcoop rpc` after it - each holding the software center
// plugin's script lock - until the next reboot. Past the limit nvram is killed and the call
// counts as failed.
var nvramLimit = 5 * time.Second

// nvramCall runs nvram with args and returns its output (stdout, or stdout and stderr together).
// nvram gets a process group of its own: at the limit the whole group is killed, so whatever it
// started goes with it instead of staying behind.
func nvramCall(combined bool, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), nvramLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nvram", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	if combined {
		return cmd.CombinedOutput()
	}
	return cmd.Output()
}

func detectPlatformWith(override string, exists func(string) bool, lookPath func(string) (string, error), nvram func(string) string, tomatoSlots func() bool) platform {
	switch override {
	case "openwrt":
		return &openwrtPlatform{}
	case "ddwrt":
		return &linuxPlatform{flavor: "ddwrt"}
	case "merlin":
		return &linuxPlatform{flavor: "merlin"}
	case "linux":
		return &linuxPlatform{flavor: "linux"}
	case "padavan":
		return &linuxPlatform{flavor: "padavan"}
	case "tomato":
		return &linuxPlatform{flavor: "tomato"}
	case "keenetic":
		return &linuxPlatform{flavor: "keenetic"}
	case "vyos":
		return newVyosPlatform()
	case "opnsense":
		return &opnsensePlatform{}
	}
	// VyOS: the init script that applies the configuration (and runs the post-config hook).
	if exists("/usr/libexec/vyos/init/vyos-router") {
		return newVyosPlatform()
	}
	// OPNsense: FreeBSD-based, its whole userland lives under /usr/local/opnsense, the
	// configuration in /conf/config.xml.
	if exists("/conf/config.xml") && exists("/usr/local/opnsense") {
		return &opnsensePlatform{}
	}
	// OpenWrt and its derivatives: the release file, else uci + /etc/config.
	if exists("/etc/openwrt_release") {
		return &openwrtPlatform{}
	}
	// Keenetic OS: no uci, but the OPKG (Entware) component provides opkg + /opt/etc/init.d.
	if _, err := lookPath("opkg"); err == nil && exists("/opt/etc/init.d") {
		return &linuxPlatform{flavor: "keenetic"}
	}
	// ASUSWrt-Merlin and FreshTomato both carry /jffs: nvram's build/os name tells them apart
	// (nothing / asus → Merlin, tomato → FreshTomato). FreshTomato additionally keeps its user
	// scripts in nvram (script_init / script_wanup …) — the x86_64 Tomato64 build leaves
	// build_name and os_name empty, so the slots are the only tell.
	if exists("/jffs/scripts") || exists("/jffs/scripts.ini") || tomatoSlots() {
		if v := strings.ToLower(nvram("build_name") + " " + nvram("os_name")); strings.Contains(v, "tomato") || tomatoSlots() {
			return &linuxPlatform{flavor: "tomato"}
		}
		if exists("/jffs/scripts") || exists("/jffs/scripts.ini") {
			return &linuxPlatform{flavor: "merlin"}
		}
	}
	// Padavan (ASUS-derived, nvram in /etc/nvram too, but has /etc/storage + started_script.sh).
	if exists("/etc/storage") && exists("/etc/storage/started_script.sh") {
		return &linuxPlatform{flavor: "padavan"}
	}
	if exists("/etc/nvram") || exists("/tmp/.rc_startup") {
		return &linuxPlatform{flavor: "ddwrt"}
	}
	// OpenWrt derivatives without the release file. Tomato64 (FreshTomato x86_64) ships OpenWrt's
	// uci binary too, so the vendor checks above must come first.
	if _, err := lookPath("uci"); err == nil && exists("/etc/config") {
		return &openwrtPlatform{}
	}
	if exists("/jffs") {
		return &linuxPlatform{flavor: "merlin"}
	}
	return &linuxPlatform{flavor: "linux"}
}

// openwrtPlatform implements platform on top of the uci/fw4/dnsmasq-conf-dir helpers in
// netopenwrt.go.
type openwrtPlatform struct {
	zoneOnce   sync.Once
	legacyOnce sync.Once
}

func (*openwrtPlatform) Name() string     { return "openwrt" }
func (*openwrtPlatform) StateDir() string { return "/etc/tailcoop" }

func (*openwrtPlatform) DNSApply(dns []string) error { return dnsApply(dns) }
func (*openwrtPlatform) DNSRestore()                 { dnsRestore() }

// DNSRestoreDetached restores the resolver without waiting for the dnsmasq restart (shutdown
// path under procd).
func (*openwrtPlatform) DNSRestoreDetached() { dnsRestoreDetached() }

var _ fastTeardowner = (*openwrtPlatform)(nil)

// EnsureFirewall declares the zone once per daemon lifetime (uci commit + firewall
// reload are heavy); the zone persists across reconnects.
func (o *openwrtPlatform) EnsureFirewall() {
	o.zoneOnce.Do(func() { go ensureFirewallZone() })
}

// Reassert puts the DNS takeover back when its dnsmasq include was dropped (renamed instance,
// cleaned /tmp, package upgrade); an intact include costs one file read per maintain tick.
func (*openwrtPlatform) Reassert(dns []string) { reassertDNS(dns) }

// EnsureTUN: OpenWrt gets TUN as a package dependency (kmod-tun), nothing to provision here.
func (o *openwrtPlatform) EnsureTUN() error {
	// Before the first tunnel: drop the netifd interface earlier versions bound to tailcoop0
	// (netifd flushes the TUN's address and routes when it takes an interface up).
	o.legacyOnce.Do(dropLegacyNetifdInterface)
	if tunReady() {
		return nil
	}
	return tunMissingError("OpenWrt 安装 kmod-tun")
}

func (p *openwrtPlatform) FirewallCheck() check {
	_, errFW := os.Stat("/etc/config/firewall")
	_, errUCI := exec.LookPath("uci")
	if errFW != nil || errUCI != nil {
		return check{tr("防火墙 NAT 区", "Firewall NAT zone"), false, tr("未安装 firewall / uci：LAN 设备将无法经隧道出网", "firewall / uci are not installed: LAN devices cannot leave through the tunnel")}
	}
	b, _ := exec.Command("uci", "-q", "get", "firewall.tailcoop.name").Output()
	ok := strings.TrimSpace(string(b)) == "tailcoop"
	return check{tr("防火墙 NAT 区", "Firewall NAT zone"), ok, map[bool]string{true: tr("已配置（lan→tailcoop masq）", "Configured (lan to tailcoop masq)"), false: tr("未配置：首次连接时自动创建", "Not configured: created on first connect")}[ok]}
}

func (p *openwrtPlatform) DNSCheck() check {
	_, err := os.Stat("/etc/init.d/dnsmasq")
	return check{"dnsmasq", err == nil, map[bool]string{true: tr("可用（连接后上游切到隧道 DNS）", "Available (after connecting, the upstream switches to the tunnel DNS)"), false: tr("缺失：路由器自身 DNS 不会切到隧道", "Missing: the router's own DNS does not switch to the tunnel")}[err == nil]}
}

func (*openwrtPlatform) DaemonStartHint() string { return "/etc/init.d/tailcoop start" }
func (*openwrtPlatform) LoginHint() string {
	return tr("尚未登录：请先在 LuCI「服务 → TailCoop」登录（或 tailcoop login）", "Not signed in: sign in under LuCI Services > TailCoop first (or run tailcoop login)")
}
func (*openwrtPlatform) WebUIDefault() bool { return false }
