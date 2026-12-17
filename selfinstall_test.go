// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// What 0.1.4 fixed in the self-install path (install.go, platform.go). Every case here went
// wrong on an RT-AX58U with 0.1.3 first; the comments on nvramLimit, stopDaemonByPid and
// startScriptContent say how. The shell side of the launcher is exercised by e2e/run.sh (it
// needs /proc) and on the router itself.

import (
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// scriptCode is a shell script without its comment lines: the part the shell runs.
func scriptCode(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

func TestUnionPids(t *testing.T) {
	got := unionPids([]string{"12", "13"}, []string{"7", "13", "12"}, nil, []string{""})
	if strings.Join(got, ",") != "12,13,7" {
		t.Errorf("unionPids = %q, want 12,13,7", got)
	}
	if got := unionPids(nil); len(got) != 0 {
		t.Errorf("unionPids(nil) = %q", got)
	}
}

func TestDaemonCommandLine(t *testing.T) {
	for _, c := range [][]string{{"/jffs/tailcoop/tailcoop", "tunneld"}, {"tailcoop", "-test.run=^X$", "tunneld"}, {"tunneld"}} {
		if !daemonCommandLine(c) {
			t.Errorf("%q is the daemon's command line", c)
		}
	}
	for _, c := range [][]string{{"tailcoop", "install", "--uninstall"}, {"tailcoop", "rpc", "status"}, {"tailcoop", "/etc/tunneld/x"}, {}, nil} {
		if daemonCommandLine(c) {
			t.Errorf("%q is not the daemon's command line", c)
		}
	}
}

// The uninstall of 0.1.3 looked for the daemon by name only when the pid file was empty. With a
// stale one - the launcher had written the pid of a daemon that died at once - the daemon stayed
// running with the program already removed. The stand-in daemon here is a copy of the test binary
// named tailcoop, started with the argument tunneld, so it is found the way the real one is: by
// name, and it has to prove by its command line that it is the daemon.
func TestStopDaemonBehindStalePidFile(t *testing.T) {
	if os.Getenv("TAILCOOP_TEST_STANDIN_DAEMON") == "1" {
		term := make(chan os.Signal, 1)
		signal.Notify(term, syscall.SIGTERM)
		_ = os.WriteFile(os.Getenv("TAILCOOP_TEST_STANDIN_READY"), []byte("up"), 0o644)
		<-term
		return // gone on SIGTERM, exit code 0: what the daemon does
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	standin := filepath.Join(dir, "tailcoop")
	if b, err := os.ReadFile(self); err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(standin, b, 0o755); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(dir, "ready")
	cmd := exec.Command(standin, "-test.run=^TestStopDaemonBehindStalePidFile$", "tunneld")
	cmd.Env = append(os.Environ(), "TAILCOOP_TEST_STANDIN_DAEMON=1", "TAILCOOP_TEST_STANDIN_READY="+ready)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	waited := make(chan struct{})
	go func() {
		exited <- cmd.Wait()
		close(waited)
	}()
	defer func() {
		// Wait may already have been consumed by the test: only wait for it when it is pending.
		select {
		case <-waited:
		default:
			_ = cmd.Process.Kill()
			<-waited
		}
	}()
	deadline := time.Now().Add(15 * time.Second)
	for len(pidsOf("tailcoop")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the stand-in daemon was not found by name")
		}
		time.Sleep(50 * time.Millisecond)
	}
	for {
		// ready: its SIGTERM handler is in place (before that the signal would just kill it)
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stand-in daemon did not get ready")
		}
		time.Sleep(50 * time.Millisecond)
	}

	oldPidFile := pidFile
	pidFile = filepath.Join(dir, "tunneld.pid")
	defer func() { pidFile = oldPidFile }()
	if err := os.WriteFile(pidFile, []byte("999999\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stopDaemonByPid()

	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("the stand-in daemon exited with %v, want exit code 0", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the daemon behind a stale pid file is still running")
	}
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Errorf("the stale pid file is still there (stat err = %v)", err)
	}
}

// nvram must not be able to hold the program forever: `nvram show` got no answer once on the
// router, and with it every `tailcoop rpc` the plugin page started. The fake here answers `get`
// and never answers anything else, with a child that does not either.
func TestNvramCallsAreBounded(t *testing.T) {
	dir := t.TempDir()
	child := filepath.Join(dir, "child.pid")
	fake := "#!/bin/sh\ncase \"$1\" in\nget) echo koolcenter ;;\n*) sleep 60 &\necho $! > " + child + "\nwait ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "nvram"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// macOS takes a few hundred ms over a script's very first execution (the system looks at new
	// programs first); the router has no such delay. Get it over with before the clock runs.
	if out, err := exec.Command(filepath.Join(dir, "nvram"), "get", "build_name").Output(); err != nil || strings.TrimSpace(string(out)) != "koolcenter" {
		t.Fatalf("the fake nvram does not answer: %q %v", out, err)
	}
	old := nvramLimit
	nvramLimit = time.Second
	defer func() { nvramLimit = old }()

	if got := nvramGet("build_name"); got != "koolcenter" {
		t.Fatalf("an answering nvram must still be read, got %q", got)
	}
	start := time.Now()
	if tomatoScriptSlots() {
		t.Fatal("a nvram that does not answer must not count as Tomato")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("nvram show held the program for %v", d)
	}
	// and what it started is gone with it
	b, err := os.ReadFile(child)
	if err != nil {
		t.Fatalf("the fake nvram left no child pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("the child nvram started (pid %d) is still running", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// set and commit go through the same bound: a hang there is a failed write, not a `tailcoop
	// install` that never returns
	if err := nvramSet("rc_startup", "x"); err == nil {
		t.Fatal("nvram set must count as failed while nvram does not answer")
	}
}
