// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import "time"

// staleAfter is how recent a handshake must be for the tunnel to count as connected.
const staleAfter = time.Duration(staleAfterSec) * time.Second

// handshakeAge is the age of the last handshake in seconds and whether it is fresh. A negative
// age (a handshake "in the future") means the wall clock moved backwards under the running
// tunnel, a router without RTC getting its time corrected. WireGuard's timestamps are the wall
// clock: the exit then drops every handshake as a replay, while the age here used to look like
// "just handshaked". Negative therefore counts as stale, never as connected.
func handshakeAge(hs, now time.Time) (age int64, fresh bool) {
	d := now.Sub(hs)
	return int64(d / time.Second), d >= 0 && d < staleAfter
}

// handshakeOverdue is how long ago a tunnel that is not connected was started, and whether
// that is long enough for the watchdog to restart it. A start time in the future counts as
// overdue: the elapsed time used to come out negative, "not older than neverHandshakeIn", so
// a tunnel whose clock moved backwards was never restarted.
func handshakeOverdue(since, now time.Time, limit time.Duration) (elapsed time.Duration, overdue bool) {
	elapsed = now.Sub(since)
	return elapsed, elapsed < 0 || elapsed > limit
}

// handshakeHint says, in both languages, when the clock, not the network, is behind a tunnel
// that never handshakes: the time is not synced yet, or it moved backwards (the restart fetches
// a fresh config, which makes the exit drop its replay state; NTP has to fix the clock itself).
// The daemon logs the one of its own language and records both for the page (bilingual.go).
func handshakeHint(elapsed time.Duration, now time.Time) (zh, en string) {
	switch {
	case elapsed < 0:
		d := (-elapsed).Round(time.Second)
		return "（系统时钟回拨 " + d.String() + "：WireGuard 握手时间戳取自系统时钟，出口把握手当重放丢弃；重新取配置可清除，并请等 NTP 对时）",
			" (the system clock moved back " + d.String() + ": WireGuard handshake timestamps are the wall clock, so the exit drops them as replays; a fresh config clears that, NTP has to fix the clock)"
	case now.Year() < minSaneYear:
		return "（系统时间未同步 " + now.Format("2006-01-02") + "：WireGuard 握手时间戳取自系统时钟，需等 NTP 对时）",
			" (the system time is not synced " + now.Format("2006-01-02") + ": WireGuard handshake timestamps are the wall clock, wait for NTP)"
	}
	return "", ""
}

// noHandshakeHint is handshakeHint in the language of the process it runs in.
func noHandshakeHint(elapsed time.Duration, now time.Time) string {
	zh, en := handshakeHint(elapsed, now)
	if uiLangIsEnglish() {
		return en
	}
	return zh
}
