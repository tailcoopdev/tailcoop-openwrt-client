// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// Complete DNS takeover on OpenWrt (hard_net_dns.go).
//
// The include in every dnsmasq conf-dir (netopenwrt.go) names the tunnel resolvers, but dnsmasq
// also reads what the uci dhcp config rendered into its main config: a `list server` the admin
// entered in LuCI ("DNS forwardings"), or the resolv.conf WAN handed over, stays an upstream next
// to ours and is queried too - lookups left the tunnel while it showed "connected" (R3P,
// 2026-12). So while connected the upstream settings of every dnsmasq instance are neutralised
// in uci (noresolv=1, no server list), after their original values were written to
// <state>/dnsmasq-uci.json (0600, fsynced) and once more next to the state dir. DNSRestore puts
// them back from those files, which is what repairs a crash or a power loss: daemonStart calls
// DNSRestore before anything else, and the package's prerm goes through the daemon's own
// teardown. Should no copy be left at all, an instance the takeover left without any upstream
// is reopened (reopenDeadResolver): the router must never end up resolving through nothing.
//
// Anonymous uci sections are addressed by position (@dnsmasq[0]): uci derives their generated
// names (cfg01411c) from a hash of the section's options, so the name changes the moment the
// commit that neutralises the instance lands. `uci batch` keeps going after a failed command
// and always exits 0 (uci cli.c uci_batch), so every batch is built from a fresh export with
// commands that cannot fail, and the result is read back and verified.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// validateDNS keeps the entries that are literal IP addresses (trimmed) and drops the rest with
// a log line. The list comes from the server and ends up in dnsmasq config: an entry such as
// "1.1.1.1\nconf-file=/etc/evil" would inject a config line. Every renderer goes through here.
func validateDNS(dns []string) []string {
	out := make([]string, 0, len(dns))
	for _, d := range dns {
		d = strings.TrimSpace(d)
		if net.ParseIP(d) == nil {
			if d != "" {
				logf("dns: ignoring server %q: not an IP address", d)
			}
			continue
		}
		out = append(out, d)
	}
	return out
}

// writeIfChanged writes the file only when its content differs; true when it did.
func writeIfChanged(path string, data []byte, mode os.FileMode) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return false, nil
	}
	return true, os.WriteFile(path, data, mode)
}

