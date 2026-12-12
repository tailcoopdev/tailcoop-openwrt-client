// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The console's default port can be taken by the firmware itself: koolshare's Merlin build
// runs its own cfg_server on 7788 (measured on an RT-AX58U after a real restart), which used
// to leave the console silently dead. A default port moves to the next free one; a port the
// user pinned binds as is and fails loudly.
func TestListenWebMovesOffBusyDefault(t *testing.T) {
	blocker, err := net.Listen("tcp", "0.0.0.0:0") // same wildcard address as the console
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	addr, ok := blocker.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("blocker address %T is not TCP", blocker.Addr())
	}
	busy := addr.Port

	ln, got, err := listenWeb(busy, true)
	if err != nil {
		t.Fatalf("listenWeb(busy default) = %v", err)
	}
	defer ln.Close()
	if got <= busy || got-busy >= webPortTries {
		t.Fatalf("moved to port %d, want one of %d..%d", got, busy+1, busy+webPortTries-1)
	}

	if _, _, err := listenWeb(busy, false); !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("pinned port must fail with EADDRINUSE, got %v", err)
	}
}

// The host in the console URL must be one a LAN browser can reach. Measured on the RT-AX58U:
// lo carries 127.0.0.1 and 127.0.1.1, eth4 (the default route) holds a private DHCP lease,
// br0 is the LAN.
func TestConsoleHostSkipsLoopbackAndWAN(t *testing.T) {
	router := []lanHost{
		{"lo", "127.0.0.1"}, {"lo", "127.0.1.1"},
		{"eth4", "192.168.31.144"}, {"br0", "192.168.50.1"},
	}
	if got := consoleHost(router, "eth4"); got != "192.168.50.1" {
		t.Fatalf("consoleHost(router) = %q, want the LAN address", got)
	}
	singleNIC := []lanHost{{"lo", "127.0.0.1"}, {"enp1s0", "192.168.1.10"}}
	if got := consoleHost(singleNIC, "enp1s0"); got != "192.168.1.10" {
		t.Fatalf("consoleHost(single NIC) = %q, want the only real address", got)
	}
	if got := consoleHost([]lanHost{{"lo", "127.0.0.1"}}, "eth0"); got != "127.0.0.1" {
		t.Fatalf("consoleHost(loopback only) = %q, want loopback", got)
	}
	if got := consoleHost(nil, "eth0"); got != "路由器IP" {
		t.Fatalf("consoleHost(none) = %q, want the placeholder", got)
	}
}

// Other processes (tailcoop status, rpc) learn the real port from the state directory; a
// bind failure must surface there instead of pointing users at somebody else's port.
func TestWebStatusReportsBoundPortAndBindError(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TAILCOOP_STATE_DIR", dir)
	t.Setenv("TAILCOOP_WEB", "1")
	t.Setenv("TAILCOOP_WEB_PORT", "7788")

	// before the daemon ran: the configured port, as before
	if w := webStatus(); w == nil || !w.Enabled || w.Port != 7788 {
		t.Fatalf("webStatus before start = %+v", w)
	}

	if err := os.WriteFile(webBoundFile(), []byte("7790\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if w := webStatus(); w == nil || !w.Enabled || w.Port != 7790 {
		t.Fatalf("webStatus with bound port = %+v", w)
	}
	if u := webURL(); !strings.Contains(u, ":7790/?key=") {
		t.Fatalf("webURL = %q, want the bound port", u)
	}

	// the daemon drops the bound-port record when it cannot bind, then records why
	if err := os.Remove(webBoundFile()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(webErrorFile(), []byte("listen 0.0.0.0:7788-7799: all ports in use\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := webStatus()
	if w == nil || w.Enabled || w.Error == "" || w.Port != 7788 {
		t.Fatalf("webStatus after a failed bind = %+v", w)
	}
	if u := webURL(); u != "" {
		t.Fatalf("webURL must be empty when the console is down, got %q", u)
	}
}

// `tailcoop install` prints the console address with its key right after starting the daemon.
// The daemon can need a moment to record the port it bound (it moves off a taken default), so
// the line waits briefly for that record instead of naming a port somebody else holds.
func TestWebEntryAfterStartWaitsForBoundPort(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TAILCOOP_STATE_DIR", dir)
	t.Setenv("TAILCOOP_WEB", "1")
	t.Setenv("TAILCOOP_WEB_PORT", "7788")

	if got := webEntryAfterStart(0); !strings.Contains(got, ":7788/?key=") {
		t.Fatalf("webEntryAfterStart(0) = %q, want the configured port while nothing is bound yet", got)
	}

	go func() {
		time.Sleep(150 * time.Millisecond)
		_ = os.WriteFile(filepath.Join(dir, "web_bound"), []byte("7789\n"), 0o644)
	}()
	start := time.Now()
	if got := webEntryAfterStart(3 * time.Second); !strings.Contains(got, ":7789/?key=") {
		t.Fatalf("webEntryAfterStart = %q, want the port the daemon bound", got)
	}
	if waited := time.Since(start); waited > 2*time.Second {
		t.Fatalf("waited %v for the bound-port record", waited)
	}

	_ = os.Remove(webBoundFile())
	if err := os.WriteFile(webErrorFile(), []byte("listen 0.0.0.0:7788-7799: all ports in use\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := webEntryAfterStart(time.Second)
	if !strings.Contains(got, "启动失败") || !strings.Contains(got, "all ports in use") {
		t.Fatalf("webEntryAfterStart after a failed bind = %q, want the failure spelled out", got)
	}
}

// The logged-out hint (`tailcoop status`, and the error of an action that needs an account)
// names the port the console really listens on. On the bench router the default 7788 belongs to
// the firmware's own service and the console moved to 7789: a hint built from the default sent
// the user to that other service.
func TestLoginHintNamesTheConsolePort(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	t.Setenv("TAILCOOP_WEB_PORT", "7788")
	hints := map[string]func() string{
		"linux":    (&linuxPlatform{}).LoginHint,
		"opnsense": (&opnsensePlatform{}).LoginHint,
	}
	for name, hint := range hints {
		if got := hint(); !strings.Contains(got, "http://<路由器 IP>:7788 登录") {
			t.Fatalf("%s, before the daemon ran: %q", name, got)
		}
	}
	if err := os.WriteFile(webBoundFile(), []byte("7789\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, hint := range hints {
		got := hint()
		if !strings.Contains(got, "http://<路由器 IP>:7789 登录") || strings.Contains(got, ":7788 ") {
			t.Fatalf("%s, console moved off the taken default: %q", name, got)
		}
	}
}
