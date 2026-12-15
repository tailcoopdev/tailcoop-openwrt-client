// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"errors"
	"net/url"
	"time"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common/wgconfig"
)

// Retry rhythm while the tunnel should be up but is not. retryInterval (daemon.go) is the
// normal tick; while the same failure repeats the gap doubles up to maxRetryInterval, so a dead
// token or a dead WAN is one line every few minutes instead of two every 20 s. A state file the
// loop cannot read is re-read at stateRetryInterval: the next sign-in rewrites it.
const (
	maxRetryInterval   = 5 * time.Minute
	stateRetryInterval = time.Minute
)

type retryBackoff struct {
	failures int       // the same failure this many times in a row
	last     string    // failureKey of the last failure
	until    time.Time // no new attempt before this instant (zero: none pending)
}

// backoffInterval is the gap after the n-th consecutive identical failure: 20s, 40s, 80s, 160s,
// 300s, 300s…
func backoffInterval(failures int) time.Duration {
	d := retryInterval
	for i := 0; i < failures && d < maxRetryInterval; i++ {
		d *= 2
	}
	return min(d, maxRetryInterval)
}

// failed records err and returns how long to wait before the next attempt.
func (b *retryBackoff) failed(err error, now time.Time) time.Duration {
	if key := failureKey(err); key == b.last {
		b.failures++
	} else {
		b.failures, b.last = 0, key
	}
	d := backoffInterval(b.failures)
	b.until = now.Add(d)
	return d
}

// due reports whether an attempt may start now.
func (b *retryBackoff) due(now time.Time) bool { return !now.Before(b.until) }

// next is how long the loop should wait: the rest of the current gap, else the normal tick.
func (b *retryBackoff) next(now time.Time) time.Duration {
	if d := b.until.Sub(now); d > 0 {
		return d
	}
	return retryInterval
}

// reset returns to the normal tick: the tunnel came up, or the user did something (wake).
func (b *retryBackoff) reset() { *b = retryBackoff{} }

// failureKey names the failures that mean the same thing for the retry rhythm: the server's
// answer by code and message (a revoked token stays the same failure), an unreachable control
// plane as one class (between attempts the dial error flips between "no such host", "i/o
// timeout" and "connection refused"), anything else by its text.
func failureKey(err error) string {
	var se *wgconfig.ErrServer
	if errors.As(err, &se) {
		return "server:" + se.Code + ":" + se.Message
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return "unreachable"
	}
	return err.Error()
}
