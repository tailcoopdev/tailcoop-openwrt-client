// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import "testing"

func TestBackoffSequence(t *testing.T) {
	b := NewBackoff()
	want := []int{1000, 2000, 4000, 8000, 16000, 30000, 30000}
	for i, w := range want {
		if got := b.Next().Milliseconds(); got != int64(w) {
			t.Fatalf("step %d: got %dms, want %dms", i, got, w)
		}
	}
	b.Reset()
	if got := b.Next().Milliseconds(); got != 1000 {
		t.Fatalf("after reset got %dms, want 1000ms", got)
	}
}
