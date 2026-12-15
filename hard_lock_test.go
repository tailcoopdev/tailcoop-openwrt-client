// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 6: one daemon per socket. flock is per open file description, so a second acquire in the same
// process is refused exactly as a second daemon would be.
func TestInstanceLockIsExclusive(t *testing.T) {
	if !flockSupported {
		t.Skip("flock is not available on this platform")
	}
	path := filepath.Join(t.TempDir(), "run", "tunneld.lock") // the directory does not exist yet
	t.Cleanup(releaseInstanceLock)
	if err := acquireInstanceLock(path); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("lock file = %v %v, want 0600", fi, err)
	}
	err = acquireInstanceLock(path)
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "tunneld") {
		t.Fatalf("a second acquire = %v, want a refusal naming %s and the daemon", err, path)
	}
	if !errors.Is(err, errLockHeld) {
		t.Fatalf("the refusal should still wrap the errno: %v", err)
	}
	releaseInstanceLock()
	if err := acquireInstanceLock(path); err != nil {
		t.Fatalf("after the holder released: %v", err)
	}
	releaseInstanceLock()
	if instanceLock != nil {
		t.Fatal("releaseInstanceLock must drop the handle")
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		t.Fatal("the lock file itself stays (an empty file, harmless)")
	}
}
