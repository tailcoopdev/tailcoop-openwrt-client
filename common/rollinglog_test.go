// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRollingLogWritePruneRedact(t *testing.T) {
	dir := t.TempDir()
	l := &RollingLog{Dir: dir, MaxTotal: 2048, MaxAge: 7 * 24 * time.Hour, now: func() time.Time {
		return time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	}}
	secret := "hskey-auth-VERYSECRET123"
	line := Redact("connect ok key="+secret+"\n", secret)
	if strings.Contains(line, "VERYSECRET") {
		t.Fatalf("redaction failed: %s", line)
	}
	if _, err := l.Write([]byte(line)); err != nil {
		t.Fatal(err)
	}
	// 过期文件应被清除（写入后回拨 mtime 至 8 天前）
	old := filepath.Join(dir, "tailcoop-20261101.log")
	if err := os.WriteFile(old, []byte("stale\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stale := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(old, stale, stale); err != nil {
		t.Fatal(err)
	}
	l.prune()
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("stale log not pruned")
	}
	if files := l.Files(); len(files) != 1 || !strings.Contains(files[0], "20261123") {
		t.Fatalf("files = %v", files)
	}
}
