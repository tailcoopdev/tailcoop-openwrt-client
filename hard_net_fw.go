// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// Firewall zone teardown at uninstall and the OpenWrt-only doctor checks (hard_net_fw.go).

import (
	"fmt"
	"os/exec"
	"strings"
)

// firewallZone is the uci firewall section name ensureFirewallZone declares (a zone named
// tailcoop plus the forwarding tailcoop_lan); nothing else in /etc/config/firewall is ever ours.
const firewallZone = "tailcoop"

// firewallRemove deletes the firewall zone and the forwardings tailcoop created in uci, commits
// and reloads fw4. Only sections that are tailcoop's by name go: the zone when it really is a
// zone named tailcoop, the forwarding tailcoop_lan, and any other forwarding that still points
// at the zone (unusable without it). Whatever else the admin wrote in /etc/config/firewall stays.
// It is the uninstall hook (install.go) and what `tailcoop install --uninstall` runs on OpenWrt;
// the package's postrm repeats it in shell, after the binary is gone.
func firewallRemove() error {
	if !uciOps.available() {
		return fmt.Errorf("uci not found: firewall.%s left in place", firewallZone)
	}
	zoneIsOurs := uciOps.sectionType("firewall", firewallZone) == "zone" && uciOps.get("firewall."+firewallZone+".name") == firewallZone
	sections := firewallSectionsToRemove(uciOps.export("firewall"), zoneIsOurs)
	if len(sections) == 0 {
		return nil
	}
	var sb strings.Builder
	for _, s := range sections {
		fmt.Fprintf(&sb, "delete firewall.%s\n", s)
	}
	sb.WriteString("commit firewall\n")
	if err := uciOps.batch(sb.String()); err != nil {
		return fmt.Errorf("firewall: uci batch: %w", err)
	}
	// `uci batch` never reports a failed command: read back.
	if zoneIsOurs && uciOps.sectionType("firewall", firewallZone) != "" {
		return fmt.Errorf("firewall: firewall.%s survived the delete", firewallZone)
	}
	if err := reloadService("firewall"); err != nil {
		return fmt.Errorf("firewall: committed, but the reload failed: %w", err)
	}
	logf("firewall: removed uci sections %s and reloaded fw4", strings.Join(sections, ", "))
	return nil
}

// uciSectionType returns the type of uci <config>.<section> ("" when it does not exist):
// `uci show firewall.tailcoop` starts with "firewall.tailcoop=zone".
func uciSectionType(config, section string) string {
	out, err := exec.Command("uci", "-q", "show", config+"."+section).Output()
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(string(out), "\n")
	_, typ, ok := strings.Cut(strings.TrimSpace(first), "=")
	if !ok {
		return ""
	}
	return strings.TrimSpace(typ)
}

// firewallSectionsToRemove lists the uci firewall sections to delete: the zone (when it is
// tailcoop's), the forwarding tailcoop_lan, and - only when the zone goes - every other
// forwarding that points at it (unusable without it). A zone named tailcoop that is not ours
// (another section with that name) keeps its forwardings.
func firewallSectionsToRemove(export string, zoneIsOurs bool) []string {
	var out []string
	if zoneIsOurs {
		out = append(out, firewallZone)
	}
	section, secType, src, dest := "", "", "", ""
	flush := func() {
		ours := section == firewallZone+"_lan" || (zoneIsOurs && (src == firewallZone || dest == firewallZone))
		if secType == "forwarding" && section != "" && ours {
			out = append(out, section)
		}
		section, secType, src, dest = "", "", "", ""
	}
	for _, line := range strings.Split(export, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "config "):
			flush()
			f := strings.Fields(line)
			if len(f) >= 3 {
				secType, section = f[1], strings.Trim(f[2], `'"`)
			} else if len(f) == 2 {
				secType = f[1]
			}
		case secType != "forwarding":
		case strings.HasPrefix(line, "option src "):
			src = uciValue(line, "option src ")
		case strings.HasPrefix(line, "option dest "):
			dest = uciValue(line, "option dest ")
		}
	}
	flush()
	return out
}

// FirewallRemove is the uninstall hook install.go looks for (optional per platform).
func (*openwrtPlatform) FirewallRemove() error { return firewallRemove() }

// ---- doctor ----------------------------------------------------------------------------------

// ExtraDoctorChecks returns the checks that only exist on the running platform (nil when there
// are none). doctorChecks (rpc.go) appends them to its own list; on OpenWrt that is the flow
// offloading hint. Exported so rpc.go can call it without knowing the platform type.
func ExtraDoctorChecks() []check {
	o, ok := plat.(*openwrtPlatform)
	if !ok {
		return nil
	}
	return o.extraChecks()
}

func (*openwrtPlatform) extraChecks() []check {
	if _, err := exec.LookPath("uci"); err != nil {
		return nil
	}
	return []check{*flowOffloadCheck(
		uciOps.get("firewall.@defaults[0].flow_offloading"),
		uciOps.get("firewall.@defaults[0].flow_offloading_hw"),
	)}
}

// flowOffloadCheck reports firewall flow offloading in uci (firewall.@defaults[0]): fastpath
// offload - software or hardware - forwards an established flow without consulting the routing
// table again, so connections that predate the tunnel keep leaving through the WAN while the
// status says connected. Hardware offloading is the case seen on the MT7621 (R3P). ok is false
// whenever either is on; the detail says which.
func flowOffloadCheck(software, hardware string) *check {
	name := tr("流量卸载", "Flow offloading")
	switch {
	case uciOn(hardware):
		return &check{name, false, tr("硬件卸载已开启（firewall.@defaults[0].flow_offloading_hw）：已建立的连接会绕过隧道直接转发，建议关闭",
			"Hardware offloading is on (firewall.@defaults[0].flow_offloading_hw): established connections bypass the tunnel; turn it off")}
	case uciOn(software):
		return &check{name, false, tr("软件卸载已开启（firewall.@defaults[0].flow_offloading）：已建立的连接会绕过隧道直接转发，建议关闭",
			"Software offloading is on (firewall.@defaults[0].flow_offloading): established connections bypass the tunnel; turn it off")}
	}
	return &check{name, true, tr("未开启", "Off")}
}
