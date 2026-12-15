// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"errors"
	"time"
)

// errExiting is what startTunnel returns when shutdown interrupted it: not a failure of the
// tunnel, so the maintain loop neither logs nor stores it.
var errExiting = errors.New("tunneld is shutting down")

// exiting reports whether shutdown was signalled (exitCh is closed once, by runDaemon).
func exiting() bool {
	select {
	case <-exitCh:
		return true
	default:
		return false
	}
}

// runUnlessExiting runs f and waits for it or for the shutdown signal, whichever comes first;
// false when shutdown won. f keeps its own timeouts (a config fetch: 20 s) and runs out in the
// background, but the caller returns at once: the maintain loop holds the daemon lock around
// startTunnel, and procd SIGKILLs the daemon 15 s after SIGTERM. A shutdown queued behind a
// fetch that was timing out got killed mid-teardown, DNS override included.
func runUnlessExiting(f func()) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
		return true
	case <-exitCh:
		return false
	}
}

// sleepUnlessExiting sleeps d, or returns false as soon as shutdown is signalled.
func sleepUnlessExiting(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-exitCh:
		return false
	}
}
