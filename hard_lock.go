// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// instanceLock is the single-instance lock held for the daemon's lifetime. It is never closed
// on purpose: the kernel drops it when the process ends, however it ends.
var instanceLock *os.File

// lockPath is the lock file next to the control socket (/var/run/tailcoop/tunneld.lock).
func lockPath() string { return filepath.Join(filepath.Dir(socketPath()), "tunneld.lock") }

// acquireInstanceLock takes an exclusive, non-blocking flock on path, creating the directory if
// needed. A second daemon used to unlink the first one's socket and listen in its place: two
// processes fighting over one TUN and one resolver. Now it exits instead, before touching the
// socket; a crashed holder's lock dies with it.
func acquireInstanceLock(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := flockNonBlock(f); err != nil {
		_ = f.Close()
		if errors.Is(err, errLockHeld) {
			return fmt.Errorf("%s: %s: %w", path, tr("另一个 tunneld 正在运行，拒绝重复启动", "another tunneld is already running: not starting a second one"), err)
		}
		return fmt.Errorf("flock %s: %w", path, err)
	}
	instanceLock = f
	return nil
}

// releaseInstanceLock drops the lock (tests).
func releaseInstanceLock() {
	if f := instanceLock; f != nil {
		instanceLock = nil
		_ = f.Close()
	}
}
