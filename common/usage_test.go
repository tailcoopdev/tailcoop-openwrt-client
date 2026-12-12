// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFormatBytes(t *testing.T) {
	cases := map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KB", 1536: "1.5 KB", 150 * (1 << 20): "150 MB", 1024 * (1 << 20): "1.0 GB", 999 * (1 << 20): "999 MB"}
	for n, want := range cases {
		if got := FormatBytes(n); got != want {
			t.Errorf("FormatBytes(%d)=%q want %q", n, got, want)
		}
	}
}

func TestUsageRateAndLine(t *testing.T) {
	prev := &Usage{UsedBytes: 1000}
	cur := &Usage{UsedBytes: 4000, QuotaBytes: 150 << 20, CycleEnd: "2026-11-25T00:00:00Z"}
	if r := UsageRate(prev, cur, 10*time.Second); r != 300 {
		t.Fatalf("rate=%v want 300", r)
	}
	if r := UsageRate(cur, prev, time.Second); r != 0 {
		t.Fatalf("counter reset must yield 0, got %v", r)
	}
	line := cur.UsageLine(300)
	if !strings.HasPrefix(line, "本周期已用 3.9 KB / 150 MB") {
		t.Fatalf("line=%q", line)
	}
}

func TestFetchUsageAndHistory(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer u_t" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/vpn/usage":
			w.Write([]byte(`{"usage":[],"since":"2026-11-24T00:00:00Z","cycleEnd":"2026-11-25T00:00:00Z","planId":"free","quotaBytes":157286400,"usedBytes":1234}`))
		case "/vpn/usage/history":
			if r.URL.Query().Get("days") != "7" {
				w.WriteHeader(400)
				return
			}
			w.Write([]byte(`{"history":[{"label":"2026-11-23","rxBytes":1,"txBytes":2,"totalBytes":3}],"quotaBytes":1}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	u, err := FetchUsage(srv.URL, "u_t")
	if err != nil || u.UsedBytes != 1234 || u.QuotaBytes != 157286400 {
		t.Fatalf("usage=%+v err=%v", u, err)
	}
	rows, q, err := FetchUsageHistory(srv.URL, "u_t", 7)
	if err != nil || len(rows) != 1 || q != 1 || rows[0].Total != 3 {
		t.Fatalf("rows=%+v q=%d err=%v", rows, q, err)
	}
	if _, err := FetchUsage(srv.URL, "bad"); err == nil {
		t.Fatal("want 401 error")
	}
	if txt := HistoryText(rows); !strings.Contains(txt, "26-11-23") || !strings.Contains(txt, "合计 3 B") {
		t.Fatalf("HistoryText=%q", txt)
	}
}
