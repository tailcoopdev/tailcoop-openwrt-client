// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// Tests for the network-integration hardening (hard_net_*.go). Everything here is pure or runs
// against fakes: no `ip`, no uci, no dnsmasq is touched (the build host has neither).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---- item 3: server-provided DNS is validated -----------------------------------------------

// `server=` lines take anything: an entry with a newline in it would inject a dnsmasq config
// line. Every renderer drops entries that are not literal IPs.
func TestRenderersRejectInjectedDNS(t *testing.T) {
	evil := "1.1.1.1\nconf-file=/etc/evil"
	if got := validateDNS([]string{evil, " 100.100.100.100 ", "", "example.com"}); strings.Join(got, ",") != "100.100.100.100" {
		t.Fatalf("validateDNS = %q", got)
	}
	for name, conf := range map[string]string{
		"openwrt include":    renderDNSConf([]string{evil, "100.100.100.100"}),
		"linux resolv-file":  renderResolverFile([]string{evil, "100.100.100.100"}, false),
		"linux servers-file": renderResolverFile([]string{evil, "100.100.100.100"}, true),
	} {
		if strings.Contains(conf, "conf-file") || strings.Contains(conf, "1.1.1.1") {
			t.Fatalf("%s: the injected entry survived:\n%s", name, conf)
		}
		if !strings.Contains(conf, "100.100.100.100") {
			t.Fatalf("%s: the valid entry is missing:\n%s", name, conf)
		}
		if n := strings.Count(conf, "server=") + strings.Count(conf, "nameserver "); n != 1 {
			t.Fatalf("%s: %d upstream lines, want 1:\n%s", name, n, conf)
		}
	}
	// Routes for the tunnel DNS: the same filter, nothing for the injected entry.
	if got := dnsRouteIPs([]string{evil, " 1.0.0.1 "}); len(got) != 1 || got[0] != "1.0.0.1" {
		t.Fatalf("dnsRouteIPs = %q", got)
	}
}

// ---- item 2: upstream settings of the dnsmasq instances --------------------------------------

// `uci -S -n export dhcp` of a router where the admin entered two "DNS forwardings" in LuCI
// and a second, named instance with its own server.
const dhcpExportFixture = "package dhcp\n\nconfig dnsmasq 'cfg01411c'\n\toption domainneeded '1'\n" +
	"\toption resolvfile '/tmp/resolv.conf.d/resolv.conf.auto'\n\tlist server '192.168.1.1'\n\tlist server '8.8.8.8'\n\n" +
	"config dhcp 'lan'\n\toption interface 'lan'\n\nconfig dnsmasq 'extra'\n\toption noresolv '1'\n\tlist server '1.0.0.1'\n"

// The same config after the takeover: both instances neutralised, and the anonymous section
// renamed by uci (its generated name is a hash of its options).
const dhcpExportNeutralized = "package dhcp\n\nconfig dnsmasq 'cfg0a2b3c'\n\toption domainneeded '1'\n" +
	"\toption resolvfile '/tmp/resolv.conf.d/resolv.conf.auto'\n\toption noresolv '1'\n\n" +
	"config dhcp 'lan'\n\toption interface 'lan'\n\nconfig dnsmasq 'extra'\n\toption noresolv '1'\n"

func TestParseDnsmasqUpstreams(t *testing.T) {
	got := parseDnsmasqUpstreams(dhcpExportFixture)
	if len(got) != 2 {
		t.Fatalf("instances = %+v", got)
	}
	if got[0].Index != 0 || got[0].Name != "cfg01411c" || got[0].NoResolvSet || strings.Join(got[0].Servers, ",") != "192.168.1.1,8.8.8.8" {
		t.Fatalf("instance 0 = %+v", got[0])
	}
	if got[1].Index != 1 || got[1].Name != "extra" || !got[1].NoResolvSet || got[1].NoResolv != "1" || strings.Join(got[1].Servers, ",") != "1.0.0.1" {
		t.Fatalf("instance 1 = %+v", got[1])
	}
	if len(needsNeutralizing(got)) != 2 || len(needsNeutralizing(parseDnsmasqUpstreams(dhcpExportNeutralized))) != 0 {
		t.Fatalf("needsNeutralizing is wrong")
	}
	if len(parseDnsmasqUpstreams("")) != 0 {
		t.Fatalf("no uci must yield no instances")
	}
}

