// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// FreeBSD network plumbing for the OPNsense build (GOOS=freebsd): the shared tunnel code in
// netopenwrt.go speaks "ip" (iproute2). FreeBSD has no iproute2 — ifconfig(8) and route(8)
// take its place. ipCmd() translates the same argument lists here so the routing logic
// (split routes, endpoint pins, DNS /32s, teardown) stays one implementation for every
// platform. Verified on a real OPNsense 26.7 (FreeBSD 15.1) in QEMU:
//
//	route add -net 0.0.0.0/1 -iface tailcoop0     link route through the TUN
//	route add -host 1.2.3.4 -iface em0            on-link endpoint pin
//	route add -net 10.0.0.0/8 10.0.2.2            excluded LAN net via the physical gateway
//	route -6 add -net ::/1 -iface tailcoop0       v6 blackhole; the -6 is needed on del too
//	route -n get 1.1.1.1                          "gateway:" line only when there is one

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// fcmd is one translated command; ignore says a failure is expected and harmless.
type fcmd struct {
	argv   []string
	ignore bool
}

// ipCmdFreeBSD translates an iproute2 argument list (see netopenwrt.go call sites) into
// ifconfig/route invocations. "replace" becomes del+add (route has no replace); the
// leading delete of a replace and plain deletes ignore their result, like the Linux callers.
func ipCmdFreeBSD(args []string) error {
	for _, cmd := range freebsdCommands(args) {
		out, err := exec.Command(cmd.argv[0], cmd.argv[1:]...).CombinedOutput()
		if err != nil && !cmd.ignore {
			return fmt.Errorf("%s: %w: %s", strings.Join(cmd.argv, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// freebsdCommands is the pure translation (unit-tested on every GOOS).
func freebsdCommands(args []string) []fcmd {
	unsupported := func() []fcmd {
		return []fcmd{{argv: []string{"false", "tailcoop: unsupported on freebsd: " + strings.Join(args, " ")}}}
	}
	if len(args) < 3 {
		return unsupported()
	}
	switch args[0] {
	case "addr": // addr add <a/p> dev <ifc>
		if args[1] == "add" && len(args) == 5 && args[3] == "dev" {
			return []fcmd{{argv: []string{"ifconfig", args[4], "inet", args[2]}}}
		}
	case "link": // link set <ifc> up mtu <n>
		if args[1] == "set" && len(args) == 6 && args[3] == "up" && args[4] == "mtu" {
			return []fcmd{{argv: []string{"ifconfig", args[2], "mtu", args[5], "up"}}}
		}
	case "route": // route replace|del <dst> [via <gw>] [dev <dev>] [metric <n>]
		return freebsdRoute(args[1], args[2], args[3:])
	}
	return unsupported()
}

// freebsdRoute renders `route replace|del <dst> <opts>`; options come in key/value pairs
// (via <gw>, dev <dev>, metric <n> — the metric has no FreeBSD counterpart and is dropped).
func freebsdRoute(verb, dst string, opts []string) []fcmd {
	var via, dev string
	for i := 0; i+1 < len(opts); i += 2 {
		switch opts[i] {
		case "via":
			via = opts[i+1]
		case "dev":
			dev = opts[i+1]
		}
	}
	family, spec := "-4", "-host"
	if strings.Contains(dst, ":") {
		family, spec = "-6", "-net"
	}
	if strings.Contains(dst, "/") {
		spec = "-net"
	}
	del := fcmd{argv: []string{"route", "-n", family, "del", spec, dst}, ignore: true}
	var add fcmd
	if via != "" {
		add = fcmd{argv: []string{"route", "-n", family, "add", spec, dst, via}}
	} else {
		add = fcmd{argv: []string{"route", "-n", family, "add", spec, dst, "-iface", dev}}
	}
	switch verb {
	case "replace":
		return []fcmd{del, add}
	case "del":
		return []fcmd{del}
	}
	return []fcmd{{argv: []string{"false", "tailcoop: unsupported route verb " + verb}}}
}

// parseRouteGetFreeBSD parses `route -n get <ip>`: key: value lines; "gateway" is present
// only for routes through a next hop (link routes have none).
func parseRouteGetFreeBSD(out string) gw {
	var via, dev string
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		switch k, v = strings.TrimSpace(k), strings.TrimSpace(v); k {
		case "gateway":
			if !strings.HasPrefix(v, "link#") {
				via = v
			}
		case "interface":
			dev = v
		}
	}
	if dev == "" {
		return gw{}
	}
	return gw{via: via, dev: dev}
}

// routeGetText runs the OS's "how does the kernel reach this IP" command and returns its text.
func routeGetText(ip string) (string, error) {
	if runtime.GOOS == "freebsd" {
		out, err := exec.Command("route", "-n", "get", ip).CombinedOutput()
		return string(out), err
	}
	out, err := exec.Command("ip", "-4", "route", "get", ip).CombinedOutput()
	return string(out), err
}

// parseRouteGetAny parses the output of routeGetText for the running OS.
func parseRouteGetAny(out string) gw {
	if runtime.GOOS == "freebsd" {
		return parseRouteGetFreeBSD(out)
	}
	return parseRouteGet(out)
}

func isFreeBSD() bool { return runtime.GOOS == "freebsd" }
