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

// 2① / 2②: a power cut under the old in-place write left state.json empty or half written, and
// with it the box lost auto-connect for good. Writes are tmp+fsync+rename now, and the previous
// good copy is the way back in.
func TestSaveStateIsAtomicAndKeepsThePreviousCopy(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TAILCOOP_STATE_DIR", dir)
	main, bak := filepath.Join(dir, "state.json"), filepath.Join(dir, "state.json"+stateBackup)

	first := &State{SvcBase: "https://one.example", Token: "g_one", DeviceID: "owrt-1", DeviceName: "owrt-1"}
	if err := saveState(first); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bak); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a first save must not invent a previous copy: %v", err)
	}
	second := &State{SvcBase: "https://two.example", Token: "g_two", DeviceID: "owrt-2", DeviceName: "owrt-2", Enabled: true}
	if err := saveState(second); err != nil {
		t.Fatal(err)
	}
	if got, err := loadState(); err != nil || got.Token != "g_two" || !got.Enabled {
		t.Fatalf("main file = %+v %v", got, err)
	}
	if b, err := os.ReadFile(bak); err != nil {
		t.Fatal(err)
	} else if prev, err := parseState(b); err != nil || prev.Token != "g_one" || prev.Enabled {
		t.Fatalf("previous copy = %+v %v, want the first state", prev, err)
	}
	for _, p := range []string{main, bak} {
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %v, want 0600", p, fi.Mode().Perm())
		}
	}
	// The main file as a power cut under the old write left it: the copy is the way back in.
	for _, junk := range []string{"", `{ "svc": "https://tw`, "not json"} {
		if err := os.WriteFile(main, []byte(junk), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := loadState()
		if err != nil || got.Token != "g_one" {
			t.Fatalf("junk %q: loadState = %+v %v, want the previous copy", junk, got, err)
		}
	}
	// An incomplete main file is as unusable as a broken one.
	if err := os.WriteFile(main, []byte(`{"svc":"https://x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := loadState(); err != nil || got.Token != "g_one" {
		t.Fatalf("incomplete main: loadState = %+v %v, want the previous copy", got, err)
	}
	// Both unusable: an error, naming the main file's problem.
	_ = os.WriteFile(bak, []byte("junk"), 0o600)
	_ = os.WriteFile(main, []byte(""), 0o600)
	if _, err := loadState(); err == nil || !strings.Contains(err.Error(), "损坏") {
		t.Fatalf("corrupt main and copy: loadState = %v, want the corrupt-state error", err)
	}
	// No main file means logged out, copy or not: logout must be final. The leftover copy still
	// holds credentials, so it goes too.
	if err := saveState(second); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(main); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(); !errors.Is(err, errNoState) {
		t.Fatalf("loadState without a main file = %v, want not signed in", err)
	}
	if _, err := os.Stat(bak); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an orphaned copy with credentials must be removed: %v", err)
	}
	if loggedIn() {
		t.Fatal("loggedIn must be false without a main file")
	}
	// No temp files left behind by any of the above.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}

// 2②: a corrupt main file never becomes "the previous copy".
func TestSaveStateDoesNotBackUpACorruptMainFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TAILCOOP_STATE_DIR", dir)
	main, bak := filepath.Join(dir, "state.json"), filepath.Join(dir, "state.json"+stateBackup)
	for _, tok := range []string{"g_one", "g_two"} {
		if err := saveState(&State{SvcBase: "https://x.example", Token: tok, DeviceID: "owrt", DeviceName: "owrt"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(main, []byte("{ half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := saveState(&State{SvcBase: "https://x.example", Token: "g_three", DeviceID: "owrt", DeviceName: "owrt"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := loadState(); got.Token != "g_three" {
		t.Fatalf("main = %s, want the new state", got.Token)
	}
	if b, _ := os.ReadFile(bak); strings.Contains(string(b), "half") || !strings.Contains(string(b), "g_one") {
		t.Fatalf("the corrupt file overwrote the good copy: %q", b)
	}
}

// 2③: a state file that cannot be read at all (permissions, I/O) is not "logged out": loadState
// used to answer the login hint for every read error, and the maintain loop ends on that one.
func TestLoadStateUnreadableIsNotLoggedOut(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads through any mode bits")
	}
	dir := t.TempDir()
	t.Setenv("TAILCOOP_STATE_DIR", dir)
	if err := saveState(&State{SvcBase: "https://x.example", Token: "g_x", DeviceID: "owrt-x", DeviceName: "owrt-x"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, err := loadState()
	if err == nil || errors.Is(err, errNoState) || !strings.Contains(err.Error(), "读取失败") {
		t.Fatalf("loadState on an unreadable file = %v, want a read error the loop keeps reporting", err)
	}
}

// 5: logout used to drop the Remove errors and answer nil, so a box whose credentials could not
// be deleted looked logged out. The first real error comes back now, and so does anything that
// is still on disk afterwards.
func TestClearStateReportsWhatItCouldNotRemove(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TAILCOOP_STATE_DIR", dir)
	if err := clearState(); err != nil {
		t.Fatalf("nothing to remove must be fine: %v", err)
	}
	s := &State{SvcBase: "https://x.example", Token: "g_x", DeviceID: "owrt-x", DeviceName: "owrt-x"}
	for i := 0; i < 2; i++ { // the second save leaves a previous copy
		if err := saveState(s); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(keyPath(), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := clearState(); err != nil {
		t.Fatalf("clearState: %v", err)
	}
	for _, p := range []string{statePath(), statePath() + stateBackup, keyPath()} {
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s survived logout: %v", p, err)
		}
	}
	if loggedIn() {
		t.Fatal("still logged in after clearState")
	}

	// A key that cannot be removed (a directory in its place): the error names it.
	if err := saveState(s); err != nil {
		t.Fatal(err)
	}
	stubborn := keyPath()
	if err := os.Mkdir(stubborn, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stubborn, "x"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := clearState()
	if err == nil || !strings.Contains(err.Error(), "wg.key") {
		t.Fatalf("clearState with an undeletable key = %v, want an error naming wg.key", err)
	}
	if _, err := os.Stat(statePath()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("what could be removed must be gone: %v", err)
	}
	if err := os.RemoveAll(stubborn); err != nil {
		t.Fatal(err)
	}
	if err := clearState(); err != nil {
		t.Fatalf("once the obstacle is gone: %v", err)
	}

	// The state file itself undeletable: that error comes back too (not only the key's).
	stubbornState := statePath()
	if err := os.MkdirAll(filepath.Join(stubbornState, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stubbornState, "inner", "x"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := clearState(); err == nil || !strings.Contains(err.Error(), "state.json") {
		t.Fatalf("clearState with an undeletable state = %v, want an error naming state.json", err)
	}
	if err := os.RemoveAll(stubbornState); err != nil {
		t.Fatal(err)
	}
}