func TestNeutralizeAndRestoreUCI(t *testing.T) {
	before := parseDnsmasqUpstreams(dhcpExportFixture)
	neutral := parseDnsmasqUpstreams(dhcpExportNeutralized)
	bk := dnsmasqUpstreamBackup{Version: 1, Instances: before}

	neut := neutralizeUCI(before)
	want := "set dhcp.@dnsmasq[0].noresolv='1'\ndelete dhcp.@dnsmasq[0].server\ndelete dhcp.@dnsmasq[1].server\ncommit dhcp\n"
	if neut != want {
		t.Fatalf("neutralizeUCI =\n%q\nwant\n%q", neut, want)
	}
	if neutralizeUCI(neutral) != "" {
		t.Fatalf("an already neutralised config must produce no commands")
	}

	rest := restoreUCI(bk, neutral)
	want = "delete dhcp.@dnsmasq[0].noresolv\nadd_list dhcp.@dnsmasq[0].server='192.168.1.1'\nadd_list dhcp.@dnsmasq[0].server='8.8.8.8'\n" +
		"set dhcp.@dnsmasq[1].noresolv='1'\nadd_list dhcp.@dnsmasq[1].server='1.0.0.1'\ncommit dhcp\n"
	if rest != want {
		t.Fatalf("restoreUCI =\n%q\nwant\n%q", rest, want)
	}
	// Addressed by position, never by the cfg name uci renames on every option change.
	if strings.Contains(rest, "cfg0") || strings.Contains(neut, "cfg0") {
		t.Fatalf("a generated section name was used as a reference")
	}
	// Verified against the export read back: the restored config passes, the neutral one fails.
	if left := unrestored(bk, before); len(left) != 0 {
		t.Fatalf("the original config counts as unrestored: %v", left)
	}
	if left := unrestored(bk, neutral); strings.Join(left, ",") != "@dnsmasq[0],@dnsmasq[1]" {
		t.Fatalf("unrestored = %v", left)
	}
	// A delete is only issued for an option the current config has: the admin's noresolv=1 on
	// "extra" is set (not deleted), a vanished server list is not deleted.
	cur := parseDnsmasqUpstreams("config dnsmasq 'cfg01411c'\n\toption noresolv '1'\n")
	rest = restoreUCI(dnsmasqUpstreamBackup{Version: 1, Instances: before}, cur)
	if strings.Contains(rest, "@dnsmasq[1]") || strings.Contains(rest, "delete dhcp.@dnsmasq[0].server") || !strings.Contains(rest, "add_list dhcp.@dnsmasq[0].server='8.8.8.8'") {
		t.Fatalf("restoreUCI with a vanished instance = %q", rest)
	}
	// A named section that moved is not ours to rewrite.
	moved := []dnsmasqUpstream{{Index: 1, Name: "renamed"}}
	if restoreUCI(bk, moved) != "" {
		t.Fatalf("a renamed section was rewritten")
	}
}

// fakeUCI is an in-memory uci: the exports are handed out one per call (the last one repeats),
// batch scripts are recorded.
type fakeUCI struct {
	exports   []string
	batches   []string
	gets      map[string]string
	types     map[string]string // "<config>.<section>" → type ("" = gone)
	batchErr  error
	batchHook func(script string)
}

func (f *fakeUCI) install(t *testing.T) {
	t.Helper()
	old := uciOps
	t.Cleanup(func() { uciOps = old })
	uciOps = uciAccess{available: func() bool { return true }, export: f.export, batch: f.batch, get: f.get, sectionType: f.sectionType}
}

func (f *fakeUCI) export(string) string {
	if len(f.exports) == 0 {
		return ""
	}
	e := f.exports[0]
	if len(f.exports) > 1 {
		f.exports = f.exports[1:]
	}
	return e
}

func (f *fakeUCI) batch(script string) error {
	f.batches = append(f.batches, script)
	if f.batchHook != nil {
		f.batchHook(script)
	}
	return f.batchErr
}

func (f *fakeUCI) get(expr string) string         { return f.gets[expr] }
func (f *fakeUCI) sectionType(c, s string) string { return f.types[c+"."+s] }

