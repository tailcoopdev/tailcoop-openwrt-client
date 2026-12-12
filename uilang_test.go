// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"testing"
	"unicode"
)

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

// The LuCI page names its language in every rpc request ("lang"); the texts of the answer follow
// it, and a request without it (CLI, web console) keeps Chinese.
func TestRPCAnswersInTheLanguageOfThePage(t *testing.T) {
	defer func() { uiLang = "zh" }()
	// An address without "@" fails validation before anything is sent.
	send := func(arg string) string {
		out, _ := rpcDispatch("login-email-request", arg).(map[string]any)
		err, _ := out["error"].(string)
		return err
	}
	// A process that was never told a language (CLI, web console) answers in Chinese.
	if got := send(`{"email":"nope","acceptTerms":true}`); got != "请输入邮箱地址" {
		t.Fatalf("no language: error = %q, want Chinese", got)
	}
	for lang, want := range map[string]string{
		`{"lang":"zh-cn","email":"nope","acceptTerms":true}`:  "请输入邮箱地址",
		`{"lang":"en","email":"nope","acceptTerms":true}`:     "Please enter an email address",
		`{"lang":"en-US","email":"nope","acceptTerms":true}`:  "Please enter an email address",
		`{"lang":" auto ","email":"nope","acceptTerms":true}`: "请输入邮箱地址",
	} {
		if got := send(lang); got != want {
			t.Fatalf("%s: error = %q, want %q", lang, got, want)
		}
	}
	// Whatever came before, the language of the request decides.
	for _, c := range [][2]string{
		{"en", "Please enter an email address"},
		{"zh-cn", "请输入邮箱地址"},
		{"en", "Please enter an email address"},
	} {
		if got := send(`{"lang":"` + c[0] + `","email":"nope","acceptTerms":true}`); got != c[1] {
			t.Fatalf("after other languages, lang %q: error = %q, want %q", c[0], got, c[1])
		}
	}
	// Terms not accepted goes the same way; the request does not reach the service either.
	uiLang = "en"
	out, _ := rpcDispatch("login-activate", `{"lang":"en","token":"x"}`).(map[string]any)
	if want := "Please accept the Terms of Service, Privacy Policy and Refund Policy first"; out["error"] != want {
		t.Fatalf("terms error in English = %v, want %q", out["error"], want)
	}
	out, _ = rpcDispatch("login-activate", `{"lang":"zh-cn","token":"x"}`).(map[string]any)
	if want := "请先勾选同意服务条款 / 隐私政策 / 退款政策"; out["error"] != want {
		t.Fatalf("terms error in Chinese = %v, want %q", out["error"], want)
	}
}

// The self-test, the legal links and the plan period are texts of their own.
func TestPageTextsInBothLanguages(t *testing.T) {
	defer func() { uiLang = "zh" }()
	uiLang = "en"
	names := map[string]check{}
	for _, c := range doctorChecks() {
		names[c.Name] = c
	}
	for _, name := range []string{"System clock", "ip command", "CA root certificates", "tunneld daemon", "Sign-in"} {
		c, ok := names[name]
		if !ok {
			t.Fatalf("English self-test has no %q: %v", name, names)
		}
		if hasHan(c.Detail) {
			t.Fatalf("English self-test %q has a Chinese detail: %q", name, c.Detail)
		}
	}
	if got := planPeriodLabel(30); got != "month" {
		t.Fatalf("planPeriodLabel(30) = %q in English, want month", got)
	}
	for i, want := range []string{"Terms of Service", "Privacy Policy", "Refund Policy"} {
		if got := legalLinks("")[i].Label; got != want {
			t.Fatalf("legal link %d = %q in English, want %q", i, got, want)
		}
	}

	uiLang = "zh"
	names = map[string]check{}
	for _, c := range doctorChecks() {
		names[c.Name] = c
	}
	for _, name := range []string{"系统时间", "ip 命令", "CA 根证书", "tunneld 守护进程", "登录态"} {
		if _, ok := names[name]; !ok {
			t.Fatalf("Chinese self-test has no %q: %v", name, names)
		}
	}
	if got := planPeriodLabel(30); got != "月" {
		t.Fatalf("planPeriodLabel(30) = %q in Chinese, want 月", got)
	}
	if got := legalLinks("")[0].Label; got != "服务条款" {
		t.Fatalf("legal link = %q in Chinese, want 服务条款", got)
	}
}
