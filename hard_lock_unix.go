//go:build unix

// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"errors"
	"os"
	"syscall"
)

// flockSupported: this platform has flock(2) (Linux and the BSDs the router builds target).
const flockSupported = true

// errLockHeld is what flock(2) reports while another holder has the file.
var errLockHeld = syscall.EWOULDBLOCK

func flockNonBlock(f *os.File) error {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return errLockHeld
		}
		return err
	}
	return nil
}
