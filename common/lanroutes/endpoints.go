// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package lanroutes

// endpoints.go — 计算「必须走物理网关」的 endpoint IP。
//
// 隧道装上 0.0.0.0/1 + 128.0.0.0/1（或 Linux 的等价 split routes）之后，**所有** IPv4
// 默认都进隧道；隧道自己的传输目标（WireGuard endpoint）若不加更具体的 /32，就会
// 被塞进隧道本身——路由回环，握手包发不出去（Windows 报
// `wsasendmsg: A socket operation was attempted to an unreachable host`）。
//
// 服务端下发的 endpoint 是**域名**（如 vpn.axp.org.uk:8443），不是 IP：早期的实现用
// net.ParseIP 判断，域名一律被跳过，于是 /32 一条都没加（2026-12-01 真机踩到）。
// 这里统一解析域名并返回全部 IPv4，调用方逐个加 /32。

import (
	"net"
	"sort"
	"strconv"
	"strings"
)

// LookupIP 与 net.LookupIP 同签名，便于测试注入。
type LookupIP func(host string) ([]net.IP, error)

// EndpointRouteIPs 把候选 endpoint 列表（可含域名/IP、带或不带端口）解析为需要
// 走物理网关的 IPv4 地址（去重且稳定排序）。解析失败的条目被跳过，由调用方记日志。
func EndpointRouteIPs(endpoints []string, lookup LookupIP) []net.IP {
	if lookup == nil {
		lookup = net.LookupIP
	}
	seen := map[string]bool{}
	var out []net.IP
	add := func(ip net.IP) {
		v4 := ip.To4()
		if v4 == nil {
			return
		}
		k := v4.String()
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, append(net.IP(nil), v4...))
	}
	for _, ep := range endpoints {
		host := hostOf(ep)
		if host == "" {
			continue
		}
		if ip := net.ParseIP(host); ip != nil {
			add(ip)
			continue
		}
		ips, err := lookup(host)
		if err != nil {
			continue
		}
		for _, ip := range ips {
			add(ip)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// hostOf 取出 endpoint 的主机部分：兼容 "host:port"、"host"、"[v6]:port"、"[v6]"。
func hostOf(ep string) string {
	ep = strings.TrimSpace(ep)
	if ep == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(ep); err == nil {
		return strings.Trim(host, "[]")
	}
	// 没有端口：可能是裸 IPv6（含多个 ":"）或 host
	if strings.HasPrefix(ep, "[") && strings.HasSuffix(ep, "]") {
		return strings.Trim(ep, "[]")
	}
	if ip := net.ParseIP(ep); ip != nil {
		return ep
	}
	// 形如 "host:abc"（非法端口）时，SplitHostPort 会失败——退回第一个冒号前
	if i := strings.LastIndex(ep, ":"); i > 0 {
		if _, err := strconv.Atoi(ep[i+1:]); err == nil {
			return ep[:i]
		}
	}
	return ep
}
