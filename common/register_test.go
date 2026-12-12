// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestRegister_OK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/vpn/register" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		w.Write([]byte(`{"token":"u_abcdefghijklmnopqrstuvwxyz234567","planId":"free"}`))
	}))
	defer srv.Close()
	tok, err := Register(srv.URL + "/") // 尾斜杠归一
	if err != nil || tok != "u_abcdefghijklmnopqrstuvwxyz234567" {
		t.Fatalf("tok=%q err=%v", tok, err)
	}
}

func TestRegister_ServerErrorAndInvalidToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	if _, err := Register(srv.URL); err == nil {
		t.Fatal("want error on 429")
	}
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"token":"garbage"}`))
	}))
	defer srv2.Close()
	if _, err := Register(srv2.URL); err == nil {
		t.Fatal("want error on invalid token")
	}
}

func TestTokenFile_RoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "TailCoop", "token")
	SaveTokenFile(p, "u_abc123xyz")
	if LoadTokenFile(p) != "u_abc123xyz" {
		t.Fatalf("roundtrip got %q", LoadTokenFile(p))
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("perm=%v want 0600", fi.Mode().Perm())
	}
	os.WriteFile(p, []byte("bad\n"), 0o600)
	if LoadTokenFile(p) != "" {
		t.Fatal("invalid token must be rejected")
	}
}
