// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakePlatform stands in for the router's integration layer in tests: it records what the daemon
// asked for instead of touching the box this runs on.
type fakePlatform struct {
	mu       sync.Mutex
	restores int
	applies  int
}

func (p *fakePlatform) Name() string            { return "openwrt" }
func (p *fakePlatform) StateDir() string        { return "/nonexistent/tailcoop" }
func (p *fakePlatform) DNSApply([]string) error { p.mu.Lock(); p.applies++; p.mu.Unlock(); return nil }
func (p *fakePlatform) DNSRestore()             { p.mu.Lock(); p.restores++; p.mu.Unlock() }
func (p *fakePlatform) EnsureFirewall()         {}
func (p *fakePlatform) EnsureTUN() error        { return errors.New("no tun in tests") }
func (p *fakePlatform) Reassert([]string)       {}
func (p *fakePlatform) FirewallCheck() check    { return check{} }
func (p *fakePlatform) DNSCheck() check         { return check{} }
func (p *fakePlatform) DaemonStartHint() string { return "start hint" }
func (p *fakePlatform) LoginHint() string       { return "not signed in (test)" }
func (p *fakePlatform) WebUIDefault() bool      { return false }

func (p *fakePlatform) restored() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.restores
}

// useFakePlatform swaps plat for a recording fake for the test's duration.
func useFakePlatform(t *testing.T) *fakePlatform {
	t.Helper()
	p := &fakePlatform{}
	old := plat
	plat = p
	t.Cleanup(func() { plat = old })
	return p
}

// useOwnExitCh gives the test a private shutdown signal: the real exitCh is closed once, by
// runDaemon, and stays closed.
func useOwnExitCh(t *testing.T) {
	t.Helper()
	old := exitCh
	exitCh = make(chan struct{})
	t.Cleanup(func() { exitCh = old })
}

// keepRuntimeSettings undoes what applyMemoryLimits does to the test binary's runtime.
func keepRuntimeSettings(t *testing.T) {
	t.Helper()
	prevLimit := debug.SetMemoryLimit(-1)
	prevGC := debug.SetGCPercent(100)
	t.Cleanup(func() {
		debug.SetMemoryLimit(prevLimit)
		debug.SetGCPercent(prevGC)
	})
}

// shortSocketDir is a temporary directory for a unix socket. t.TempDir() is too long on a Mac:
// the socket's path must fit sun_path (104 bytes there, 108 on Linux), and the bind fails with
// "invalid argument".
func shortSocketDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "tailcoop-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// stubTeardown keeps the daemon's network teardown (which shells out to the router's `ip`) off
// the machine running the tests, and records its calls: detached, per call. The stub ends with
// the resolver restore, as the real teardown does.
func stubTeardown(t *testing.T) *[]bool {
	t.Helper()
	var calls []bool
	prev := teardownNetworkFn
	teardownNetworkFn = func(_ []string, detached bool) {
		calls = append(calls, detached)
		plat.DNSRestore()
	}
	t.Cleanup(func() { teardownNetworkFn = prev })
	return &calls
}

