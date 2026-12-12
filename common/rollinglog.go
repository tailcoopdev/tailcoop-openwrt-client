// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"os"
	"path/filepath"
	"sort"
	"time"
)

// RollingLog is the on-disk log policy per UX §3: 本地滚动 7 天 / 总量 5MB。
// 文件按天命名（tailcoop-YYYYMMDD.log）；超出保留期或总量上限时删除最旧。
// 写入方必须已脱敏（key 仅前缀）——本结构不做内容改写。
type RollingLog struct {
	Dir      string
	MaxTotal int64         // default 5<<20
	MaxAge   time.Duration // default 7*24h
	now      func() time.Time
}

func (l *RollingLog) defaults() {
	if l.MaxTotal <= 0 {
		l.MaxTotal = 5 << 20
	}
	if l.MaxAge <= 0 {
		l.MaxAge = 7 * 24 * time.Hour
	}
	if l.now == nil {
		l.now = time.Now
	}
}

func dayName(t time.Time) string { return "tailcoop-" + t.Format("20060102") + ".log" }

// Write appends p to today's file and prunes old/oversized files.
func (l *RollingLog) Write(p []byte) (int, error) {
	l.defaults()
	if err := os.MkdirAll(l.Dir, 0o700); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(filepath.Join(l.Dir, dayName(l.now())), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n, err := f.Write(p)
	if err == nil {
		l.prune()
	}
	return n, err
}

// logFile is one prunable entry.
type logFile struct {
	name string
	mod  time.Time
	size int64
}

func (l *RollingLog) prune() {
	entries, err := os.ReadDir(l.Dir)
	if err != nil {
		return
	}
	cutoff := l.now().Add(-l.MaxAge)
	var files []logFile
	var total int64
	for _, e := range entries {
		n := e.Name()
		if len(n) != len("tailcoop-20060102.log") || n[:9] != "tailcoop-" {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, logFile{name: filepath.Join(l.Dir, n), mod: info.ModTime(), size: info.Size()})
		total += info.Size()
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for _, f := range files {
		if f.mod.Before(cutoff) || total > l.MaxTotal {
			if os.Remove(f.name) == nil {
				total -= f.size
			}
		}
	}
}

// Files returns the remaining log files oldest-first (诊断导出用)。
func (l *RollingLog) Files() []string {
	l.defaults()
	entries, err := os.ReadDir(l.Dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if len(e.Name()) == len("tailcoop-20060102.log") && e.Name()[:9] == "tailcoop-" {
			out = append(out, filepath.Join(l.Dir, e.Name()))
		}
	}
	sort.Strings(out)
	return out
}
