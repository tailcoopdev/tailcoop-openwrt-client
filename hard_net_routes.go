// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// LAN exclusion routes that belong to tailcoop, and only those (hard_net_routes.go).
//
// configureNetwork routes 10/8, 172.16/12, 192.168/16 and 169.254/16 via the physical gateway so
// LAN traffic stays direct while the split routes send everything else through the TUN. It used
// to `route replace` those prefixes and `route del` them on disconnect - which also took away a
// static route the admin had for exactly one of them (`10.0.0.0/8 via 10.10.10.1` on a second
// LAN, say): replaced on connect, deleted on disconnect. Now the install is planned from a
// snapshot of the IPv4 table: routes of the admin for exactly these prefixes are recorded before
// they are displaced, and teardown deletes only the route tailcoop installed (matched by via and
// dev) and puts the recorded ones back. The record lives in /tmp so a daemon that died without
// cleaning up (SIGKILL, OOM) is still undone by `tailcoop cleanup`; a reboot clears both the
// routes and the record. The planning is pure (planLanRoutes / teardownRouteCommands, tested
// below); nothing here runs `ip` in unit tests.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common/lanroutes"
)

// routeSpec is one line of `ip -o -4 route show`: the prefix, and the rest of the line, which is
// exactly the argument list `ip route replace <prefix> <rest>` takes.
type routeSpec struct {
	Prefix string `json:"prefix"`
	Rest   string `json:"rest"`
}

// parseRouteTable splits `ip -o -4 route show` output into routeSpecs (one route per line).
func parseRouteTable(table string) []routeSpec {
	var out []routeSpec
	for _, line := range strings.Split(table, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), f[0]))
		if rest = cleanRouteRest(rest); rest == "" {
			continue
		}
		out = append(out, routeSpec{Prefix: f[0], Rest: rest})
	}
	return out
}

// cleanRouteRest drops what `ip route show` prints as state rather than configuration
// (linkdown / linkup flags), so the line can be fed back to `ip route replace`.
func cleanRouteRest(rest string) string {
	f := strings.Fields(rest)
	out := make([]string, 0, len(f))
	for _, x := range f {
		if x == "linkdown" || x == "linkup" {
			continue
		}
		out = append(out, x)
	}
	return strings.Join(out, " ")
}

// routePath is the forwarding part of a route line.
type routePath struct{ via, dev, metric string }

// pathOf parses via / dev / metric out of a route's attribute list.
func pathOf(rest string) routePath {
	var p routePath
	f := strings.Fields(rest)
	for i := 0; i+1 < len(f); i += 2 {
		switch f[i] {
		case "via":
			p.via = f[i+1]
		case "dev":
			p.dev = f[i+1]
		case "metric":
			p.metric = f[i+1]
		}
	}
	return p
}

// isInstalledBy reports whether a route line is the one tailcoop installs for the prefix:
// same gateway and device, no metric of its own.
func (r routeSpec) isInstalledBy(g gw) bool {
	p := pathOf(r.Rest)
	return p.via == g.via && p.dev == g.dev && (p.metric == "" || p.metric == "0")
}

// lanRoutePlan is what one configureNetwork pass does with the LAN exclusions.
type lanRoutePlan struct {
	// Replace: `ip route replace <prefix> via <gw> dev <dev>` argument lists.
	Replace [][]string
	// Saved: routes that were there for exactly these prefixes and are not tailcoop's own -
	// displaced by Replace, restored by teardown.
	Saved []routeSpec
}

// planLanRoutes plans the exclusion routes from a snapshot of the IPv4 table. A route that
// already points exactly where tailcoop would send it is tailcoop's own (a re-apply while
// connected) and is not recorded as the admin's.
func planLanRoutes(table string, g gw) lanRoutePlan {
	var p lanRoutePlan
	routes := parseRouteTable(table)
	for _, prefix := range lanroutes.Excluded4 {
		args := append([]string{"route", "replace", prefix.String()}, g.args()...)
		p.Replace = append(p.Replace, args)
		for _, r := range routes {
			if r.Prefix == prefix.String() && !r.isInstalledBy(g) {
				p.Saved = append(p.Saved, r)
			}
		}
	}
	return p
}

// routeRecord is what is remembered in /tmp between install and teardown: where tailcoop sent
// the exclusions (so the delete matches exactly that route) and what it displaced.
type routeRecord struct {
	Via   string      `json:"via,omitempty"`
	Dev   string      `json:"dev"`
	Saved []routeSpec `json:"saved,omitempty"`
}

func (r routeRecord) gw() gw { return gw{via: r.Via, dev: r.Dev} }

var routeRecordMu sync.Mutex

// routeExec runs one `ip route ...` command and routeTableSnapshot reads the IPv4 table. Variables
// so the tests record instead of executing: on the build host `ip` is a sudo wrapper that stops
// the whole process group, and as root on Linux the real routing table would change.
var (
	routeExec          = ipCmd
	routeTableSnapshot = func() string { return runIP("-o", "-4", "route", "show") }
)