// uciExport returns `uci -S -n export <config>` ("" when uci or the config is missing).
func uciExport(config string) string {
	uci, err := exec.LookPath("uci")
	if err != nil {
		return ""
	}
	out, err := exec.Command(uci, "-S", "-n", "export", config).Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// uciGet returns `uci -q get <expr>` trimmed ("" when unset).
func uciGet(expr string) string {
	out, err := exec.Command("uci", "-q", "get", expr).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// uciAccess is the uci access of the DNS takeover and of the firewall removal: export, batch,
// get and the type of a section. uciOps is what the code calls; tests swap it for an in-memory
// uci (the build host has no uci).
type uciAccess struct {
	available   func() bool
	export      func(config string) string
	batch       func(script string) error
	get         func(expr string) string
	sectionType func(config, section string) string
}

func uciAvailable() bool {
	_, err := exec.LookPath("uci")
	return err == nil
}

var uciOps = uciAccess{available: uciAvailable, export: uciExport, batch: uciBatch, get: uciGet, sectionType: uciSectionType}

// uciValue reads the value of an `option x 'v'` / `list x 'v'` export line after prefix.
func uciValue(line, prefix string) string {
	v := strings.TrimSpace(strings.TrimPrefix(line, prefix))
	if len(v) >= 2 && (v[0] == '\'' || v[0] == '"') && v[len(v)-1] == v[0] {
		v = v[1 : len(v)-1]
	}
	return strings.ReplaceAll(strings.ReplaceAll(v, `'\''`, `'`), `''`, `'`)
}

// uciQuote quotes a value for a uci command line (shell-like parsing, no shell involved):
// single quotes unless the value has one, then double quotes.
func uciQuote(v string) string {
	if !strings.Contains(v, "'") {
		return "'" + v + "'"
	}
	if !strings.ContainsAny(v, "\"\\$\n") {
		return `"` + v + `"`
	}
	return "'" + strings.ReplaceAll(v, "'", "") + "'"
}

// dnsmasqUpstream is the upstream-relevant part of one dnsmasq instance of uci dhcp.
type dnsmasqUpstream struct {
	// Index is the position among the dnsmasq sections: the uci reference @dnsmasq[Index]
	// survives option changes, the generated cfg… names do not.
	Index int `json:"index"`
	// Name is the section name of the export (diagnostics only).
	Name string `json:"name"`
	// NoResolvSet/NoResolv: option noresolv was present with that value.
	NoResolvSet bool   `json:"noresolv_set"`
	NoResolv    string `json:"noresolv,omitempty"`
	// Servers: the `list server` entries.
	Servers []string `json:"servers,omitempty"`
}

func (u dnsmasqUpstream) ref() string { return fmt.Sprintf("@dnsmasq[%d]", u.Index) }

func uciOn(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

// neutralised: the instance resolves through nothing but the conf-dir include.
func (u dnsmasqUpstream) neutralised() bool {
	return u.NoResolvSet && uciOn(u.NoResolv) && len(u.Servers) == 0
}

// same: the two descriptions agree on what matters for the restore.
func (u dnsmasqUpstream) same(o dnsmasqUpstream) bool {
	if u.NoResolvSet != o.NoResolvSet || (u.NoResolvSet && u.NoResolv != o.NoResolv) {
		return false
	}
	return strings.Join(u.Servers, "\n") == strings.Join(o.Servers, "\n")
}

// dnsmasqUpstreamBackup is the file <state>/dnsmasq-uci.json: the pre-takeover upstream settings
// of every dnsmasq instance. Version 1.
type dnsmasqUpstreamBackup struct {
	Version   int               `json:"version"`
	Instances []dnsmasqUpstream `json:"instances"`
}

const dnsUpstreamBackupVersion = 1

// dnsUpstreamBackupFile is where the pre-takeover settings live while connected.
func dnsUpstreamBackupFile() string { return dnsUpstreamBackupFiles()[0] }

// dnsUpstreamBackupFiles: the backup is kept twice, in the state dir and next to it. The uci
// change it undoes lives in /etc/config/dhcp, outside both: a state dir replaced by an older
// config backup must not leave dnsmasq with no upstream at all (R3P, 2026-12-15 - the router
// resolved nothing until noresolv was deleted by hand).
func dnsUpstreamBackupFiles() []string {
	dir := strings.TrimSuffix(stateDir(), "/")
	return []string{filepath.Join(dir, "dnsmasq-uci.json"), dir + "-dnsmasq-uci.json"}
}

func dnsUpstreamBackupExists() bool {
	for _, p := range dnsUpstreamBackupFiles() {
		if fileExists(p) {
			return true
		}
	}
	return false
}

// parseDnsmasqUpstreams reads the upstream options of every dnsmasq instance out of
// `uci -S -n export dhcp` (the format dnsmasqConfDirs reads as well).
func parseDnsmasqUpstreams(uciExport string) []dnsmasqUpstream {
	var out []dnsmasqUpstream
	inDnsmasq := false
	for _, line := range strings.Split(uciExport, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "config "):
			f := strings.Fields(line)
			inDnsmasq = len(f) >= 2 && f[1] == "dnsmasq"
			if inDnsmasq {
				u := dnsmasqUpstream{Index: len(out)}
				if len(f) >= 3 {
					u.Name = strings.Trim(f[2], `'"`)
				}
				out = append(out, u)
			}
		case !inDnsmasq:
		case strings.HasPrefix(line, "option noresolv "):
			out[len(out)-1].NoResolvSet, out[len(out)-1].NoResolv = true, uciValue(line, "option noresolv ")
		case strings.HasPrefix(line, "list server "):
			if v := uciValue(line, "list server "); v != "" {
				u := &out[len(out)-1]
				u.Servers = append(u.Servers, v)
			}
		}
	}
	return out
}

func currentDnsmasqUpstreams() []dnsmasqUpstream { return parseDnsmasqUpstreams(uciOps.export("dhcp")) }

// neutralizeUCI is the `uci batch` that switches every instance's own upstream off: noresolv=1
// and no server list. Only options not already in that state are touched, so the batch (which
// reports nothing) carries nothing that can fail.
func neutralizeUCI(instances []dnsmasqUpstream) string {
	var sb strings.Builder
	for _, u := range instances {
		if !(u.NoResolvSet && uciOn(u.NoResolv)) {
			fmt.Fprintf(&sb, "set dhcp.%s.noresolv='1'\n", u.ref())
		}
		if len(u.Servers) > 0 {
			fmt.Fprintf(&sb, "delete dhcp.%s.server\n", u.ref())
		}
	}
	if sb.Len() > 0 {
		sb.WriteString("commit dhcp\n")
	}
	return sb.String()
}

// restoreUCI is the `uci batch` that puts the backed-up values back into the instances that
// still exist (current: the export read just before). A delete is only issued for an option
// the export shows, so the batch cannot fail on a vanished entry. Instances the admin gave a
// name are matched by that name; anonymous ones by position.
func restoreUCI(bk dnsmasqUpstreamBackup, current []dnsmasqUpstream) string {
	var sb strings.Builder
	for _, b := range bk.Instances {
		cur := matchingInstance(b, current)
		if cur == nil {
			continue
		}
		switch {
		case b.NoResolvSet:
			fmt.Fprintf(&sb, "set dhcp.%s.noresolv=%s\n", b.ref(), uciQuote(b.NoResolv))
		case cur.NoResolvSet:
			fmt.Fprintf(&sb, "delete dhcp.%s.noresolv\n", b.ref())
		}
		if len(b.Servers) > 0 {
			if len(cur.Servers) > 0 {
				fmt.Fprintf(&sb, "delete dhcp.%s.server\n", b.ref())
			}
			for _, s := range b.Servers {
				fmt.Fprintf(&sb, "add_list dhcp.%s.server=%s\n", b.ref(), uciQuote(s))
			}
		}
	}
	if sb.Len() > 0 {
		sb.WriteString("commit dhcp\n")
	}
	return sb.String()
}

// matchingInstance finds the current instance a backup entry refers to.
func matchingInstance(b dnsmasqUpstream, current []dnsmasqUpstream) *dnsmasqUpstream {
	for i := range current {
		if current[i].Index != b.Index {
			continue
		}
		if !strings.HasPrefix(b.Name, "cfg") && b.Name != "" && current[i].Name != b.Name {
			return nil // a named section moved: not ours to rewrite
		}
		return &current[i]
	}
	return nil
}

// unrestored lists the backup entries whose instance still differs from the backup.
func unrestored(bk dnsmasqUpstreamBackup, current []dnsmasqUpstream) []string {
	var out []string
	for _, b := range bk.Instances {
		if cur := matchingInstance(b, current); cur != nil && !b.same(*cur) {
			out = append(out, b.ref())
		}
	}
	return out
}

// needsNeutralizing lists the instances that still carry an upstream of their own.
func needsNeutralizing(instances []dnsmasqUpstream) []string {
	var out []string
	for _, u := range instances {
		if !u.neutralised() {
			out = append(out, u.ref())
		}
	}
	return out
}

// neutralizeDnsmasqUpstreams backs up (once) and switches off the instances' own upstreams;
// true when uci was changed. A backup is written before anything is touched and never
// overwritten while it exists, so the values of the first connect are the ones restored.
func neutralizeDnsmasqUpstreams() (bool, error) {
	instances := currentDnsmasqUpstreams()
	if len(needsNeutralizing(instances)) == 0 {
		return false, nil
	}
	if !dnsUpstreamBackupExists() {
		bk := dnsmasqUpstreamBackup{Version: dnsUpstreamBackupVersion, Instances: instances}
		if err := writeDNSUpstreamBackup(bk); err != nil {
			return false, fmt.Errorf("dns: backing up the dnsmasq upstream settings: %w", err)
		}
		logf("dns: dnsmasq upstream settings of %d instance(s) backed up to %s", len(instances), dnsUpstreamBackupFile())
	}
	if err := uciOps.batch(neutralizeUCI(instances)); err != nil {
		return false, fmt.Errorf("dns: uci batch (dhcp upstream): %w", err)
	}
	if left := needsNeutralizing(currentDnsmasqUpstreams()); len(left) > 0 {
		return true, fmt.Errorf("dns: dhcp instances %v keep their own upstream servers", left)
	}
	return true, nil
}

// restoreDnsmasqUpstreams puts the backed-up upstream settings back and drops the backup; false
// when there was nothing to restore. The backup stays (and the error says why) when uci could
// not be put back, so the next daemon start tries again.
func restoreDnsmasqUpstreams() (bool, error) {
	bk, path, readErr := readDNSUpstreamBackup()
	if path == "" {
		// No readable copy is left: the instance still shows the takeover's neutralisation.
		repaired, err := reopenDeadResolver(currentDnsmasqUpstreams())
		switch {
		case readErr != nil && err != nil:
			return repaired, fmt.Errorf("%v; %v", readErr, err)
		case readErr != nil:
			return repaired, readErr
		}
		return repaired, err
	}
	script := restoreUCI(bk, currentDnsmasqUpstreams())
	if script != "" {
		if err := uciOps.batch(script); err != nil {
			return false, fmt.Errorf("dns: uci batch (restore dhcp): %w", err)
		}
		if left := unrestored(bk, currentDnsmasqUpstreams()); len(left) > 0 {
			return true, fmt.Errorf("dns: dhcp instances %v still differ from the backup", left)
		}
		logf("dns: dnsmasq upstream settings restored from %s", path)
	}
	var err error
	for _, p := range dnsUpstreamBackupFiles() {
		if e := os.Remove(p); e != nil && !errors.Is(e, os.ErrNotExist) {
			err = fmt.Errorf("dns: removing %s: %w", p, e)
		}
	}
	return true, err
}

// readDNSUpstreamBackup returns the backup from the first of its copies that exists and parses
// (path "" when none does). A copy this code cannot read is set aside as .broken.
func readDNSUpstreamBackup() (dnsmasqUpstreamBackup, string, error) {
	var firstErr error
	for _, p := range dnsUpstreamBackupFiles() {
		b, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			firstErr = err
			continue
		}
		var bk dnsmasqUpstreamBackup
		if err := json.Unmarshal(b, &bk); err != nil {
			firstErr = setAsideBrokenBackup(p, err)
			continue
		}
		if bk.Version != dnsUpstreamBackupVersion {
			firstErr = setAsideBrokenBackup(p, fmt.Errorf("unsupported backup version %d", bk.Version))
			continue
		}
		return bk, p, nil
	}
	return dnsmasqUpstreamBackup{}, "", firstErr
}

