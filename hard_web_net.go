// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// Who may use the console, and where it listens. The checks are pure functions over an
// interface/address table and a default-route table; the daemon feeds them from the kernel
// (webNet), tests from literals.

import (
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// webNetTTL is how long the kernel tables are reused between requests: the console page polls
// every 3-10 s, and reading the interfaces and the route table costs a fork (`ip route`) each.
const webNetTTL = 5 * time.Second

type webNetTable struct {
	sync.Mutex
	ifaces func() ([]net.Interface, error)
	addrs  func(*net.Interface) ([]net.Addr, error)
	routes func() []string // the interfaces carrying an IPv4 default route

	at    time.Time
	hosts []lanHost
	devs  []string
}

var webNet = &webNetTable{
	ifaces: net.Interfaces,
	addrs:  (*net.Interface).Addrs,
	routes: defaultRouteDevs,
}

// snapshot returns the interface table and the default-route devices, read at most once per
// webNetTTL. A read that fails gives an empty table (and lanSide then decides on the peer
// address alone, as before this check existed).
func (n *webNetTable) snapshot(now time.Time) ([]lanHost, []string) {
	n.Lock()
	defer n.Unlock()
	if n.at.IsZero() || now.Sub(n.at) > webNetTTL {
		n.hosts, n.devs, n.at = ifaceHostsOf(n.ifaces, n.addrs), n.routes(), now
	}
	return n.hosts, n.devs
}

// ifaceHostsOf lists the addresses of up interfaces other than the tunnel with their interface
// names - public ones included: the WAN address is what has to be recognised.
func ifaceHostsOf(interfaces func() ([]net.Interface, error), addrs func(*net.Interface) ([]net.Addr, error)) []lanHost {
	var out []lanHost
	ifs, err := interfaces()
	if err != nil {
		return out
	}
	for i := range ifs {
		ifi := &ifs[i]
		if ifi.Name == ifaceName || virtualIface(ifi.Name) || ifi.Flags&net.FlagUp == 0 {
			continue
		}
		as, err := addrs(ifi)
		if err != nil {
			continue
		}
		for _, a := range as {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP == nil {
				continue
			}
			out = append(out, lanHost{iface: ifi.Name, ip: ipn.IP.String()})
		}
	}
	return out
}

// defaultRouteDevs names the interfaces that carry an IPv4 default route (`ip -4 route show
// default`), deduplicated. The route table is read rather than `ip route get`: while the tunnel
// is up, the split routes 0.0.0.0/1 and 128.0.0.0/1 win and `route get` names tailcoop0.
// Without iproute2 (FreeBSD) the device the kernel routes 1.1.1.1 through is taken; nothing
// known gives nil, and lanSide decides on the peer address alone.
func defaultRouteDevs() []string {
	if ip, err := exec.LookPath("ip"); err == nil {
		if b, err := exec.Command(ip, "-4", "route", "show", "default").Output(); err == nil {
			return parseDefaultRoutes(string(b))
		}
	}
	if d := physicalGateway().dev; d != "" {
		return []string{d}
	}
	return nil
}

// parseDefaultRoutes reads `ip -4 route show default`: one route per line, "dev <name>".
func parseDefaultRoutes(out string) []string {
	var devs []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] != "default" {
			continue
		}
		for i := 0; i+1 < len(f); i++ {
			if f[i] == "dev" && !strIn(f[i+1], devs) {
				devs = append(devs, f[i+1])
			}
		}
	}
	return devs
}

// lanSide reports whether a connection accepted on local belongs to the LAN side: loopback
// always; otherwise the address must belong to an interface that does not carry the default
// route - that is the WAN side, which behind a double NAT / CGNAT has a private address and is
// reached from the upstream box. Only where such a LAN interface exists: a box with a single
// interface (or an access point whose default route runs over the LAN bridge) has no WAN side to
// tell apart and is judged by the peer address alone, as before. An address on no interface at
// all (the tunnel's, a stale table) is refused.
func lanSide(local net.IP, hosts []lanHost, wanDevs []string) bool {
	if local == nil {
		return false
	}
	if local.IsLoopback() || len(wanDevs) == 0 {
		return true
	}
	lanApart := false
	for _, h := range hosts {
		// loopback is on every box and says nothing about a LAN side (a single-NIC box has lo too)
		if ip := net.ParseIP(h.ip); ip != nil && !ip.IsLoopback() && isPrivateIP(ip) && !strIn(h.iface, wanDevs) {
			lanApart = true
		}
	}
	if !lanApart {
		return true
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h.ip); ip != nil && ip.Equal(local) {
			return !strIn(h.iface, wanDevs)
		}
	}
	return false
}

