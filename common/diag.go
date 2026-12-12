// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"archive/zip"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Redact replaces every occurrence of secret with its first-10-char prefix
// (UX §3：日志无 key 明文，仅前缀)。
func Redact(s, secret string) string {
	if secret == "" {
		return s
	}
	prefix := secret
	if len(prefix) > 10 {
		prefix = prefix[:10]
	}
	out := ""
	for {
		i := indexOf(s, secret)
		if i < 0 {
			return out + s
		}
		out += s[:i] + prefix + "…"
		s = s[i+len(secret):]
	}
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// ExportDiagnostics writes a sanitized zip (logs + meta) to outZip.
// 只包含滚动日志与脱敏元信息——不含 state 目录、不含任何凭据文件。
func ExportDiagnostics(logDir, outZip, note string) error {
	if err := os.MkdirAll(filepath.Dir(outZip), 0o700); err != nil {
		return err
	}
	f, err := os.Create(outZip)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(f)
	meta := fmt.Sprintf("TailCoop 诊断包\n生成时间: %s\n%s\n", time.Now().Format(time.RFC3339), note)
	if w, err := zw.Create("meta.txt"); err == nil {
		_, _ = w.Write([]byte(meta))
	}
	for _, p := range (&RollingLog{Dir: logDir}).Files() {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if w, err := zw.Create("logs/" + filepath.Base(p)); err == nil {
			_, _ = w.Write(data)
		}
	}
	err = zw.Close()
	cerr := f.Close()
	if err != nil {
		return err
	}
	return cerr
}