// routeRecordFile is in tmpfs: a reboot clears the routing table and the record together.
func routeRecordFile() string { return filepath.Join(os.TempDir(), "tailcoop-routes.json") }

func loadRouteRecord() (routeRecord, bool) {
	routeRecordMu.Lock()
	defer routeRecordMu.Unlock()
	return loadRouteRecordLocked()
}

func loadRouteRecordLocked() (routeRecord, bool) {
	var rec routeRecord
	b, err := os.ReadFile(routeRecordFile())
	if err != nil || json.Unmarshal(b, &rec) != nil || rec.Dev == "" {
		return routeRecord{}, false
	}
	return rec, true
}

func saveRouteRecord(rec routeRecord) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = writeIfChanged(routeRecordFile(), b, 0o600) // tmpfs: nothing to sync
	return err
}

// installLanRoutes replaces the exclusion routes and records the admin's routes they displace.
// On a re-apply the table already shows tailcoop's routes; the record from the first install is
// kept, since the admin's routes are still missing from the table.
func installLanRoutes(g gw) error {
	if g.dev == "" {
		return nil
	}
	plan := planLanRoutes(routeTableSnapshot(), g)
	for _, args := range plan.Replace {
		if err := routeExec(args...); err != nil {
			return err
		}
	}
	routeRecordMu.Lock()
	defer routeRecordMu.Unlock()
	rec := routeRecord{Via: g.via, Dev: g.dev, Saved: plan.Saved}
	if len(plan.Saved) == 0 {
		if prev, ok := loadRouteRecordLocked(); ok && prev.Dev == g.dev && prev.Via == g.via {
			rec.Saved = prev.Saved
		}
	}
	if err := saveRouteRecord(rec); err != nil {
		logf("lan routes: recording the previous routes: %v", err)
	}
	return nil
}

// teardownRouteCommands plans the uninstall from the record: the delete of exactly the route
// tailcoop installed (via/dev matched, so a route someone else put there meanwhile is left
// alone), then the admin's routes back.
func teardownRouteCommands(rec routeRecord) (del, restore [][]string) {
	g := rec.gw()
	for _, prefix := range lanroutes.Excluded4 {
		del = append(del, append([]string{"route", "del", prefix.String()}, g.args()...))
	}
	for _, r := range rec.Saved {
		restore = append(restore, append([]string{"route", "replace", r.Prefix}, strings.Fields(r.Rest)...))
	}
	return del, restore
}

// removeLanRoutes undoes installLanRoutes; nothing to do without a record (nothing was
// installed, or a reboot cleared both).
func removeLanRoutes() {
	rec, ok := takeRouteRecord()
	if !ok {
		return
	}
	del, restore := teardownRouteCommands(rec)
	for _, args := range del {
		// "no such process" is the normal answer when the route is already gone.
		_ = routeExec(args...)
	}
	for _, args := range restore {
		if err := routeExec(args...); err != nil {
			logf("lan routes: restoring %s %s: %v", args[2], strings.Join(args[3:], " "), err)
		} else {
			logf("lan routes: restored %s %s", args[2], strings.Join(args[3:], " "))
		}
	}
}

// takeRouteRecord loads the record and removes it: the teardown that reads it is the one that
// acts, so a later `cleanup` finds nothing to repeat (a delete of routes already gone).
func takeRouteRecord() (routeRecord, bool) {
	routeRecordMu.Lock()
	defer routeRecordMu.Unlock()
	rec, ok := loadRouteRecordLocked()
	if ok {
		_ = os.Remove(routeRecordFile())
	}
	return rec, ok
}

// conntrackFlush runs `conntrack -F` through the given probes: ran says whether the command
// was attempted at all (the binary exists).
func conntrackFlush(lookPath func(string) (string, error), run func() error) (ran bool, err error) {
	if _, err := lookPath("conntrack"); err != nil {
		return false, nil
	}
	return true, run()
}

// flushConntrack drops the kernel's connection tracking table once after the routes are in
// place: a flow that started before the tunnel existed keeps its conntrack entry - and with it
// the routing decision made back then - for as long as it lives, so long connections stayed on
// the direct path after "connected". `conntrack -F` makes the next packet of every connection
// take a fresh decision. OpenWrt only, and only where the conntrack tools are installed;
// a failure is logged, never fatal.
func flushConntrack() {
	if plat.Name() != "openwrt" {
		return
	}
	ran, err := conntrackFlush(exec.LookPath, func() error {
		out, err := exec.Command("conntrack", "-F").CombinedOutput()
		if err != nil {
			return fmt.Errorf("conntrack -F: %w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	})
	switch {
	case !ran:
	case err != nil:
		logf("conntrack: %v (existing connections keep their old path until they reconnect)", err)
	default:
		logf("conntrack: table flushed, existing connections take the tunnel from their next packet")
	}
}
