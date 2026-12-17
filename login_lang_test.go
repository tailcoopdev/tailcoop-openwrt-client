// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// login_lang_test.go — 邮箱登录发验证码时把页面的语言带给服务端（2026-12-17）：英文页面收英文邮件，
// 其余页面都是中文邮件；不带语言的调用方（命令行、自带控制台）照旧中文。语言取自 rpc 请求里的 lang
// （rpc.go 在分发入口 setUILang），这里直接设置后来验证。
func TestEmailRequestCarriesThePageLanguage(t *testing.T) {
	t.Cleanup(func() { setUILang("zh-cn") })
	var bodies []map[string]string
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/vpn/login/email/request" {
			http.NotFound(w, r)
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		_, _ = w.Write([]byte(`{"expiresIn":600}`))
	}))
	defer svc.Close()

	for _, tc := range []struct{ page, want string }{
		{"en", "en"}, {"en-US", "en"}, {"zh-cn", "zh"}, {"fr", "zh"},
	} {
		setUILang(tc.page)
		bodies = nil
		exp, err := emailRequest(svc.URL, "someone@example.com")
		if err != nil || exp != 600 {
			t.Fatalf("page %q: %d %v", tc.page, exp, err)
		}
		if len(bodies) != 1 {
			t.Fatalf("page %q: %d requests, want 1", tc.page, len(bodies))
		}
		got := bodies[0]
		if got["lang"] != tc.want || got["email"] != "someone@example.com" || got["platform"] != plat.Name() {
			t.Fatalf("page %q: request = %v, want lang %q with the e-mail and the platform as before", tc.page, got, tc.want)
		}
	}

	// 命令行与自带控制台不指明语言：中文。
	setUILang("zh-cn")
	bodies = nil
	if _, err := emailRequest(svc.URL, "someone@example.com"); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 || bodies[0]["lang"] != "zh" {
		t.Fatalf("no language named: request = %v, want lang \"zh\"", bodies)
	}
}
