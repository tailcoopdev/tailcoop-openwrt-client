// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"fmt"
	"os"
)

// platform is detected at init (platform.go): one binary for OpenWrt / Merlin / DD-WRT / Linux.

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		os.Exit(runCLI([]string{"status"}))
	}
	switch args[0] {
	case "tunneld":
		if err := runDaemon(); err != nil {
			fmt.Fprintln(os.Stderr, "tailcoop tunneld:", err)
			os.Exit(1)
		}
	case "cleanup":
		// procd stop_service hook: the daemon itself tears down on SIGTERM, so only clean
		// leftovers (split routes / dnsmasq include) when it is already gone. Judged by ping,
		// not status: status waits for the daemon lock, which a connect attempt holds for 20 s+
		// per fetch, and a live daemon taken for a dead one had its half-built tunnel torn down.
		if daemonAlive() {
			return
		}
		teardownNetwork(nil, false) // also restores the router's DNS
	case "rpc":
		os.Exit(runRPC(args[1:]))
	case "install":
		// ASUSWrt-Merlin / DD-WRT: install the daemon + boot hook into /jffs (see web.go/install.go).
		os.Exit(runInstall(args[1:]))
	default:
		os.Exit(runCLI(args))
	}
}
