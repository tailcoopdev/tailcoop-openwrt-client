// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseAPIError(t *testing.T) {
	e := ParseAPIError(409, []byte(`{"error":{"code":"DEVICE_LIMIT","message":"免费账号仅限 1 台设备：请先在另一台设备退出登录（或等其离线）后再试","details":{"limit":1,"device":"Mac"}}}`))
	if e.Code != "DEVICE_LIMIT" || e.Status != 409 || e.Details["limit"] != float64(1) {
		t.Fatalf("%+v", e)
	}
	if !strings.Contains(e.Error(), "另一台设备退出登录") {
		t.Fatalf("message must pass through: %q", e.Error())
	}
	if got := ParseAPIError(502, []byte(`<html>bad gateway</html>`)).Error(); got != "HTTP 502" {
		t.Fatalf("non-JSON must degrade to status: %q", got)
	}
	if got := ParseAPIError(401, []byte(`{}`)).Error(); got != "登录已过期，请重新登录" {
		t.Fatalf("401 fallback: %q", got)
	}
}

func TestActivateSurfacesDeviceLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		_, _ = w.Write([]byte(`{"error":{"code":"DEVICE_LIMIT","message":"免费账号仅限 1 台设备","details":{"limit":1}}}`))
	}))
	defer srv.Close()
	_, _, err := ActivateDevice(srv.URL, "g_t", "", "dev", "id-1")
	if err == nil || !strings.Contains(err.Error(), "免费账号仅限 1 台设备") {
		t.Fatalf("activate must surface server message, got %v", err)
	}
}
