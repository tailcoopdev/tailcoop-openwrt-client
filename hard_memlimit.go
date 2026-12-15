// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

// Small-memory routers (the R3P has 256 MiB and no swap): a soft limit keeps one heap spike
// from getting the daemon OOM-killed with the whole box's DNS in its hand, and a lower GC target
// trades some CPU for memory. Both can be overridden from the environment, in bytes and percent.
const (
	defaultMemLimit  = 96 << 20
	defaultGCPercent = 50
	minMemLimit      = 16 << 20
	maxMemLimit      = 1 << 40
)

type memSettings struct {
	limit     int64
	gcPercent int
	warnings  []string // what was ignored and why (logged by applyMemoryLimits)
}

// memorySettings reads TAILCOOP_MEMLIMIT (bytes) and TAILCOOP_GCPERCENT; a value that does not
// parse, or is out of range, falls back to the default and is reported.
func memorySettings(getenv func(string) string) memSettings {
	s := memSettings{limit: defaultMemLimit, gcPercent: defaultGCPercent}
	if v := strings.TrimSpace(getenv("TAILCOOP_MEMLIMIT")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < minMemLimit || n > maxMemLimit {
			s.warnings = append(s.warnings, "TAILCOOP_MEMLIMIT="+v+" ignored (want "+strconv.Itoa(minMemLimit>>20)+" MiB … 1 TiB, in bytes); using "+strconv.Itoa(defaultMemLimit>>20)+" MiB")
		} else {
			s.limit = n
		}
	}
	if v := strings.TrimSpace(getenv("TAILCOOP_GCPERCENT")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 10000 {
			s.warnings = append(s.warnings, "TAILCOOP_GCPERCENT="+v+" ignored (want 0…10000); using "+strconv.Itoa(defaultGCPercent))
		} else {
			s.gcPercent = n
		}
	}
	return s
}

// applyMemoryLimits runs once at daemon start.
func applyMemoryLimits() {
	s := memorySettings(os.Getenv)
	debug.SetMemoryLimit(s.limit)
	debug.SetGCPercent(s.gcPercent)
	for _, w := range s.warnings {
		logf("memory: %s", w)
	}
	logf("memory: soft limit %d MiB, GC target %d%%", s.limit>>20, s.gcPercent)
}
