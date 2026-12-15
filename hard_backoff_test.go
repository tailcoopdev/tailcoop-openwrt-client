// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common/wgconfig"
)

// 8: 20s → 40s → 80s → 160s → 5 min, then stays there.
func TestBackoffIntervalSequence(t *testing.T) {
	want := []time.Duration{20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 5 * time.Minute, 5 * time.Minute, 5 * time.Minute}
	for i, w := range want {
		if got := backoffInterval(i); got != w {
			t.Fatalf("backoffInterval(%d) = %s, want %s", i, got, w)
		}
	}
}

func TestRetryBackoffStretchesIdenticalFailures(t *testing.T) {
	now := time.Now()
	var b retryBackoff
	if !b.due(now) || b.next(now) != retryInterval {
		t.Fatal("a fresh backoff has no pending gap and the normal tick")
	}
	same := errors.New("获取 WireGuard 配置: TOKEN_REVOKED: revoked")
	for i, w := range []time.Duration{20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 5 * time.Minute, 5 * time.Minute} {
		if got := b.failed(same, now); got != w {
			t.Fatalf("gap after failure %d = %s, want %s", i+1, got, w)
		}
		if b.due(now) {
			t.Fatalf("just failed: not due at once")
		}
		if !b.due(now.Add(w)) {
			t.Fatalf("due after the gap %s", w)
		}
		if got := b.next(now.Add(w / 2)); got != w/2 {
			t.Fatalf("next half-way through the gap = %s, want %s", got, w/2)
		}
	}
	// A different failure starts over; a reset forgets everything (wake, tunnel up).
	if got := b.failed(errors.New("tun tailcoop0: no such device"), now); got != retryInterval {
		t.Fatalf("a new failure waits %s, want the normal tick", got)
	}
	b.reset()
	if b.failures != 0 || b.last != "" || !b.due(now) || b.next(now) != retryInterval {
		t.Fatalf("reset left %+v", b)
	}
}

// The same failure in different clothes (the dial error flips between "no such host", "i/o
// timeout" and "connection refused" from one attempt to the next) must stretch the gap.
func TestFailureKeyGroupsTheUnreachableControlPlane(t *testing.T) {
	wrap := func(cause error) error {
		return fmt.Errorf("获取 WireGuard 配置: %w", fmt.Errorf("wg config: dial: %w", &url.Error{Op: "Post", URL: "https://api.example/vpn/wg/config", Err: cause}))
	}
	nohost := failureKey(wrap(errors.New("dial tcp: lookup api.example: no such host")))
	timeout := failureKey(wrap(errors.New("dial tcp 192.0.2.1:443: i/o timeout")))
	if nohost != timeout {
		t.Fatalf("both mean the control plane is unreachable: %q vs %q", nohost, timeout)
	}
	revoked := failureKey(fmt.Errorf("x: %w", &wgconfig.ErrServer{Code: "TOKEN_REVOKED", Message: "revoked"}))
	if revoked != failureKey(&wgconfig.ErrServer{Code: "TOKEN_REVOKED", Message: "revoked"}) || revoked == nohost {
		t.Fatalf("a server answer is its own failure: %q", revoked)
	}
	if limit := failureKey(&wgconfig.ErrServer{Code: "DEVICE_LIMIT", Message: "too many"}); limit == revoked {
		t.Fatal("a different server answer is a different failure")
	}
	other := errors.New("tun tailcoop0: no such device")
	if failureKey(other) != other.Error() {
		t.Fatal("anything else is keyed by its text")
	}
}

// 4: a router whose clock moved backwards under a running tunnel has a negative handshake age,
// which used to pass "age < 180" as "just handshaked". Negative is stale now, and the status
// stays connecting so the watchdog restarts the tunnel.
func TestNegativeHandshakeAgeIsStale(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if age, fresh := handshakeAge(now.Add(-10*time.Second), now); !fresh || age != 10 {
		t.Fatalf("a 10 s old handshake: age=%d fresh=%v", age, fresh)
	}
	if age, fresh := handshakeAge(now.Add(-staleAfter), now); fresh || age != 180 {
		t.Fatalf("a 180 s old handshake: age=%d fresh=%v, want stale", age, fresh)
	}
	// The handshake is "in the future": the clock moved back under the tunnel.
	if age, fresh := handshakeAge(now.Add(time.Hour), now); fresh || age != -3600 {
		t.Fatalf("a handshake from the future: age=%d fresh=%v, want stale with the negative age kept", age, fresh)
	}
	if age, fresh := handshakeAge(now.Add(time.Millisecond), now); fresh || age != 0 {
		t.Fatalf("a handshake 1 ms ahead: age=%d fresh=%v, want stale", age, fresh)
	}
}

func TestHandshakeOverdue(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if _, overdue := handshakeOverdue(now.Add(-10*time.Second), now, neverHandshakeIn); overdue {
		t.Fatal("10 s without a handshake is not overdue")
	}
	if _, overdue := handshakeOverdue(now.Add(-neverHandshakeIn), now, neverHandshakeIn); overdue {
		t.Fatal("exactly at the limit is not overdue")
	}
	if _, overdue := handshakeOverdue(now.Add(-neverHandshakeIn-time.Second), now, neverHandshakeIn); !overdue {
		t.Fatal("past the limit is overdue")
	}
	// The start time is in the future (clock moved back): overdue, with a negative elapsed.
	if elapsed, overdue := handshakeOverdue(now.Add(time.Hour), now, neverHandshakeIn); !overdue || elapsed >= 0 {
		t.Fatalf("a start time in the future: elapsed=%s overdue=%v, want overdue", elapsed, overdue)
	}
	// An unparseable since (zero): overdue.
	if _, overdue := handshakeOverdue(time.Time{}, now, neverHandshakeIn); !overdue {
		t.Fatal("a zero start time is overdue")
	}
}

func TestNoHandshakeHint(t *testing.T) {
	synced := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if got := noHandshakeHint(3*time.Minute, synced); got != "" {
		t.Fatalf("a synced clock and a plain timeout needs no hint, got %q", got)
	}
	if got := noHandshakeHint(-time.Hour, synced); !strings.Contains(got, "回拨") || !strings.Contains(got, "1h0m0s") {
		t.Fatalf("a clock that moved back needs the hint, got %q", got)
	}
	unsynced := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := noHandshakeHint(3*time.Minute, unsynced); !strings.Contains(got, "未同步") || !strings.Contains(got, "2024-01-01") {
		t.Fatalf("an unsynced clock keeps its hint, got %q", got)
	}
}
