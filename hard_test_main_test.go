// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"os"
	"testing"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common/wgconfig"
)

// No test may touch the host's routing, DNS or firewall: the real setup and teardown run
// ip/uci/dnsmasq, and on a developer Mac `ip` is a sudo wrapper whose password prompt stops the
// whole process group (no timeout, no SIGQUIT). Tests that care about them stub the hooks
// themselves and restore what they replaced, which is these no-ops.
func TestMain(m *testing.M) {
	teardownNetworkFn = func([]string, bool) {}
	configureNetworkFn = func(*wgconfig.Config, gw) error { return nil }
	os.Exit(m.Run())
}
