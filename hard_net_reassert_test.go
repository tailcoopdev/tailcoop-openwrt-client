// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReassertDNSOnlyAppliesWhenIncludeDrifted(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(func() {
		dnsmasqConfDirsFn = currentDnsmasqConfDirs
		dnsApplyFn = dnsApply
	})
	applied := 0
	dnsmasqConfDirsFn = func() []string { return []string{dir} }
	dnsApplyFn = func(dns []string) error {
		applied++
		return os.WriteFile(filepath.Join(dir, "tailcoop.conf"), []byte(renderDNSConf(dns)), 0o644)
	}
	dns := []string{"10.100.0.1"}

	// 1. No include yet: the takeover has to be (re)applied.
	reassertDNS(dns)
	if applied != 1 {
		t.Fatalf("missing include: applies = %d, want 1", applied)
	}
	// 2. Intact include: nothing to do (this is the every-20s path).
	reassertDNS(dns)
	if applied != 1 {
		t.Fatalf("intact include: applies = %d, want 1", applied)
	}
	// 3. Content drifted: re-applied.
	if err := os.WriteFile(filepath.Join(dir, "tailcoop.conf"), []byte("no-resolv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reassertDNS(dns)
	if applied != 2 {
		t.Fatalf("drifted include: applies = %d, want 2", applied)
	}
	// 4. No DNS / no conf dirs: a no-op.
	reassertDNS(nil)
	dnsmasqConfDirsFn = func() []string { return nil }
	reassertDNS(dns)
	if applied != 2 {
		t.Fatalf("no dns/dirs: applies = %d, want 2", applied)
	}
	// 5. A second dnsmasq instance without the include triggers the apply; a failing apply is
	// reported (logged), never fatal for the maintain loop.
	dnsmasqConfDirsFn = func() []string { return []string{dir, filepath.Join(dir, "other")} }
	dnsApplyFn = func([]string) error {
		applied++
		return os.ErrPermission
	}
	reassertDNS(dns)
	if applied != 3 {
		t.Fatalf("failed apply: applies = %d, want 3", applied)
	}
}
