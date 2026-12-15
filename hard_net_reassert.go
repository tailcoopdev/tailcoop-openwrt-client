// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"bytes"
	"os"
)

// Hooks for the tests: the dnsmasq conf dirs to inspect and the apply to run.
var (
	dnsmasqConfDirsFn = currentDnsmasqConfDirs
	dnsApplyFn        = dnsApply
)

// reassertDNS keeps the DNS takeover in effect while connected. The include lives in a tmpfs
// conf-dir: a renamed dnsmasq instance, a cleaned /tmp or a package upgrade can drop it, after
// which lookups silently bypass the tunnel while the status still says connected. One small
// read per maintain tick; the apply (uci + dnsmasq restart) only runs when something differs.
func reassertDNS(dns []string) {
	if len(dns) == 0 {
		return
	}
	dirs := dnsmasqConfDirsFn()
	if len(dirs) == 0 {
		return
	}
	want := []byte(renderDNSConf(dns))
	for _, dir := range dirs {
		got, err := os.ReadFile(dir + "/tailcoop.conf")
		if err == nil && bytes.Equal(got, want) {
			continue
		}
		if err := dnsApplyFn(dns); err != nil {
			logf("reassert dns: %v", err)
		}
		return
	}
}
