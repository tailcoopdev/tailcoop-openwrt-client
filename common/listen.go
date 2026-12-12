// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"net"
)

func listenLocal(addr string) (net.Listener, error) {
	return net.Listen("tcp", addr)
}
