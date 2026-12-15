// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"runtime/debug"
	"strings"
	"testing"
)

// 7: 96 MiB / GC 50 by default, overridable in bytes and percent; junk falls back and says so.
func TestMemorySettings(t *testing.T) {
	cases := []struct {
		name     string
		env      map[string]string
		limit    int64
		gc       int
		warnings int
	}{
		{"defaults", nil, defaultMemLimit, defaultGCPercent, 0},
		{"overridden", map[string]string{"TAILCOOP_MEMLIMIT": "134217728", "TAILCOOP_GCPERCENT": " 30 "}, 128 << 20, 30, 0},
		{"unparsable limit", map[string]string{"TAILCOOP_MEMLIMIT": "96MiB"}, defaultMemLimit, defaultGCPercent, 1},
		{"limit below the floor", map[string]string{"TAILCOOP_MEMLIMIT": "1024"}, defaultMemLimit, defaultGCPercent, 1},
		{"negative limit", map[string]string{"TAILCOOP_MEMLIMIT": "-1"}, defaultMemLimit, defaultGCPercent, 1},
		{"negative gc", map[string]string{"TAILCOOP_GCPERCENT": "-5"}, defaultMemLimit, defaultGCPercent, 1},
		{"unparsable gc", map[string]string{"TAILCOOP_GCPERCENT": "lots"}, defaultMemLimit, defaultGCPercent, 1},
		{"both junk", map[string]string{"TAILCOOP_MEMLIMIT": "x", "TAILCOOP_GCPERCENT": "y"}, defaultMemLimit, defaultGCPercent, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			getenv := func(k string) string { return c.env[k] }
			got := memorySettings(getenv)
			if got.limit != c.limit || got.gcPercent != c.gc || len(got.warnings) != c.warnings {
				t.Fatalf("memorySettings = %+v, want limit %d gc %d warnings %d", got, c.limit, c.gc, c.warnings)
			}
			for _, w := range got.warnings {
				if !strings.HasPrefix(w, "TAILCOOP_") {
					t.Fatalf("warning should name the variable: %q", w)
				}
			}
		})
	}
}

func TestApplyMemoryLimitsReachesTheRuntime(t *testing.T) {
	keepRuntimeSettings(t)
	t.Setenv("TAILCOOP_MEMLIMIT", "268435456")
	t.Setenv("TAILCOOP_GCPERCENT", "25")
	applyMemoryLimits()
	if got := debug.SetMemoryLimit(-1); got != 256<<20 {
		t.Fatalf("runtime soft limit = %d, want 256 MiB", got)
	}
	// Setting back returns what was in force.
	if got := debug.SetGCPercent(100); got != 25 {
		t.Fatalf("runtime GC target = %d, want 25", got)
	}
}
