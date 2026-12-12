// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package lanroutes

import (
	"net"
	"testing"
)

// 域名 endpoint 必须被解析成 IPv4 并加 /32，否则隧道自己的流量会被卷进隧道（回环）。
func TestEndpointRouteIPsResolvesHostnames(t *testing.T) {
	lookup := func(host string) ([]net.IP, error) {
		switch host {
		case "vpn.example.test":
			return []net.IP{net.ParseIP("198.51.100.7"), net.ParseIP("2001:db8::1")}, nil
		case "dual.example.test":
			return []net.IP{net.ParseIP("10.1.2.3"), net.ParseIP("10.1.2.3")}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host}
	}
	got := EndpointRouteIPs([]string{
		"vpn.example.test:8443",
		"vpn.example.test:51820", // 同域名不同端口：只加一次
		"203.0.113.9:8443",       // 字面 IP
		"dual.example.test",      // 无端口
		"broken.example.test:443",
	}, lookup)

	want := []string{"10.1.2.3", "198.51.100.7", "203.0.113.9"}
	if len(got) != len(want) {
		t.Fatalf("得到 %v，期望 %v", got, want)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Fatalf("得到 %v，期望 %v", got, want)
		}
	}
}

// 只有 IPv6 的 endpoint 不产生 IPv4 路由（调用方只处理 v4 split routes）。
func TestEndpointRouteIPsSkipsV6Only(t *testing.T) {
	lookup := func(string) ([]net.IP, error) { return []net.IP{net.ParseIP("2001:db8::2")}, nil }
	if got := EndpointRouteIPs([]string{"v6only.example.test:8443"}, lookup); len(got) != 0 {
		t.Fatalf("不应产生 IPv4 路由: %v", got)
	}
}
