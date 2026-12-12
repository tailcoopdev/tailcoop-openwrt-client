// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package lanroutes

import (
	"math/rand"
	"net/netip"
	"testing"
)

// 性质测试：结果互不重叠、不包含任何排除段、覆盖所有非排除地址；并且是 0/0 的精确划分。
func check(t *testing.T, routes []netip.Prefix, excludes []netip.Prefix, sample []netip.Addr) {
	t.Helper()
	for _, r := range routes {
		if !r.IsValid() || r != r.Masked() {
			t.Fatalf("invalid/unmasked route %v", r)
		}
		for _, ex := range excludes {
			if r.Overlaps(ex) {
				t.Fatalf("route %v overlaps excluded %v", r, ex)
			}
		}
	}
	for i := range routes {
		for j := i + 1; j < len(routes); j++ {
			if routes[i].Overlaps(routes[j]) {
				t.Fatalf("routes overlap: %v / %v", routes[i], routes[j])
			}
		}
	}
	for _, a := range sample {
		excluded := false
		for _, ex := range excludes {
			if ex.Contains(a) {
				excluded = true
			}
		}
		hits := 0
		for _, r := range routes {
			if r.Contains(a) {
				hits++
			}
		}
		if excluded && hits != 0 {
			t.Fatalf("%s is excluded but matched %d routes", a, hits)
		}
		if !excluded && hits != 1 {
			t.Fatalf("%s must match exactly 1 route, got %d", a, hits)
		}
	}
}

func TestRoutes4(t *testing.T) {
	r := Routes4()
	if len(r) < 8 || len(r) > 40 {
		t.Fatalf("unexpected route count %d", len(r))
	}
	sample := []netip.Addr{
		netip.MustParseAddr("192.168.31.16"), netip.MustParseAddr("10.104.0.2"), netip.MustParseAddr("172.20.1.5"),
		netip.MustParseAddr("169.254.1.1"), netip.MustParseAddr("172.32.0.1"), netip.MustParseAddr("172.15.255.255"),
		netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("100.64.0.1"), netip.MustParseAddr("9.255.255.255"),
		netip.MustParseAddr("11.0.0.0"), netip.MustParseAddr("0.0.0.0"), netip.MustParseAddr("255.255.255.255"), netip.MustParseAddr("192.167.255.255"),
	}
	check(t, r, Excluded4, sample)
	rnd := rand.New(rand.NewSource(1))
	for i := 0; i < 2000; i++ {
		a := netip.AddrFrom4([4]byte{byte(rnd.Intn(256)), byte(rnd.Intn(256)), byte(rnd.Intn(256)), byte(rnd.Intn(256))})
		sample = []netip.Addr{a}
		check(t, r, Excluded4, sample)
	}
}

func TestRoutes6(t *testing.T) {
	r := Routes6()
	sample := []netip.Addr{
		netip.MustParseAddr("fe80::1"), netip.MustParseAddr("fc00::1"), netip.MustParseAddr("fdff::1"),
		netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("::1"), netip.MustParseAddr("febf::1"), netip.MustParseAddr("fec0::1"),
	}
	check(t, r, Excluded6, sample)
	if len(r) < 4 || len(r) > 16 {
		t.Fatalf("unexpected v6 route count %d", len(r))
	}
}

func TestSplitExcludeSingle(t *testing.T) {
	base := netip.MustParsePrefix("10.0.0.0/8")
	got := SplitExclude(base, []netip.Prefix{netip.MustParsePrefix("10.1.0.0/16")})
	if len(got) != 8 { // 10.0.0.0/16 + 10.2.0.0/15 + 10.4.0.0/14 + 10.8.0.0/13 + 10.16.0.0/12 + 10.32.0.0/11 + 10.64.0.0/10 + 10.128.0.0/9
		t.Fatalf("want 8 routes, got %d: %v", len(got), got)
	}
	for _, p := range got {
		if p.Overlaps(netip.MustParsePrefix("10.1.0.0/16")) {
			t.Fatalf("route %v overlaps excluded", p)
		}
		if !base.Contains(p.Addr()) {
			t.Fatalf("route %v escapes base", p)
		}
	}
}
