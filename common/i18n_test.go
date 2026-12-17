// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"errors"
	"strings"
	"testing"
)

// i18n_test.go — 路由器页面双语（zh / en）后，公共库里「按语言取名」与「服务端错误的英文」
// （2026-12-16）。旧的取法（RegionLabel / DisplayName / APIError.Error）一个字都不变。

func TestRegionLabelInFollowsTheLanguage(t *testing.T) {
	cases := []struct {
		name, code, label, labelEn string
		english                    bool
		want                       string
	}{
		{"中文页面：服务端的中文名", "usw", "美国西部", "US West", false, "美国西部"},
		{"英文页面：服务端的英文名", "usw", "美国西部", "US West", true, "US West"},
		{"英文页面，服务端没给英文名：内置的英文名", "phx", "美国·凤凰城", "", true, "US · Phoenix"},
		{"英文页面，不认识的区域码：中文的名，而不是一个光秃秃的码", "zzz", "自定义", "", true, "自定义"},
		{"英文页面，什么都不知道：区域码", "zzz", "", "", true, "zzz"},
		{"中文页面，服务端没给名字：内置的中文名", "usw", "", "", false, "美国西部"},
		{"中文页面，不认识的区域码：原样", "zzz", "", "", false, "zzz"},
	}
	for _, c := range cases {
		if got := RegionLabelIn(c.code, c.label, c.labelEn, c.english); got != c.want {
			t.Errorf("%s: RegionLabelIn(%q,%q,%q,%v) = %q, want %q", c.name, c.code, c.label, c.labelEn, c.english, got, c.want)
		}
	}
	if RegionLabelEN("phx") != "US · Phoenix" || RegionLabelEN("zzz") != "zzz" || RegionLabelEN("hk") != "Hong Kong" {
		t.Errorf("RegionLabelEN: %q %q %q", RegionLabelEN("phx"), RegionLabelEN("zzz"), RegionLabelEN("hk"))
	}
	// The Chinese table is as it always was, except us: its machine is in Boston, so its built-in name says so (0.1.5).
	for code, want := range map[string]string{"hk": "香港", "sg": "新加坡", "us": "美国·波士顿", "usw": "美国西部", "jp": "日本", "de": "德国", "phx": "phx", "zzz": "zzz"} {
		if got := RegionLabel(code); got != want {
			t.Errorf("RegionLabel(%q) = %q, want %q", code, got, want)
		}
	}
}

func TestRegionNameForInEnglish(t *testing.T) {
	over := map[string]string{"100.64.0.9": "新加坡"}
	cases := []struct {
		name, regionCode, exitRegion, exitNode, want string
	}{
		{"偏好区域码", "fra", "", "", "Germany · Frankfurt"},
		{"服务端的 exitRegion", "", "ams", "", "Netherlands · Amsterdam"},
		{"不认识的码原样", "", "香港", "", "香港"},
		{"旧服务端的 IP 表只有中文：不猜地区", "", "", "100.64.0.9", "Exit node"},
	}
	for _, c := range cases {
		if got := RegionNameForIn(c.regionCode, c.exitRegion, c.exitNode, over, true); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		// The Chinese way is the old function, to the letter.
		if got, want := RegionNameForIn(c.regionCode, c.exitRegion, c.exitNode, over, false), RegionNameFor(c.regionCode, c.exitRegion, c.exitNode, over); got != want {
			t.Errorf("%s: Chinese: %q, want %q", c.name, got, want)
		}
	}
}

func TestPlanDisplayNameIn(t *testing.T) {
	both := Plan{PlanID: "day_10g", Name: "Day Pass 10G", NameCN: "单日 10G"}
	if both.DisplayName() != "单日 10G" || both.DisplayNameIn(false) != "单日 10G" {
		t.Errorf("the Chinese name is the old one: %q / %q", both.DisplayName(), both.DisplayNameIn(false))
	}
	if both.DisplayNameIn(true) != "Day Pass 10G" {
		t.Errorf("English page: %q", both.DisplayNameIn(true))
	}
	if got := (Plan{PlanID: "x", Name: "Only English"}).DisplayNameIn(true); got != "Only English" {
		t.Errorf("a plan without a Chinese name: %q", got)
	}
	if got := (Plan{PlanID: "x", NameCN: "只有中文"}).DisplayNameIn(true); got != "只有中文" {
		t.Errorf("a plan without an English name falls back to the Chinese one: %q", got)
	}
	if got := (Plan{PlanID: "p1"}).DisplayNameIn(true); got != "p1" {
		t.Errorf("no names at all: %q", got)
	}
}