func waitFor(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// 1①: the daemon restores the router's DNS on start whatever the saved state says. A killed
// daemon leaves the dnsmasq include behind and the whole box resolves through a tunnel that no
// longer exists; the old code skipped the restore when auto-connect was on, and startTunnel's
// own lookup of the API host then failed forever.
// 6: and it takes the single-instance lock before it touches the socket.
func TestDaemonStartRestoresDNSAndTakesTheLock(t *testing.T) {
	p := useFakePlatform(t)
	keepRuntimeSettings(t)
	t.Setenv("TAILCOOP_MEMLIMIT", "8589934592")
	dir := t.TempDir()
	t.Setenv("TAILCOOP_SOCKET", filepath.Join(shortSocketDir(t), "run", "tunneld.sock"))
	t.Setenv("TAILCOOP_STATE_DIR", dir)
	t.Cleanup(releaseInstanceLock)

	ln, err := daemonStart()
	if err != nil {
		t.Fatal(err)
	}
	if p.restored() != 1 {
		t.Fatalf("DNSRestore calls at start = %d, want 1 (unconditional)", p.restored())
	}
	if _, err := os.Stat(socketPath()); err != nil {
		t.Fatalf("control socket: %v", err)
	}
	// A second daemon on the same socket refuses instead of unlinking the first one's socket.
	if _, err := daemonStart(); err == nil || !strings.Contains(err.Error(), "tunneld.lock") {
		t.Fatalf("second daemonStart = %v, want a refusal naming the lock", err)
	}
	if p.restored() != 1 {
		t.Fatalf("the refused daemon touched DNS: restores = %d", p.restored())
	}
	if _, err := os.Stat(socketPath()); err != nil {
		t.Fatalf("the first daemon's socket must stay: %v", err)
	}
	_ = ln.Close()
	releaseInstanceLock()
	ln, err = daemonStart()
	if err != nil {
		t.Fatalf("daemonStart after the holder released: %v", err)
	}
	_ = ln.Close()
}

// 1② / 1③: startTunnel clears a leftover override before it resolves the API host, and a "down"
// with no tunnel still undoes it (a manual down used to return at once, leaving the box's DNS
// broken with nothing the user could do about it).
func TestTunnelStartAndStopRestoreDNSWithoutATunnel(t *testing.T) {
	p := useFakePlatform(t)
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	teardowns := stubTeardown(t)
	// Nothing listens on port 1: the fetch fails at once; no TUN is ever created.
	s := &State{SvcBase: "http://127.0.0.1:1", Token: "g_test", DeviceID: "owrt-t", DeviceName: "owrt-t"}
	if err := startTunnel(s); err == nil {
		t.Fatal("startTunnel against a closed port must fail")
	}
	if p.restored() != 1 || len(*teardowns) != 0 {
		t.Fatalf("before resolving the API host: DNSRestore = %d (want 1), teardowns = %v (want none)", p.restored(), *teardowns)
	}
	stopTunnel("user stop")
	if p.restored() != 2 || len(*teardowns) != 1 || (*teardowns)[0] {
		t.Fatalf("stopTunnel without a tunnel: DNSRestore = %d (want 2), teardowns = %v (want one, not detached)", p.restored(), *teardowns)
	}
	stopTunnel("shutdown")
	if p.restored() != 3 || len(*teardowns) != 2 || !(*teardowns)[1] {
		t.Fatalf("shutdown without a tunnel: DNSRestore = %d (want 3), teardowns = %v (want a detached one added)", p.restored(), *teardowns)
	}
}

// 1④: shutdown interrupts a start that is waiting on a slow config fetch, instead of queueing
// behind the daemon lock until the fetch times out (procd SIGKILLs 15 s after SIGTERM).
func TestShutdownInterruptsStartTunnel(t *testing.T) {
	useFakePlatform(t)
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	useOwnExitCh(t)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(3 * time.Second)
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(slow.Close)
	s := &State{SvcBase: slow.URL, Token: "g_test", DeviceID: "owrt-t", DeviceName: "owrt-t"}
	done := make(chan error, 1)
	go func() { done <- startTunnel(s) }()
	time.Sleep(150 * time.Millisecond) // let it reach the fetch
	close(exitCh)
	select {
	case err := <-done:
		if !errors.Is(err, errExiting) {
			t.Fatalf("startTunnel = %v, want errExiting", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("startTunnel kept waiting on the fetch after shutdown")
	}
}

// 1④: the resolver wait gives up at once on shutdown too, not after its 12 s budget.
func TestShutdownInterruptsResolverWait(t *testing.T) {
	useOwnExitCh(t)
	go func() {
		time.Sleep(100 * time.Millisecond)
		close(exitCh)
	}()
	t0 := time.Now()
	waitForResolver("https://tailcoop-shutdown.invalid:8443", 30*time.Second)
	if d := time.Since(t0); d > 10*time.Second {
		t.Fatalf("waitForResolver returned after %s, want as soon as shutdown was signalled", d)
	}
}

func TestRunUnlessExiting(t *testing.T) {
	useOwnExitCh(t)
	ran := false
	if !runUnlessExiting(func() { ran = true }) || !ran {
		t.Fatal("without a shutdown f must run and report true")
	}
	exitCh = make(chan struct{})
	close(exitCh)
	t0 := time.Now()
	if runUnlessExiting(func() { time.Sleep(2 * time.Second) }) {
		t.Fatal("after shutdown must report false")
	}
	if d := time.Since(t0); d > time.Second {
		t.Fatalf("waited %s for f after shutdown", d)
	}
	if !exiting() {
		t.Fatal("exiting must see the closed channel")
	}
}

// startCtlServer runs handleCtl on a test socket, as runDaemon's accept loop does.
func startCtlServer(t *testing.T) {
	t.Helper()
	sock := filepath.Join(shortSocketDir(t), "tunneld.sock")
	t.Setenv("TAILCOOP_SOCKET", sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handleCtl(c)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
}

// 3: `tailcoop cleanup` judges by an op that is answered before the daemon lock. status, the old
// probe, waits for the lock that a connect attempt holds for as long as its fetches time out: a
// live daemon looked dead within 3 s and the hook tore down its half-built tunnel.
func TestPingIsAnsweredWithoutTheDaemonLock(t *testing.T) {
	startCtlServer(t)
	t0 := time.Now()
	mu.Lock() // held the way a long connect attempt holds it
	alive := daemonAlive()
	pingTook := time.Since(t0)
	var statusErr error
	if alive {
		_, statusErr = callCtl(ctlReq{Op: opStatus}, 300*time.Millisecond)
	}
	mu.Unlock()
	if !alive {
		t.Fatal("daemonAlive must see a live daemon while the lock is held")
	}
	if pingTook > time.Second {
		t.Fatalf("ping took %s behind the lock", pingTook)
	}
	if statusErr == nil {
		t.Fatal("status must wait for the lock: the probe that waited for it is what cleanup must not use")
	}
	if _, err := callCtl(ctlReq{Op: opStatus}, 2*time.Second); err != nil {
		t.Fatalf("status once the lock is free: %v", err)
	}
}

func TestDaemonAliveIsFalseWhenNothingAnswers(t *testing.T) {
	t.Setenv("TAILCOOP_SOCKET", filepath.Join(t.TempDir(), "missing.sock"))
	if daemonAlive() {
		t.Fatal("nothing listens: must not report alive")
	}
}

// 2③: a corrupt state file must not end the loop (it used to return for good, and the box never
// auto-connected again until the daemon was restarted). The error goes to the UI, the loop keeps
// re-reading slowly, and the next sign-in — a wake — is picked up at once. 8: after a failed
// start there is exactly one attempt, then the backoff gap, not a retry every tick.
func TestMaintainLoopSurvivesACorruptStateFile(t *testing.T) {
	useFakePlatform(t)
	dir := t.TempDir()
	t.Setenv("TAILCOOP_STATE_DIR", dir)
	useOwnExitCh(t)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"TOKEN_REVOKED","message":"revoked"}`))
	}))
	t.Cleanup(srv.Close)
	mu.Lock()
	cur, lastErr = nil, ""
	mu.Unlock()
	lastErrHas := func(sub string) func() bool {
		return func() bool {
			mu.Lock()
			defer mu.Unlock()
			return strings.Contains(lastErr, sub)
		}
	}

	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{ truncated"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Through startMaintainLoop, as the daemon does: it is what raises `maintaining`.
	startMaintainLoop()
	waitFor(t, 3*time.Second, "the corrupt-state error in lastErr", lastErrHas("损坏"))
	if !maintaining.Load() {
		t.Fatal("the loop must still run after a corrupt state file")
	}

	// The user signs in again: a complete file, then a wake (what an `up` sends).
	s := &State{SvcBase: srv.URL, Token: "g_test", DeviceID: "owrt-t", DeviceName: "owrt-t", Enabled: true}
	if err := saveState(s); err != nil {
		t.Fatal(err)
	}
	wakeMaintain()
	waitFor(t, 3*time.Second, "the fetch error after the re-login", lastErrHas("TOKEN_REVOKED"))
	time.Sleep(300 * time.Millisecond)
	if n := requests.Load(); n != 1 {
		t.Fatalf("%d config fetches after one failure, want 1 (the gap stretches, no retry storm)", n)
	}

	close(exitCh)
	waitFor(t, 3*time.Second, "the loop to exit on shutdown", func() bool { return !maintaining.Load() })
}
