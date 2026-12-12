// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 设备码登录全流程：发起 → 打开浏览器 → 轮询两次 pending → 取到 g_ 令牌。
func TestDeviceLogin_FullFlow(t *testing.T) {
	var polls atomic.Int32
	var opened atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/vpn/login/device":
			if r.Method != http.MethodPost {
				t.Errorf("method %s", r.Method)
			}
			_, _ = w.Write([]byte(`{"deviceCode":"dc-123","userCode":"ABCD-EFGH","verificationUrl":"https://x/login?user_code=ABCD-EFGH","expiresIn":600,"interval":1}`))
		case "/vpn/login/device/poll":
			if got := r.URL.Query().Get("deviceCode"); got != "dc-123" {
				t.Errorf("deviceCode=%q", got)
			}
			if polls.Add(1) <= 2 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":"authorization_pending","message":"等待"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"token":"g_abcdefghijklmnop","userId":"gg_1","planId":"free","quotaBytes":157286400,"expiresAt":"2026-12-26T00:00:00Z"}`))
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	res, err := DeviceLogin(context.Background(), DeviceLoginOptions{
		SvcBase: srv.URL, Interval: 10 * time.Millisecond,
		OpenBrowser: func(url string) error { opened.Store(url); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Token != "g_abcdefghijklmnop" || res.UserID != "gg_1" || res.QuotaBytes != 157286400 {
		t.Fatalf("result: %+v", res)
	}
	if opened.Load() != "https://x/login?user_code=ABCD-EFGH" {
		t.Fatalf("browser url: %v", opened.Load())
	}
	if polls.Load() != 3 {
		t.Fatalf("polls=%d", polls.Load())
	}
}

func TestDeviceLogin_ExpiredAndStartError(t *testing.T) {
	expired := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/vpn/login/device" {
			_, _ = w.Write([]byte(`{"deviceCode":"dc","userCode":"ABCD-EFGH","verificationUrl":"https://x/login?user_code=ABCD-EFGH","expiresIn":600,"interval":1}`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"expired","message":"过期"}}`))
	}))
	defer expired.Close()
	if _, err := DeviceLogin(context.Background(), DeviceLoginOptions{SvcBase: expired.URL, Interval: time.Millisecond}); !errors.Is(err, ErrDeviceLoginExpired) {
		t.Fatalf("want ErrDeviceLoginExpired, got %v", err)
	}

	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"ANON_DISABLED","message":"请登录"}}`))
	}))
	defer closed.Close()
	_, err := DeviceLogin(context.Background(), DeviceLoginOptions{SvcBase: closed.URL})
	if err == nil || !strings.Contains(err.Error(), "请登录") {
		t.Fatalf("start error: %v", err)
	}
}

// EnsureToken：env → 文件 → 设备码登录（保存到文件）。
func TestEnsureToken_OrderAndSave(t *testing.T) {
	dir := t.TempDir()
	tf := filepath.Join(dir, "token")
	getenv := func(string) string { return "" }
	if tok, _ := EnsureToken(context.Background(), "http://127.0.0.1:1", tf, func(k string) string {
		if k == "TAILCOOP_TOKEN" {
			return "g_fromenv"
		}
		return ""
	}, nil, nil); tok != "g_fromenv" {
		t.Fatalf("env token: %q", tok)
	}
	if err := SaveTokenFile(tf, "g_fromfile"); err != nil {
		t.Fatal(err)
	}
	if tok, _ := EnsureToken(context.Background(), "http://127.0.0.1:1", tf, getenv, nil, nil); tok != "g_fromfile" {
		t.Fatalf("file token: %q", tok)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/vpn/login/device" {
			_, _ = w.Write([]byte(`{"deviceCode":"dc","userCode":"ABCD-EFGH","verificationUrl":"https://x/login?user_code=ABCD-EFGH","expiresIn":600,"interval":1}`))
			return
		}
		_, _ = w.Write([]byte(`{"token":"g_fresh","userId":"gg_2"}`))
	}))
	defer srv.Close()
	tf2 := filepath.Join(dir, "token2")
	tok, err := EnsureToken(context.Background(), srv.URL, tf2, getenv, nil, func(string) error { return nil })
	if err != nil || tok != "g_fresh" {
		t.Fatalf("device login: %q %v", tok, err)
	}
	if b, err := os.ReadFile(tf2); err != nil || strings.TrimSpace(string(b)) != "g_fresh" {
		t.Fatalf("token file: %q %v", b, err)
	}
}
