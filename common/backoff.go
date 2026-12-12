// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import "time"

// Backoff is the reconnect wait sequence 1s→2s→4s→…→30s (capped) per
// UX §3 指数退避. Not safe for concurrent use; owned by the supervisor.
type Backoff struct {
	Min, Max time.Duration
	cur      time.Duration
}

func NewBackoff() *Backoff {
	return &Backoff{Min: time.Second, Max: 30 * time.Second}
}

// Next returns the wait before the next attempt, advancing the sequence.
func (b *Backoff) Next() time.Duration {
	if b.cur == 0 {
		b.cur = b.Min
		return b.cur
	}
	next := b.cur * 2
	if next > b.Max {
		next = b.Max
	}
	b.cur = next
	return b.cur
}

// Reset returns the sequence to Min (after a successful connect).
func (b *Backoff) Reset() { b.cur = 0 }

// Current returns the wait Next() would return, without advancing.
func (b *Backoff) Current() time.Duration {
	if b.cur == 0 {
		return b.Min
	}
	return b.cur
}