// webAllowed decides whether a request may use the console at all (the security model is at
// the top of web.go): the peer address is private, and - unless the operator bound the console
// to one address, which is then the LAN side by declaration - the connection arrived on a
// LAN-side address.
func webAllowed(r *http.Request) bool {
	ip := remoteIP(r)
	if ip == nil || !isPrivateIP(ip) {
		return false
	}
	if webListenExplicit() {
		return true
	}
	hosts, devs := webNet.snapshot(time.Now())
	return lanSide(localIP(r), hosts, devs)
}

// remoteIP is the address the request came from; localIP the one it arrived on.
func remoteIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return nil
	}
	return net.ParseIP(host)
}

// localIP is the address the connection arrived on (the server's own address), which the net/http
// server puts in the request context; nil for a request that did not come over a connection.
func localIP(r *http.Request) net.IP {
	a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return nil
	}
	host, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return nil
	}
	return net.ParseIP(host)
}

// virtualIface names interfaces that are neither LAN nor WAN: other VPNs, containers, host-only
// bridges. Their private addresses must not count as "a LAN apart from the WAN side" - on a
// single-interface box (access point, side router) that would make the LAN bridge, which carries
// the default route there, look like the WAN and cut the console off from the LAN.
func virtualIface(name string) bool {
	for _, p := range []string{"tailcoop", "tun", "tap", "wg", "utun", "tailscale", "zt", "veth", "docker", "lxcbr", "vmnet", "bridge"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func strIn(s string, list []string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// ---- where the console listens -------------------------------------------------------------------

// webListenAddr is the address the console binds to: 0.0.0.0 unless set, so that the console
// comes up on whatever interface the LAN is on (as it always did). An explicit address narrows
// that to one side of the router and webAllowed takes it as the LAN side. Sources, first match:
//
//	TAILCOOP_WEB_LISTEN=<ip>          environment (init script, a test)
//	<state>/web_listen                set by hand over SSH, like web_port
//	uci -q get tailcoop.web.listen    OpenWrt: /etc/config/tailcoop, section "web", option "listen"
//
// Only literal IPs: a name would need DNS, which a router does not have when the daemon starts.
func webListenAddr() string {
	for _, v := range []string{os.Getenv("TAILCOOP_WEB_LISTEN"), readTrimFile(filepath.Join(stateDir(), "web_listen"))} {
		if ip := parseListenAddr(v); ip != "" {
			return ip
		}
	}
	if uci, err := exec.LookPath("uci"); err == nil {
		if b, err := exec.Command(uci, "-q", "get", "tailcoop.web.listen").Output(); err == nil {
			if ip := parseListenAddr(string(b)); ip != "" {
				return ip
			}
		}
	}
	return "0.0.0.0"
}

// webListen is webListenAddr, read once: the address cannot change under a running listener.
var webListen = sync.OnceValue(webListenAddr)

// webListenExplicit: bound to one address by the operator (not the wildcard).
func webListenExplicit() bool {
	a := webListen()
	return a != "" && a != "0.0.0.0" && a != "::"
}

// parseListenAddr accepts a literal IPv4 or IPv6 address, bare or in brackets.
func parseListenAddr(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(strings.TrimSuffix(v, "]"), "[")
	ip := net.ParseIP(v)
	if ip == nil {
		return ""
	}
	return ip.String()
}

func readTrimFile(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// listenHostPort is the listen address for net.Listen (IPv6 in brackets).
func listenHostPort(port int) string {
	return net.JoinHostPort(webListen(), strconv.Itoa(port))
}