// renderedDNSConfigs lists the dnsmasq configs the init script rendered (/var/etc/dnsmasq.conf*).
// A var so tests can supply them; the build host has no dnsmasq.
var renderedDNSConfigs = func() []string {
	files, _ := filepath.Glob("/var/etc/dnsmasq.conf*")
	return files
}

// resolverHasOwnServer tells whether dnsmasq still resolves through a server= of the admin's
// own: one in a rendered config, or in a file / directory that config references (conf-file=,
// conf-dir=, servers-file=). A referenced config that cannot be read may hold anything, so it
// counts as a yes: what follows is not ours to touch then.
func resolverHasOwnServer() bool {
	seen := map[string]bool{}
	var scan func(path string, depth int) bool
	scan = func(path string, depth int) bool {
		if depth > 2 || seen[path] {
			return false
		}
		seen[path] = true
		b, err := os.ReadFile(path)
		if err != nil {
			return depth > 0
		}
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(line, "server="):
				if serverLineNamesUpstream(line) {
					return true
				}
			case strings.HasPrefix(line, "conf-file="):
				if scan(strings.TrimPrefix(line, "conf-file="), depth+1) {
					return true
				}
			case strings.HasPrefix(line, "servers-file="):
				if scan(strings.TrimPrefix(line, "servers-file="), depth+1) {
					return true
				}
			case strings.HasPrefix(line, "conf-dir="):
				files, _ := filepath.Glob(strings.TrimPrefix(line, "conf-dir=") + "/*")
				for _, f := range files {
					if scan(f, depth+1) {
						return true
					}
				}
			}
		}
		return false
	}
	for _, f := range renderedDNSConfigs() {
		if scan(f, 0) {
			return true
		}
	}
	return false
}

