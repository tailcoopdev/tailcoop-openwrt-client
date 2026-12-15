// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"os"
	"strings"
	"testing"
)

// startTunnel must set the tunnel's network up (address, routes, DNS override) BEFORE it makes
// the tunnel current. The call was lost in a refactoring once: the tunnel then showed
// "connected" for a whole maintain interval with no address, no routes and the WAN resolver
// still in charge - traffic left the tunnel while the status said it was up - and only the Merlin
// end-to-end run caught it. The unit tests stub the network hooks, so the order is asserted on
// the source.
func TestStartTunnelConfiguresNetworkBeforeGoingCurrent(t *testing.T) {
	src, err := os.ReadFile("daemon.go")
	if err != nil {
		t.Fatal(err)
	}
	_, body, ok := strings.Cut(string(src), "func startTunnel(")
	if !ok {
		t.Fatal("startTunnel not found")
	}
	body, _, ok = strings.Cut(body, "\nfunc ") // up to the next top-level function
	if !ok {
		t.Fatal("end of startTunnel not found")
	}
	at := func(needle string) int {
		i := strings.Index(body, needle)
		if i < 0 {
			t.Fatalf("startTunnel lost %q", needle)
		}
		return i
	}
	routes := at("t.routeIPs = append(")
	configure := at("configureNetworkFn(cfg, g)")
	current := at("\n\tcur = t\n")
	if !(routes < configure && configure < current) {
		t.Fatalf("startTunnel must configure the network between noting the routes (offset %d) and going current (offset %d); configureNetworkFn is at %d", routes, current, configure)
	}
}
