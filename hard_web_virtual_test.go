// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"net"
	"testing"
)

// An access point / side router: the default route runs over the LAN bridge, and once another
// VPN, a container bridge or the host's sharing bridge shows up with a private address, that must
// not turn the LAN into "the WAN side".
func TestVirtualInterfacesAreNeitherLANNorWAN(t *testing.T) {
	ifs := []net.Interface{
		{Name: "br-lan", Flags: net.FlagUp},
		{Name: ifaceName, Flags: net.FlagUp},
		{Name: "utun5", Flags: net.FlagUp},
		{Name: "bridge100", Flags: net.FlagUp},
		{Name: "docker0", Flags: net.FlagUp},
		{Name: "wg1", Flags: net.FlagUp},
	}
	addrs := func(*net.Interface) ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP("192.168.1.1"), Mask: net.CIDRMask(24, 32)}}, nil
	}
	hosts := ifaceHostsOf(func() ([]net.Interface, error) { return ifs, nil }, addrs)
	if len(hosts) != 1 || hosts[0].iface != "br-lan" {
		t.Fatalf("hosts = %+v, want only br-lan", hosts)
	}
	// With no LAN apart from the WAN side, the peer address decides (as before): a connection
	// that arrived on the LAN bridge - the default-route device here - is still allowed.
	if !lanSide(net.ParseIP("192.168.1.1"), hosts, []string{"br-lan"}) {
		t.Fatal("access-point mode: a connection on the LAN bridge was refused")
	}
}