// serverLineNamesUpstream: `server=1.1.1.1`, `server=127.0.0.1#5353` and `server=/lan/10.0.0.1`
// name an upstream; `server=/localhost/` only sends a name nowhere. OpenWrt's own
// rfc6761.conf and dhcpbogushostname.conf are full of those, and counting them kept a dead
// resolver dead (R3P, 2026-12-15).
func serverLineNamesUpstream(line string) bool {
	rest := strings.TrimPrefix(line, "server=")
	for strings.HasPrefix(rest, "/") { // zero or more /domain/ prefixes
		i := strings.IndexByte(rest[1:], '/')
		if i < 0 {
			return false
		}
		rest = rest[i+2:]
	}
	return rest != ""
}

// reopenDeadResolver is what is left when no backup exists: an instance the takeover switched
// to noresolv without a server of its own resolves through nothing once the tunnel include is
// gone. noresolv is what the takeover added, so it is dropped (the firmware default: dnsmasq
// uses the resolv.conf WAN handed over). Forwardings that were in the lost backup cannot be
// brought back; the log line says so. An instance that still has servers, or a dnsmasq whose
// configs carry a server= from elsewhere, is the admin's own setup and is left alone.
func reopenDeadResolver(instances []dnsmasqUpstream) (bool, error) {
	var dead []string
	var sb strings.Builder
	for _, u := range instances {
		if u.neutralised() {
			dead = append(dead, u.ref())
			fmt.Fprintf(&sb, "delete dhcp.%s.noresolv\n", u.ref())
		}
	}
	if len(dead) == 0 || resolverHasOwnServer() {
		return false, nil
	}
	sb.WriteString("commit dhcp\n")
	if err := uciOps.batch(sb.String()); err != nil {
		return false, fmt.Errorf("dns: no backup of the dnsmasq upstream settings and no server left on %v; uci batch: %w", dead, err)
	}
	logf("dns: no backup of the dnsmasq upstream settings; %v had no upstream left: noresolv removed"+
		" (DNS forwardings entered before the takeover were in that backup - re-enter them if there were any)", dead)
	return true, nil
}

// setAsideBrokenBackup renames a backup this code cannot read to <path>.broken: kept for
// inspection, out of the way of every later restore, and uci is left untouched.
func setAsideBrokenBackup(path string, cause error) error {
	_ = os.Rename(path, path+".broken")
	return fmt.Errorf("dns: %s: %w", path, cause)
}

// writeDNSUpstreamBackup writes both copies atomically (tmp + rename) with mode 0600 and fsync:
// the router has no RTC and loses power; a half-written file must never pass for a backup.
// The copy next to the state dir is a safety net: it is only reported when it cannot be written.
func writeDNSUpstreamBackup(bk dnsmasqUpstreamBackup) error {
	b, err := json.MarshalIndent(bk, "", "  ")
	if err != nil {
		return err
	}
	files := dnsUpstreamBackupFiles()
	if err := writePrivateFileSync(files[0], b); err != nil {
		return err
	}
	if err := writePrivateFileSync(files[1], b); err != nil {
		logf("dns: second copy of the dnsmasq upstream backup (%s): %v", files[1], err)
	}
	return nil
}

// writePrivateFileSync writes data to path (0600) through path.tmp, fsync and rename.
func writePrivateFileSync(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(append(data, '\n')); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
