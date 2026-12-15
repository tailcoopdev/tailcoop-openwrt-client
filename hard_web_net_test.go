// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// addrOf is what Interface.Addrs reports for an interface address: the interface's own IP with
// the network's mask (ParseCIDR alone gives the network address).
func addrOf(cidr string) net.Addr {
	ip, n, _ := net.ParseCIDR(cidr)
	return &net.IPNet{IP: ip, Mask: n.Mask}
}

func TestParseDefaultRoutes(t *testing.T) {
	for out, want := range map[string][]string{
		"default via 192.168.1.1 dev wan proto static \n":                                {"wan"},
		"default via 192.168.1.1 dev wan proto static\ndefault via 10.0.0.1 dev wanb \n": {"wan", "wanb"},
		"default via 192.168.1.1 dev wan\ndefault via 192.168.1.1 dev wan metric 20\n":   {"wan"},
		"default dev pppoe-wan\n":                  {"pppoe-wan"},
		"192.168.1.0/24 dev br-lan proto kernel\n": nil,
		"": nil,
	} {
		got := parseDefaultRoutes(out)
		if len(got) != len(want) {
			t.Fatalf("parseDefaultRoutes(%q) = %q, want %q", out, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("parseDefaultRoutes(%q) = %q, want %q", out, got, want)
			}
		}
	}
}

// A router: br-lan 192.168.50.1 (LAN), eth0 203.0.113.5 (WAN, public). The default route runs
// over eth0. Behind a double NAT the WAN address is private as well - the case the peer check
// alone let in.
var (
	routerHosts = []lanHost{{"lo", "127.0.0.1"}, {"eth0", "203.0.113.5"}, {"br-lan", "192.168.50.1"}}
	routerWANs  = []string{"eth0"}
)

func TestLanSide(t *testing.T) {
	ip := func(s string) net.IP { return net.ParseIP(s) }
	for name, c := range map[string]struct {
		local string
		hosts []lanHost
		wans  []string
		want  bool
	}{
		"LAN address":              {"192.168.50.1", routerHosts, routerWANs, true},
		"loopback":                 {"127.0.0.1", routerHosts, routerWANs, true},
		"public WAN address":       {"203.0.113.5", routerHosts, routerWANs, false},
		"address on no interface":  {"10.13.0.2", routerHosts, routerWANs, false},
		"no local address at all":  {"", routerHosts, routerWANs, false},
		"nothing known of routes":  {"203.0.113.5", routerHosts, nil, true},
		"double NAT, private WAN":  {"192.168.1.2", []lanHost{{"wan", "192.168.1.2"}, {"br-lan", "192.168.50.1"}}, []string{"wan"}, false},
		"double NAT, LAN still in": {"192.168.50.1", []lanHost{{"wan", "192.168.1.2"}, {"br-lan", "192.168.50.1"}}, []string{"wan"}, true},
		"single interface box":     {"192.168.1.10", []lanHost{{"lo", "127.0.0.1"}, {"enp1s0", "192.168.1.10"}}, []string{"enp1s0"}, true},
		"two WAN interfaces":       {"10.9.9.1", []lanHost{{"wan", "192.168.1.2"}, {"wanb", "10.9.9.1"}, {"br-lan", "192.168.50.1"}}, []string{"wan", "wanb"}, false},
		"IPv6 LAN":                 {"fd00::1", []lanHost{{"br-lan", "fd00::1"}, {"eth0", "2001:db8::1"}}, []string{"eth0"}, true},
		"IPv6 WAN":                 {"2001:db8::1", []lanHost{{"br-lan", "fd00::1"}, {"eth0", "2001:db8::1"}}, []string{"eth0"}, false},
	} {
		var local net.IP
		if c.local != "" {
			local = ip(c.local)
		}
		if got := lanSide(local, c.hosts, c.wans); got != c.want {
			t.Errorf("%s: lanSide(%s) = %v, want %v", name, c.local, got, c.want)
		}
	}
}