func TestAPIErrorEnglish(t *testing.T) {
	e := ParseAPIError(429, []byte(`{"error":{"code":"RATE_LIMITED","message":"请求过于频繁，请稍后再试","messageEn":"Too many requests, please try again later"}}`))
	if e.Error() != "请求过于频繁，请稍后再试" || e.English() != "Too many requests, please try again later" {
		t.Errorf("a service error with English: %q / %q", e.Error(), e.English())
	}
	old := ParseAPIError(409, []byte(`{"error":{"code":"DEVICE_LIMIT","message":"设备数已达上限"}}`))
	if old.MessageEN != "" || old.English() != old.Error() {
		t.Errorf("a service error without English stays as it is: %+v / %q", old, old.English())
	}
	revoked := ParseAPIError(403, []byte(`{"error":{"code":"DEVICE_REVOKED","message":"该设备已从账号移除，请重新登录"}}`))
	if revoked.Error() != "设备已被踢出，请重新登录" || revoked.English() != "The device was signed out, sign in again" {
		t.Errorf("a removed device: %q / %q", revoked.Error(), revoked.English())
	}
	noBody := ParseAPIError(503, []byte(`<html>bad gateway</html>`))
	if noBody.Error() != "服务暂不可用，请稍后再试" || noBody.English() != "The service is temporarily unavailable, please try again later" {
		t.Errorf("no error envelope: %q / %q", noBody.Error(), noBody.English())
	}
}

// The failures the library words itself carry their English next to the Chinese: Error() is the
// Chinese every client has shown, English() the same for a page in English. The cause is kept.
func TestBilingualErrKeepsChineseAndCarriesEnglish(t *testing.T) {
	cause := errors.New("dial tcp 127.0.0.1:1: connect: connection refused")
	err := bilingualErr("用量请求失败", "usage request failed", cause)
	if err.Error() != "用量请求失败: "+cause.Error() {
		t.Errorf("the Chinese wording changed: %q", err.Error())
	}
	if !errors.Is(err, cause) {
		t.Error("the cause must still be found through errors.Is")
	}
	b, ok := err.(interface{ English() string })
	if !ok || b.English() != "usage request failed: "+cause.Error() {
		t.Errorf("English: %v / %q", ok, b)
	}
	// A service error inside: its own English is used.
	api := &APIError{Code: "RATE_LIMITED", Message: "请求过于频繁", MessageEN: "Too many requests"}
	if got := bilingualErr("套餐拉取失败", "plans could not be read", api).(interface{ English() string }).English(); got != "plans could not be read: Too many requests" {
		t.Errorf("a service error inside: %q", got)
	}
	if got := bilingualText("服务端未返回订单号", "the service returned no order number"); got.Error() != "服务端未返回订单号" || got.(interface{ English() string }).English() != "the service returned no order number" {
		t.Errorf("a sentence without a cause: %q", got)
	}
	// The call sites: nothing listens on port 1.
	for _, c := range []struct {
		name string
		call func() error
		zh   string
		en   string
	}{
		{"usage", func() error { _, err := FetchUsage("http://127.0.0.1:1", "tok"); return err }, "用量请求失败: ", "usage request failed: "},
		{"plans", func() error { _, err := FetchPlans("http://127.0.0.1:1", "tok"); return err }, "套餐拉取失败: ", "plans could not be read: "},
		{"purchase settings", func() error { _, err := FetchPayConfig("http://127.0.0.1:1", "tok"); return err }, "购买配置拉取失败: ", "purchase settings could not be read: "},
	} {
		err := c.call()
		if err == nil {
			t.Fatalf("%s: want a failure", c.name)
		}
		if !strings.HasPrefix(err.Error(), c.zh) {
			t.Errorf("%s: Chinese = %q, want the prefix %q", c.name, err.Error(), c.zh)
		}
		en, ok := err.(interface{ English() string })
		if !ok || !strings.HasPrefix(en.English(), c.en) {
			t.Errorf("%s: English = %v / %q, want the prefix %q", c.name, ok, en, c.en)
		}
	}
}