func fileMode(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestNeutralizeDnsmasqUpstreamsBacksUpFirst(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	uci := &fakeUCI{exports: []string{dhcpExportFixture, dhcpExportNeutralized}}
	uci.install(t)
	changed, err := neutralizeDnsmasqUpstreams()
	if err != nil || !changed {
		t.Fatalf("neutralize = %v, %v", changed, err)
	}
	// The backup holds the ORIGINAL values of both instances, 0600, before uci was touched.
	path := dnsUpstreamBackupFile()
	if fileMode(t, path) != 0o600 {
		t.Fatalf("backup mode = %o", fileMode(t, path))
	}
	var bk dnsmasqUpstreamBackup
	b, _ := os.ReadFile(path)
	if err := json.Unmarshal(b, &bk); err != nil || bk.Version != 1 || len(bk.Instances) != 2 || strings.Join(bk.Instances[0].Servers, ",") != "192.168.1.1,8.8.8.8" {
		t.Fatalf("backup = %s (%v)", b, err)
	}
	if len(uci.batches) != 1 || uci.batches[0] != neutralizeUCI(parseDnsmasqUpstreams(dhcpExportFixture)) {
		t.Fatalf("batches = %q", uci.batches)
	}
	// Idempotent: nothing left to neutralise → no batch, no error.
	if changed, err := neutralizeDnsmasqUpstreams(); err != nil || changed || len(uci.batches) != 1 {
		t.Fatalf("second neutralize = %v, %v, batches %q", changed, err, uci.batches)
	}
	// An existing backup is never overwritten (the first connect's values are the ones restored).
	if err := os.WriteFile(path, []byte(`{"version":1,"instances":[{"index":0,"name":"keep"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	uci.exports = []string{dhcpExportFixture, dhcpExportNeutralized}
	if _, err := neutralizeDnsmasqUpstreams(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), `"name":"keep"`) {
		t.Fatalf("the backup was overwritten: %s", b)
	}
}

func TestNeutralizeDnsmasqUpstreamsReportsUCIFailures(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	uci := &fakeUCI{exports: []string{dhcpExportFixture}, batchErr: errTest}
	uci.install(t)
	if _, err := neutralizeDnsmasqUpstreams(); err == nil {
		t.Fatal("a failing uci batch was swallowed")
	}
	// The backup stays: a later DNSRestore (next daemon start) can still put it back.
	if _, err := os.Stat(dnsUpstreamBackupFile()); err != nil {
		t.Fatalf("backup missing after the failed batch: %v", err)
	}
	// The batch "succeeded" but the export still shows upstreams: reported, not ignored.
	uci.batchErr = nil
	uci.exports = []string{dhcpExportFixture, dhcpExportFixture}
	uci.batches = nil
	if changed, err := neutralizeDnsmasqUpstreams(); err == nil || !changed {
		t.Fatalf("an unapplied neutralisation = %v, %v", changed, err)
	}
}

var errTest = &testError{}

type testError struct{}

func (*testError) Error() string { return "test failure" }

func TestRestoreDnsmasqUpstreams(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	// Nothing was ever applied: a no-op, no restart needed.
	if restored, err := restoreDnsmasqUpstreams(); err != nil || restored {
		t.Fatalf("restore without backup = %v, %v", restored, err)
	}
	bk := dnsmasqUpstreamBackup{Version: 1, Instances: parseDnsmasqUpstreams(dhcpExportFixture)}
	if err := writeDNSUpstreamBackup(bk); err != nil {
		t.Fatal(err)
	}
	uci := &fakeUCI{exports: []string{dhcpExportNeutralized, dhcpExportFixture}}
	uci.install(t)
	restored, err := restoreDnsmasqUpstreams()
	if err != nil || !restored {
		t.Fatalf("restore = %v, %v", restored, err)
	}
	if len(uci.batches) != 1 || uci.batches[0] != restoreUCI(bk, parseDnsmasqUpstreams(dhcpExportNeutralized)) {
		t.Fatalf("batches = %q", uci.batches)
	}
	if _, err := os.Stat(dnsUpstreamBackupFile()); !os.IsNotExist(err) {
		t.Fatalf("the backup must be gone after a successful restore: %v", err)
	}
	// The export read back still differs: reported, and the backup kept for the next start.
	_ = writeDNSUpstreamBackup(bk)
	uci.exports = []string{dhcpExportNeutralized, dhcpExportNeutralized}
	uci.batches = nil
	if restored, err := restoreDnsmasqUpstreams(); err == nil || !restored {
		t.Fatalf("an unapplied restore = %v, %v", restored, err)
	}
	if _, err := os.Stat(dnsUpstreamBackupFile()); err != nil {
		t.Fatalf("the backup was dropped although the restore failed: %v", err)
	}
	// A copy this code cannot read is set aside, and the copy next to the state dir restores.
	_ = os.WriteFile(dnsUpstreamBackupFile(), []byte("{not json"), 0o600)
	uci.batches = nil
	if restored, err := restoreDnsmasqUpstreams(); err == nil || !restored || len(uci.batches) != 1 || uci.batches[0] != restoreUCI(bk, parseDnsmasqUpstreams(dhcpExportNeutralized)) {
		t.Fatalf("corrupt primary copy = %v, %v, batches %q", restored, err, uci.batches)
	}
	if _, err := os.Stat(dnsUpstreamBackupFile() + ".broken"); err != nil {
		t.Fatalf("the corrupt backup was not set aside: %v", err)
	}
	// No copy left at all: an instance the takeover left without any upstream is reopened - the
	// export shows two here (reopenDeadResolver). The kept second copy goes first.
	quietResolver(t)
	_ = os.Remove(dnsUpstreamBackupFiles()[1])
	uci.batches = nil
	restored, err = restoreDnsmasqUpstreams()
	if want := "delete dhcp.@dnsmasq[0].noresolv\ndelete dhcp.@dnsmasq[1].noresolv\ncommit dhcp\n"; err != nil || !restored || strings.Join(uci.batches, "|") != want {
		t.Fatalf("no backup left = %v, %v, batches %q", restored, err, uci.batches)
	}
}

// quietResolver points the resolver probe at no dnsmasq config at all, for one test.
func quietResolver(t *testing.T) {
	t.Helper()
	old := renderedDNSConfigs
	t.Cleanup(func() { renderedDNSConfigs = old })
	renderedDNSConfigs = func() []string { return nil }
}

// The backup is kept twice, in the state dir and next to it: a state dir replaced by an older
// config backup must not cost the restore (R3P, 2026-12-15: the router then resolved nothing).
func TestDNSUpstreamBackupKeepsASecondCopy(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TAILCOOP_STATE_DIR", filepath.Join(dir, "state"))
	bk := dnsmasqUpstreamBackup{Version: 1, Instances: parseDnsmasqUpstreams(dhcpExportFixture)}
	if err := writeDNSUpstreamBackup(bk); err != nil {
		t.Fatal(err)
	}
	primary, keep := dnsUpstreamBackupFiles()[0], dnsUpstreamBackupFiles()[1]
	if filepath.Dir(keep) == filepath.Dir(primary) || fileMode(t, keep) != 0o600 {
		t.Fatalf("second copy = %s (mode %o)", keep, fileMode(t, keep))
	}
	// The state dir is replaced: only the copy next to it is left, and it restores.
	if err := os.Remove(primary); err != nil {
		t.Fatal(err)
	}
	uci := &fakeUCI{exports: []string{dhcpExportNeutralized, dhcpExportFixture}}
	uci.install(t)
	restored, err := restoreDnsmasqUpstreams()
	if err != nil || !restored || len(uci.batches) != 1 || uci.batches[0] != restoreUCI(bk, parseDnsmasqUpstreams(dhcpExportNeutralized)) {
		t.Fatalf("restore from the second copy = %v, %v, batches %q", restored, err, uci.batches)
	}
	for _, p := range dnsUpstreamBackupFiles() {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s must be gone after the restore: %v", p, err)
		}
	}
	// A new takeover does not overwrite values that only survive as the second copy.
	if err := writeDNSUpstreamBackup(bk); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(primary); err != nil {
		t.Fatal(err)
	}
	uci = &fakeUCI{exports: []string{dhcpExportFixture, dhcpExportNeutralized}}
	uci.install(t)
	if _, err := neutralizeDnsmasqUpstreams(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(primary); !os.IsNotExist(err) {
		t.Fatalf("a new backup was written over the surviving copy's values: %v", err)
	}
}

// No backup is left but the export still shows the takeover's neutralisation: without the
// tunnel include dnsmasq resolves through nothing, so noresolv (what the takeover added) goes.
func TestRestoreWithoutAnyBackupReopensADeadResolver(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	quietResolver(t)
	uci := &fakeUCI{exports: []string{dhcpExportNeutralized}}
	uci.install(t)
	restored, err := restoreDnsmasqUpstreams()
	if want := "delete dhcp.@dnsmasq[0].noresolv\ndelete dhcp.@dnsmasq[1].noresolv\ncommit dhcp\n"; err != nil || !restored || strings.Join(uci.batches, "|") != want {
		t.Fatalf("restore = %v, %v, batches %q", restored, err, uci.batches)
	}
	// The admin's own setup is not ours: dnsmasq still has a server= from a conf-file it references.
	conf := filepath.Join(t.TempDir(), "rendered.conf")
	extra := filepath.Join(t.TempDir(), "extra.conf")
	if err := os.WriteFile(extra, []byte("server=127.0.0.1#5353\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, []byte("no-resolv\nconf-file="+extra+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	renderedDNSConfigs = func() []string { return []string{conf} }
	uci = &fakeUCI{exports: []string{dhcpExportNeutralized}}
	uci.install(t)
	if restored, err := restoreDnsmasqUpstreams(); err != nil || restored || len(uci.batches) != 0 {
		t.Fatalf("a resolver with the admin's own server was touched: %v, %v, batches %q", restored, err, uci.batches)
	}
	// A failed batch is reported, not swallowed.
	renderedDNSConfigs = func() []string { return nil }
	uci = &fakeUCI{exports: []string{dhcpExportNeutralized}, batchErr: errTest}
	uci.install(t)
	if restored, err := restoreDnsmasqUpstreams(); err == nil || restored {
		t.Fatalf("a failing uci batch was swallowed: %v, %v", restored, err)
	}
	// Nothing neutralised: nothing to do.
	uci = &fakeUCI{exports: []string{dhcpExportFixture}}
	uci.install(t)
	if restored, err := restoreDnsmasqUpstreams(); err != nil || restored {
		t.Fatalf("restore without a backup and nothing neutralised = %v, %v", restored, err)
	}
}

// OpenWrt's own rfc6761.conf and dhcpbogushostname.conf are full of `server=/name/` lines that
// send a name nowhere: they are no upstream. Counting them kept a dead resolver dead (R3P).
func TestResolverProbeIgnoresNameOnlyServerLines(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "rendered.conf")
	special := filepath.Join(dir, "rfc6761.conf")
	base := filepath.Join(dir, "base.conf")
	if err := os.WriteFile(special, []byte("server=/localhost/\nserver=/onion/\nserver=/test/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base, []byte("resolv-file=/tmp/resolv.conf\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The shape of the R3P's rendered config: the firmware's conf-files, the instance's conf-dir.
	if err := os.WriteFile(conf, []byte("conf-file="+base+"\nno-resolv\nconf-dir="+dir+"/cfg.d\nconf-file="+special+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := renderedDNSConfigs
	t.Cleanup(func() { renderedDNSConfigs = old })
	renderedDNSConfigs = func() []string { return []string{conf} }
	if resolverHasOwnServer() {
		t.Fatalf("name-only server lines counted as an upstream")
	}
	// An upstream behind a domain spec, or a plain one, counts - the admin's own setup.
	for _, line := range []string{"server=/lan/10.0.0.1\n", "server=127.0.0.1#5353\n"} {
		if err := os.WriteFile(special, []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
		if !resolverHasOwnServer() {
			t.Fatalf("%q is an upstream", line)
		}
	}
}

// The backup is written atomically with mode 0600 whatever the umask: the router loses power.
func TestWriteDNSUpstreamBackup(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", filepath.Join(t.TempDir(), "state"))
	bk := dnsmasqUpstreamBackup{Version: 1, Instances: parseDnsmasqUpstreams(dhcpExportFixture)}
	if err := writeDNSUpstreamBackup(bk); err != nil {
		t.Fatal(err)
	}
	if fileMode(t, dnsUpstreamBackupFile()) != 0o600 {
		t.Fatalf("mode = %o", fileMode(t, dnsUpstreamBackupFile()))
	}
	var back dnsmasqUpstreamBackup
	b, _ := os.ReadFile(dnsUpstreamBackupFile())
	if err := json.Unmarshal(b, &back); err != nil || len(back.Instances) != 2 || back.Instances[1].NoResolv != "1" {
		t.Fatalf("round trip = %s %v", b, err)
	}
	if _, err := os.Stat(dnsUpstreamBackupFile() + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temporary file left behind: %v", err)
	}
}

// restartService used to swallow every failure, so dnsApply was always "successful".
func TestRestartServiceReturnsTheFailure(t *testing.T) {
	dir := t.TempDir()
	old := initDir
	initDir = dir
	t.Cleanup(func() { initDir = old })
	if err := restartService("dnsmasq"); err != nil {
		t.Fatalf("no init script: nothing to restart, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dnsmasq"), []byte("#!/bin/sh\necho 'boom' >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := restartService("dnsmasq")
	if err == nil || !strings.Contains(err.Error(), "dnsmasq restart") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("restartService = %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dnsmasq"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := restartService("dnsmasq"); err != nil {
		t.Fatalf("restartService = %v", err)
	}
}

// ---- item 4: only tailcoop's own routes go at disconnect --------------------------------------

const routeTableFixture = "default via 192.168.1.1 dev pppoe-wan proto static \n" +
	"192.168.1.0/24 dev br-lan proto kernel scope link src 192.168.1.1 \n" +
	"10.0.0.0/8 via 10.10.10.1 dev br1 metric 3 \n" +
	"172.16.0.0/12 via 192.168.1.1 dev pppoe-wan \n" +
	"169.254.0.0/16 dev pppoe-wan proto kernel scope link src 169.254.9.9 linkdown \n"

func TestParseRouteTable(t *testing.T) {
	routes := parseRouteTable(routeTableFixture)
	if len(routes) != 5 {
		t.Fatalf("routes = %+v", routes)
	}
	if routes[3].Prefix != "172.16.0.0/12" || routes[3].Rest != "via 192.168.1.1 dev pppoe-wan" {
		t.Fatalf("172.16/12 = %+v", routes[3])
	}
	// linkdown is state, not configuration: it must not go back into `ip route replace`.
	if routes[4].Rest != "dev pppoe-wan proto kernel scope link src 169.254.9.9" {
		t.Fatalf("169.254/16 = %+v", routes[4])
	}
	if len(parseRouteTable("\n  \n")) != 0 {
		t.Fatalf("empty table")
	}
}

func TestPlanLanRoutes(t *testing.T) {
	g := parseRouteGet("1.1.1.1 via 192.168.1.1 dev pppoe-wan src 192.168.1.20")
	plan := planLanRoutes(routeTableFixture, g)
	if len(plan.Replace) != 4 || strings.Join(plan.Replace[0], " ") != "route replace 10.0.0.0/8 via 192.168.1.1 dev pppoe-wan" {
		t.Fatalf("Replace = %v", plan.Replace)
	}
	// Recorded: the admin's static route for 10/8 and the connected 169.254/16 the replace
	// displaces. Not recorded: 172.16/12, which already points exactly where tailcoop sends it
	// (a re-apply while connected), and everything that is not one of the four prefixes.
	if len(plan.Saved) != 2 || plan.Saved[0].Prefix != "10.0.0.0/8" || plan.Saved[0].Rest != "via 10.10.10.1 dev br1 metric 3" || plan.Saved[1].Prefix != "169.254.0.0/16" {
		t.Fatalf("Saved = %+v", plan.Saved)
	}
	// Without a gateway (on-link WAN): nothing is installed, nothing recorded.
	if plan := planLanRoutes(routeTableFixture, gw{}); len(plan.Replace) != 4 || len(plan.Saved) != 3 {
		t.Fatalf("plan without gateway = %+v", plan)
	}
}

func TestRouteIsInstalledBy(t *testing.T) {
	g := gw{via: "192.168.1.1", dev: "pppoe-wan"}
	cases := map[string]bool{
		"via 192.168.1.1 dev pppoe-wan":            true,
		"via 192.168.1.1 dev pppoe-wan metric 0":   true,
		"via 192.168.1.1 dev pppoe-wan proto boot": true,
		"via 192.168.1.2 dev pppoe-wan":            false,
		"via 192.168.1.1 dev br-lan":               false,
		"via 192.168.1.1 dev pppoe-wan metric 3":   false,
		"dev pppoe-wan":                            false,
	}
	for rest, want := range cases {
		if got := (routeSpec{Prefix: "10.0.0.0/8", Rest: rest}).isInstalledBy(g); got != want {
			t.Errorf("isInstalledBy(%q) = %v, want %v", rest, got, want)
		}
	}
	if !(routeSpec{Rest: "dev pppoe-wan"}).isInstalledBy(gw{dev: "pppoe-wan"}) {
		t.Fatalf("a route installed for an on-link WAN was not recognised")
	}
}

func TestTeardownRouteCommands(t *testing.T) {
	plan := planLanRoutes(routeTableFixture, parseRouteGet("1.1.1.1 via 192.168.1.1 dev pppoe-wan"))
	rec := routeRecord{Via: "192.168.1.1", Dev: "pppoe-wan", Saved: plan.Saved}
	del, restore := teardownRouteCommands(rec)
	// The delete carries via and dev: a route someone else put there meanwhile is left alone.
	if len(del) != 4 || strings.Join(del[0], " ") != "route del 10.0.0.0/8 via 192.168.1.1 dev pppoe-wan" {
		t.Fatalf("del = %v", del)
	}
	if len(restore) != 2 || strings.Join(restore[0], " ") != "route replace 10.0.0.0/8 via 10.10.10.1 dev br1 metric 3" ||
		strings.Join(restore[1], " ") != "route replace 169.254.0.0/16 dev pppoe-wan proto kernel scope link src 169.254.9.9" {
		t.Fatalf("restore = %v", restore)
	}
}

func TestRouteRecordRoundTrip(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir()) // the record lives in tmpfs on the router
	if _, ok := loadRouteRecord(); ok {
		t.Fatalf("no record yet")
	}
	plan := planLanRoutes(routeTableFixture, parseRouteGet("1.1.1.1 via 192.168.1.1 dev pppoe-wan"))
	if err := saveRouteRecord(routeRecord{Via: "192.168.1.1", Dev: "pppoe-wan", Saved: plan.Saved}); err != nil {
		t.Fatal(err)
	}
	rec, ok := loadRouteRecord()
	if !ok || rec.Dev != "pppoe-wan" || rec.Via != "192.168.1.1" || len(rec.Saved) != 2 {
		t.Fatalf("loadRouteRecord = %+v, %v", rec, ok)
	}
	if fileMode(t, routeRecordFile()) != 0o600 {
		t.Fatalf("record mode = %o", fileMode(t, routeRecordFile()))
	}
	if err := os.WriteFile(routeRecordFile(), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadRouteRecord(); ok {
		t.Fatalf("a corrupt record must not count")
	}
	// The teardown takes the record (so a later cleanup does not repeat it).
	if err := saveRouteRecord(routeRecord{Dev: "pppoe-wan"}); err != nil {
		t.Fatal(err)
	}
	rec2, ok := takeRouteRecord()
	if !ok || rec2.Dev != "pppoe-wan" {
		t.Fatalf("takeRouteRecord = %+v, %v", rec2, ok)
	}
	if _, err := os.Stat(routeRecordFile()); !os.IsNotExist(err) {
		t.Fatalf("takeRouteRecord left the record: %v", err)
	}
	if _, ok := takeRouteRecord(); ok {
		t.Fatal("a second take found a record")
	}
}

// routeRecorder replaces the `ip` execution: the host's `ip` is never run from a unit test
// (iproute2mac is a sudo wrapper; as root on Linux it would change the real table).
type routeRecorder struct {
	calls [][]string
	fail  string // arguments (joined) whose execution fails
}

func (r *routeRecorder) install(t *testing.T, table string) {
	t.Helper()
	oldExec, oldSnap := routeExec, routeTableSnapshot
	t.Cleanup(func() { routeExec, routeTableSnapshot = oldExec, oldSnap })
	routeTableSnapshot = func() string { return table }
	routeExec = func(args ...string) error {
		r.calls = append(r.calls, args)
		if strings.Join(args, " ") == r.fail {
			return errTest
		}
		return nil
	}
}

func joined(calls [][]string) []string {
	out := make([]string, len(calls))
	for i, c := range calls {
		out[i] = strings.Join(c, " ")
	}
	return out
}

// installLanRoutes → removeLanRoutes end to end through the hooks: the replace commands, the
// record, and a teardown that deletes exactly those routes and puts the admin's back.
func TestInstallAndRemoveLanRoutesThroughHooks(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	rec := &routeRecorder{}
	rec.install(t, routeTableFixture)
	g := parseRouteGet("1.1.1.1 via 192.168.1.1 dev pppoe-wan src 192.168.1.20")
	if err := installLanRoutes(g); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"route replace 10.0.0.0/8 via 192.168.1.1 dev pppoe-wan",
		"route replace 172.16.0.0/12 via 192.168.1.1 dev pppoe-wan",
		"route replace 192.168.0.0/16 via 192.168.1.1 dev pppoe-wan",
		"route replace 169.254.0.0/16 via 192.168.1.1 dev pppoe-wan",
	}
	if got := joined(rec.calls); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("install = %q", got)
	}
	// A second install while connected (maintain loop): the table now shows tailcoop's routes,
	// nothing new is recorded, and the admin's routes from the first install are kept.
	rec.calls = nil
	after := "default via 192.168.1.1 dev pppoe-wan \n" + strings.Join(want[1:], " \n") + " \n10.0.0.0/8 via 192.168.1.1 dev pppoe-wan \n"
	routeTableSnapshot = func() string { return after }
	if err := installLanRoutes(g); err != nil {
		t.Fatal(err)
	}
	if len(rec.calls) != 4 {
		t.Fatalf("re-install = %q", joined(rec.calls))
	}
	if r, ok := loadRouteRecord(); !ok || len(r.Saved) != 2 || r.Saved[0].Prefix != "10.0.0.0/8" {
		t.Fatalf("record after re-install = %+v", r)
	}
	// Teardown: four deletes with via/dev, then the two recorded routes back.
	rec.calls = nil
	removeLanRoutes()
	want = []string{
		"route del 10.0.0.0/8 via 192.168.1.1 dev pppoe-wan",
		"route del 172.16.0.0/12 via 192.168.1.1 dev pppoe-wan",
		"route del 192.168.0.0/16 via 192.168.1.1 dev pppoe-wan",
		"route del 169.254.0.0/16 via 192.168.1.1 dev pppoe-wan",
		"route replace 10.0.0.0/8 via 10.10.10.1 dev br1 metric 3",
		"route replace 169.254.0.0/16 dev pppoe-wan proto kernel scope link src 169.254.9.9",
	}
	if got := joined(rec.calls); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("teardown = %q", got)
	}
	if _, ok := loadRouteRecord(); ok {
		t.Fatal("the record survived the teardown")
	}
	// A failing restore is reported, the teardown still finishes, and a second teardown has
	// nothing left to do.
	_ = saveRouteRecord(routeRecord{Via: "192.168.1.1", Dev: "pppoe-wan", Saved: []routeSpec{{Prefix: "10.0.0.0/8", Rest: "via 10.10.10.1 dev br1"}}})
	rec.calls = nil
	rec.fail = "route replace 10.0.0.0/8 via 10.10.10.1 dev br1"
	removeLanRoutes()
	if len(rec.calls) != 5 {
		t.Fatalf("teardown with a failing restore = %q", joined(rec.calls))
	}
	rec.calls = nil
	removeLanRoutes()
	if len(rec.calls) != 0 {
		t.Fatalf("a second teardown ran commands: %q", joined(rec.calls))
	}
}

// ---- item 5: conntrack flush and the flow-offloading doctor check ---------------------------

func TestConntrackFlush(t *testing.T) {
	missing := func(string) (string, error) { return "", errTest }
	present := func(string) (string, error) { return "/usr/sbin/conntrack", nil }
	if ran, err := conntrackFlush(missing, func() error { t.Fatal("must not run"); return nil }); ran || err != nil {
		t.Fatalf("without conntrack = %v, %v", ran, err)
	}
	if ran, err := conntrackFlush(present, func() error { return nil }); !ran || err != nil {
		t.Fatalf("with conntrack = %v, %v", ran, err)
	}
	if ran, err := conntrackFlush(present, func() error { return errTest }); !ran || err == nil {
		t.Fatalf("a failing flush = %v, %v", ran, err)
	}
}

func TestFlowOffloadCheck(t *testing.T) {
	cases := []struct {
		sw, hw string
		ok     bool
		want   string
	}{
		{"", "", true, "Off"},
		{"0", "false", true, "Off"},
		{"1", "", false, "Software offloading"},
		{"true", "0", false, "Software offloading"},
		{"", "1", false, "Hardware offloading"},
		{"1", "on", false, "Hardware offloading"},
	}
	setUILang("en")
	t.Cleanup(func() { setUILang("zh") })
	for _, c := range cases {
		got := flowOffloadCheck(c.sw, c.hw)
		if got.OK != c.ok || !strings.Contains(got.Detail, c.want) || got.Name == "" {
			t.Errorf("flowOffloadCheck(%q,%q) = %+v", c.sw, c.hw, got)
		}
		if c.ok != (got.Detail == "Off") {
			t.Errorf("flowOffloadCheck(%q,%q) detail %q", c.sw, c.hw, got.Detail)
		}
	}
	// Not OpenWrt (the build host): no extra checks for the doctor.
	if cs := ExtraDoctorChecks(); cs != nil {
		t.Fatalf("ExtraDoctorChecks on a non-OpenWrt platform = %+v", cs)
	}
}

// ---- item 1: firewall zone removal ------------------------------------------------------------

const firewallExportFixture = "package firewall\n\nconfig defaults\n\toption input 'ACCEPT'\n\toption output 'ACCEPT'\n\n" +
	"config zone 'lan'\n\toption name 'lan'\n\toption input 'ACCEPT'\n\n" +
	"config zone 'tailcoop'\n\toption name 'tailcoop'\n\toption input 'REJECT'\n\toption output 'ACCEPT'\n\toption forward 'REJECT'\n" +
	"\toption masq '1'\n\toption mtu_fix '1'\n\tlist device 'tailcoop0'\n\n" +
	"config forwarding\n\toption src 'lan'\n\toption dest 'wan'\n\n" +
	"config forwarding 'tailcoop_lan'\n\toption src 'lan'\n\toption dest 'tailcoop'\n\n" +
	"config forwarding 'cfg0a1b2c'\n\toption src 'tailcoop'\n\toption dest 'wan'\n"

func TestFirewallSectionsToRemove(t *testing.T) {
	got := firewallSectionsToRemove(firewallExportFixture, true)
	if strings.Join(got, ",") != "tailcoop,tailcoop_lan,cfg0a1b2c" {
		t.Fatalf("sections = %v", got)
	}
	// The zone is not ours (an admin's zone that happens to carry the section name): only
	// tailcoop_lan, our forwarding by name, goes; the admin's forwardings to their zone stay.
	if got := firewallSectionsToRemove(firewallExportFixture, false); strings.Join(got, ",") != "tailcoop_lan" {
		t.Fatalf("sections without the zone = %v", got)
	}
	if got := firewallSectionsToRemove("config zone 'wan'\n\tconfig forwarding\n\toption src 'lan'\n\toption dest 'wan'\n", true); strings.Join(got, ",") != "tailcoop" {
		t.Fatalf("sections without forwardings = %v", got)
	}
}

// fakeInitDir points initDir at a directory whose scripts record the action they were run with.
func fakeInitDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := initDir
	initDir = dir
	t.Cleanup(func() { initDir = old })
	return dir
}

func TestFirewallRemove(t *testing.T) {
	dir := fakeInitDir(t)
	marker := filepath.Join(dir, "reloaded")
	if err := os.WriteFile(filepath.Join(dir, "firewall"), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	uci := &fakeUCI{
		exports: []string{firewallExportFixture},
		gets:    map[string]string{"firewall.tailcoop.name": "tailcoop"},
		types:   map[string]string{"firewall.tailcoop": "zone"},
	}
	uci.batchHook = func(script string) {
		if strings.Contains(script, "delete firewall.tailcoop\n") {
			uci.types["firewall.tailcoop"] = "" // what uci does with the batch
		}
	}
	uci.install(t)
	if err := firewallRemove(); err != nil {
		t.Fatal(err)
	}
	if len(uci.batches) != 1 || uci.batches[0] != "delete firewall.tailcoop\ndelete firewall.tailcoop_lan\ndelete firewall.cfg0a1b2c\ncommit firewall\n" {
		t.Fatalf("batches = %q", uci.batches)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("fw4 was not reloaded: %v", err)
	}
	// A zone that survived the batch (uci batch never reports a failed command) is an error:
	// from here on the batch "runs" but nothing changes.
	uci.batchHook = func(string) {}
	uci.types["firewall.tailcoop"] = "zone"
	uci.batches = nil
	if err := firewallRemove(); err == nil {
		t.Fatal("a surviving zone was not reported")
	}
	// Nothing of tailcoop's in the config: no batch, no reload, no error.
	uci.types = map[string]string{}
	uci.batches = nil
	_ = os.Remove(marker)
	uci.exports = []string{"config zone 'lan'\n\toption name 'lan'\n"}
	if err := firewallRemove(); err != nil || len(uci.batches) != 0 {
		t.Fatalf("firewallRemove with nothing to do = %v, %q", err, uci.batches)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("fw4 was reloaded although nothing changed")
	}
	// The daemon's stop hook is reachable through the platform: install.go looks for it.
	var hook interface{ FirewallRemove() error } = (*openwrtPlatform)(nil)
	if hook == nil {
		t.Fatal("openwrtPlatform does not implement FirewallRemove() error")
	}
}

func TestWriteIfChanged(t *testing.T) {
	p := filepath.Join(t.TempDir(), "conf")
	if changed, err := writeIfChanged(p, []byte("a\n"), 0o644); err != nil || !changed {
		t.Fatalf("first write = %v, %v", changed, err)
	}
	if changed, err := writeIfChanged(p, []byte("a\n"), 0o644); err != nil || changed {
		t.Fatalf("unchanged write = %v, %v", changed, err)
	}
	if changed, err := writeIfChanged(p, []byte("b\n"), 0o644); err != nil || !changed {
		t.Fatalf("changed write = %v, %v", changed, err)
	}
}
