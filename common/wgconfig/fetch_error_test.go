// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package wgconfig

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 服务端两种错误体都要能解析出真实 code/文案，不能退化成「HTTP 403」。
func TestFetchParsesBothErrorEnvelopes(t *testing.T) {
	cases := []struct {
		name, body string
		wantCode   string
		wantMsg    string
	}{
		{"嵌套信封", `{"error":{"code":"DEVICE_REVOKED","message":"该设备已被停用，请重新登录"}}`, "DEVICE_REVOKED", "该设备已被停用，请重新登录"},
		{"扁平", `{"error":"RATE_LIMITED","message":"请求过于频繁"}`, "RATE_LIMITED", "请求过于频繁"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			_, _, err := Fetch(srv.URL, "g_tok", "cHVi", "dev-1", "", "windows")
			if err == nil {
				t.Fatal("应返回错误")
			}
			var es *ErrServer
			if !errors.As(err, &es) {
				t.Fatalf("应是 ErrServer: %T", err)
			}
			if es.Code != c.wantCode || es.Message != c.wantMsg {
				t.Fatalf("code/message = %q/%q，期望 %q/%q", es.Code, es.Message, c.wantCode, c.wantMsg)
			}
			if strings.Contains(es.Message, "HTTP 403") {
				t.Fatalf("不该退化成状态码: %q", es.Message)
			}
		})
	}
}