// webAllowed, end to end over injected kernel tables: the peer and the arrival address both
// have to be on the LAN side.
func TestWebAllowedChecksBothEnds(t *testing.T) {
	webNet.Lock()
	oldI, oldA, oldR := webNet.ifaces, webNet.addrs, webNet.routes
	routeReads := 0
	webNet.ifaces = func() ([]net.Interface, error) {
		return []net.Interface{
			{Index: 1, Name: "lo", Flags: net.FlagUp | net.FlagLoopback},
			{Index: 2, Name: "br-lan", Flags: net.FlagUp},
			{Index: 3, Name: "eth0", Flags: net.FlagUp},
			{Index: 4, Name: "tailcoop0", Flags: net.FlagUp | net.FlagPointToPoint},
			{Index: 5, Name: "eth1", Flags: 0}, // down
		}, nil
	}
	webNet.addrs = func(ifi *net.Interface) ([]net.Addr, error) {
		m := map[string][]string{"lo": {"127.0.0.1/8"}, "br-lan": {"192.168.50.1/24", "fe80::1/64"}, "eth0": {"203.0.113.5/24"},
			"tailcoop0": {"10.13.0.2/32"}, "eth1": {"198.51.100.7/24"}}
		var out []net.Addr
		for _, cidr := range m[ifi.Name] {
			out = append(out, addrOf(cidr))
		}
		return out, nil
	}
	webNet.routes = func() []string { routeReads++; return []string{"eth0"} }
	webNet.at = time.Time{}
	webNet.Unlock()
	t.Cleanup(func() {
		webNet.Lock()
		webNet.ifaces, webNet.addrs, webNet.routes, webNet.at = oldI, oldA, oldR, time.Time{}
		webNet.Unlock()
	})

	req := func(remote, local string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = remote
		if local != "" {
			host, port, _ := net.SplitHostPort(local)
			n, _ := strconv.Atoi(port)
			r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey,
				&net.TCPAddr{IP: net.ParseIP(host), Port: n, Zone: ""}))
		}
		return r
	}
	for name, c := range map[string]struct {
		remote, local string
		want          bool
	}{
		"LAN browser":                  {"192.168.50.20:40000", "192.168.50.1:7788", true},
		"IPv6 LAN browser":             {"[fe80::2]:40000", "[fe80::1]:7788", true}, // the LAN bridge's second address
		"IPv6 address nobody holds":    {"[fe80::2]:40000", "[fe80::9]:7788", false},
		"public peer":                  {"203.0.113.9:40000", "192.168.50.1:7788", false},
		"upstream box, double NAT":     {"192.168.1.9:40000", "192.168.1.2:7788", false},
		"upstream box, private source": {"192.168.1.9:40000", "203.0.113.5:7788", false},
		"arrived on the WAN address":   {"192.168.50.20:40000", "203.0.113.5:7788", false},
		"arrived on the tunnel":        {"192.168.50.20:40000", "10.13.0.2:7788", false},
		"loopback":                     {"127.0.0.1:40000", "127.0.0.1:7788", true},
		"no arrival address":           {"192.168.50.20:40000", "", false},
	} {
		if got := webAllowed(req(c.remote, c.local)); got != c.want {
			t.Errorf("%s: webAllowed = %v, want %v", name, got, c.want)
		}
	}
	// The kernel tables are read once per TTL, not once per request (the page polls).
	if routeReads != 1 {
		t.Fatalf("the route table was read %d times for %d requests, want once", routeReads, 11)
	}
}

func TestParseListenAddr(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.1":    "192.168.1.1",
		" 192.168.1.1\n": "192.168.1.1",
		"fd00::1":        "fd00::1",
		"[fd00::1]":      "fd00::1",
		"0.0.0.0":        "0.0.0.0",
		"router.lan":     "", // a name needs DNS, which a router lacks when the daemon starts
		"192.168.1":      "",
		"":               "",
	} {
		if got := parseListenAddr(in); got != want {
			t.Errorf("parseListenAddr(%q) = %q, want %q", in, got, want)
		}
	}
}

// The listen address: the default is every interface (as before), then a file, then the
// environment on top.
func TestWebListenAddrSources(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TAILCOOP_STATE_DIR", dir)
	if got := webListenAddr(); got != "0.0.0.0" {
		t.Fatalf("default listen address = %q, want 0.0.0.0", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "web_listen"), []byte("192.168.50.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := webListenAddr(); got != "192.168.50.1" {
		t.Fatalf("listen address from <state>/web_listen = %q", got)
	}
	t.Setenv("TAILCOOP_WEB_LISTEN", "10.1.1.1")
	if got := webListenAddr(); got != "10.1.1.1" {
		t.Fatalf("listen address from TAILCOOP_WEB_LISTEN = %q", got)
	}
	t.Setenv("TAILCOOP_WEB_LISTEN", "router.lan") // unusable: the next source decides
	if got := webListenAddr(); got != "192.168.50.1" {
		t.Fatalf("an unusable TAILCOOP_WEB_LISTEN must fall through, got %q", got)
	}
}

// listenWeb binds the configured address (the wildcard here) and fails loudly on a port it may
// not move off.
func TestListenWebBindsOnTheListenAddress(t *testing.T) {
	ln, port, err := listenWeb(0, false)
	if err != nil {
		t.Fatalf("listenWeb(0) = %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	if port == 0 {
		t.Fatal("listenWeb did not report the port it got")
	}
	if a := ln.Addr().String(); !strings.HasSuffix(a, ":"+strconv.Itoa(port)) {
		t.Fatalf("listening on %s, want the wildcard address on port %d", a, port)
	}
	// A wildcard listener (0.0.0.0 reports as [::] on some systems) is reachable on loopback.
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("the wildcard listener is not reachable on loopback: %v", err)
	}
	_ = c.Close()
	// A wildcard port taken by another listener: a pinned request fails (may not move).
	if _, _, err := listenWeb(port, false); !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("listenWeb on a taken port = %v, want EADDRINUSE", err)
	}
}
