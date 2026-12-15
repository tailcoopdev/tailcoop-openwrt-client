// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// Uninstall lifecycle (hard_net_lifecycle.go): what `tailcoop install --uninstall` does, in the
// order that keeps the box working - daemon stopped, tunnel / routes / DNS override gone, then
// the firewall zone, then the files - and the OpenWrt variant (the package manager owns the files
// there). The package's prerm (tailcoop/files/tailcoop.prerm) mirrors the first half in shell,
// because opkg/apk run the postrm after the binary is already gone.

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// stopDaemonAndTeardown stops the daemon and makes sure the tunnel, its routes and the DNS
// override are gone before anything is deleted: `down` asks a running daemon (its own teardown
// restores DNS), the stop lets it tear down on SIGTERM (on OpenWrt through the init script: a
// plain kill would be respawned by procd), and the explicit teardown only runs when no daemon
// answers any more - for what a crashed one left behind (a no-op when nothing is).
func stopDaemonAndTeardown() {
	_, _ = callCtl(ctlReq{Op: opDown}, 10*time.Second)
	if plat.Name() == "openwrt" {
		if err := serviceAction("tailcoop", "stop"); err != nil {
			logf("uninstall: %v", err)
		}
	}
	stopDaemonByPid()
	if _, err := callCtl(ctlReq{Op: opStatus}, time.Second); err != nil {
		teardownNetworkFn(nil, false)
	}
}

// openwrtUninstall is `tailcoop install --uninstall` on OpenWrt: opkg/apk own the package files
// (opkg remove / apk del take them), so this undoes what the daemon set up on the box and
// removes the runtime leftovers. /etc/tailcoop is kept (login state, device key, the dnsmasq
// upstream backup while connected) so a reinstall finds the user signed in; delete it by hand
// to wipe the router. Also usable by hand after a development deployment.
func openwrtUninstall() error {
	stopDaemonAndTeardown()
	var first error
	warn := func(err error) {
		if err == nil {
			return
		}
		if first == nil {
			first = err
		}
		fmt.Fprintln(os.Stderr, "警告：", err)
	}
	warn(firewallRemove())
	// Autostart: rc.common's disable drops the /etc/rc.d/S*tailcoop and K*tailcoop links; the
	// glob catches what is left (the init script is already gone in the package's postrm).
	if err := serviceAction("tailcoop", "disable"); err != nil {
		logf("uninstall: %v", err)
	}
	if links, _ := filepath.Glob("/etc/rc.d/[SK]*tailcoop"); len(links) > 0 {
		for _, l := range links {
			warn(os.Remove(l))
		}
	}
	warn(os.RemoveAll("/var/run/tailcoop"))
	for _, p := range []string{filepath.Join(os.TempDir(), "tailcoop-daemon.log"), routeRecordFile()} {
		_ = os.Remove(p)
	}
	// A daemon that died without its teardown leaves the include behind (DNSRestore normally
	// removed it): drop it and restart dnsmasq so the box resolves through its own upstreams.
	if removeDNSInclude() {
		warn(restartService("dnsmasq"))
	}
	return first
}
