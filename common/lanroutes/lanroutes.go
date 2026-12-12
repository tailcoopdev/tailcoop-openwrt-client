// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

// Package lanroutes 计算「全部流量减去局域网段」的补集路由集（Android VpnService.Builder 没有"排除路由"，
// 只能把 0.0.0.0/0 与 ::/0 拆成不含 LAN 段的路由逐条 addRoute）。排除表与 macOS/iOS 的 excludedRoutes 一致：
// RFC1918 + 169.254/16 + fe80::/10 + fc00::/7。
package lanroutes

import "net/netip"

// Excluded4 / Excluded6 不进隧道的网段（与 Apple 端 PacketTunnelProvider.lanExclusions4/6 同表）。
var Excluded4 = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("169.254.0.0/16"),
}

var Excluded6 = []netip.Prefix{
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("fc00::/7"),
}

// Routes4 返回覆盖 0.0.0.0/0 且不含任何 Excluded4 网段的路由列表（互不重叠）。
func Routes4() []netip.Prefix { return SplitExclude(netip.MustParsePrefix("0.0.0.0/0"), Excluded4) }

// Routes6 返回覆盖 ::/0 且不含任何 Excluded6 网段的路由列表。
func Routes6() []netip.Prefix { return SplitExclude(netip.MustParsePrefix("::/0"), Excluded6) }

// SplitExclude 从 base 里挖掉 excludes 的并集。经典 CIDR 拆分：
// excl ⊇ route → 丢弃；route ⊋ excl → 对半拆开递归；不相交 → 保留。
func SplitExclude(base netip.Prefix, excludes []netip.Prefix) []netip.Prefix {
	out := []netip.Prefix{base.Masked()}
	for _, ex := range excludes {
		if ex.Addr().Is4() != base.Addr().Is4() {
			continue
		}
		next := make([]netip.Prefix, 0, len(out)+8) // 不能复用 out 的底层数组：边读边写会覆盖未处理的路由
		for _, r := range out {
			next = append(next, removeOne(r, ex)...)
		}
		out = next
	}
	return out
}

func removeOne(route, ex netip.Prefix) []netip.Prefix {
	ex = ex.Masked()
	if ex.Bits() <= route.Bits() {
		if ex.Contains(route.Addr()) { // ex ⊇ route
			return nil
		}
		return []netip.Prefix{route} // 同级或更宽但不相交
	}
	if !route.Contains(ex.Addr()) {
		return []netip.Prefix{route} // 不相交
	}
	// route ⊋ ex：对半拆分，递归
	b := route.Bits() // 新的一位在 route.Bits() 位置（0 = 最高位）
	lo := netip.PrefixFrom(route.Addr(), b+1).Masked()
	hi := netip.PrefixFrom(withBit(route.Addr(), b), b+1).Masked()
	return append(removeOne(lo, ex), removeOne(hi, ex)...)
}

// withBit 把 addr 的第 b 位（0 = 最高位）置 1。
func withBit(addr netip.Addr, b int) netip.Addr {
	byteIdx, mask := b/8, byte(1<<(7-uint(b%8)))
	if addr.Is4() {
		a := addr.As4()
		a[byteIdx] |= mask
		return netip.AddrFrom4(a)
	}
	a := addr.As16()
	a[byteIdx] |= mask
	return netip.AddrFrom16(a)
}
