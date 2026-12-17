// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import "testing"

// TestRegionNameForPrecedence：状态行地区取法（UX §2 出口地区来自服务端下发）——
// 偏好区域码 > 服务端 clientConfig.exitRegion > regions.json 覆盖 > 内置表 > 「出口节点」。
// 内置 IP 表已刻意清空（100.64.0.2 曾被错标为「香港」：IP 已漂移到 .5，且 207 实际落美国 LAX）。
func TestRegionNameForPrecedence(t *testing.T) {
	over := map[string]string{"100.64.0.9": "新加坡"}
	cases := []struct{ name, regionCode, exitRegion, exitNode, want string }{
		{"用户偏好区域优先于服务端默认出口区域", "us", "hk", "100.64.0.9", "美国·波士顿"},
		{"服务端 exitRegion（区域码）次之", "", "us", "100.64.0.9", "美国·波士顿"},
		{"regions.json 覆盖给旧服务端兜底", "", "", "100.64.0.9", "新加坡"},
		{"内置表已清空：旧 .2 不再标香港", "", "", "100.64.0.2", "出口节点"},
		{"现役 .5 同样不再猜地区", "", "", "100.64.0.5", "出口节点"},
		{"未知区域码原样显示（兼容直接下发地名的服务端）", "", "香港", "", "香港"},
		{"生产默认出口 usw → 美国西部（207 实际落 LAX）", "", "usw", "100.64.0.5", "美国西部"},
	}
	for _, c := range cases {
		if got := RegionNameFor(c.regionCode, c.exitRegion, c.exitNode, over); got != c.want {
			t.Errorf("%s: RegionNameFor(%q,%q,%q) = %q, want %q", c.name, c.regionCode, c.exitRegion, c.exitNode, got, c.want)
		}
	}
}

// TestConfigRegionName：Config 方法与 nil 安全。
func TestConfigRegionName(t *testing.T) {
	var nilCfg *Config
	if got := nilCfg.RegionName(nil); got != "出口节点" {
		t.Fatalf("nil config region = %q", got)
	}
	cfg := &Config{ExitNode: "100.64.0.5", ExitRegion: "us"}
	if got := cfg.RegionName(nil); got != "美国·波士顿" {
		t.Fatalf("exitRegion us → %q", got)
	}
	cfg.RegionCode = "hk"
	if got := cfg.RegionName(nil); got != "香港" {
		t.Fatalf("preferred hk should win → %q", got)
	}
}

// TestParseExitRegion：契约新增字段（clientConfig.exitRegion，2026-11-27）按契约原文形态解析。
func TestParseExitRegion(t *testing.T) {
	raw := `{"orderId":"o","activation":{"key":"k"},"clientConfig":{"loginServer":"https://c","exitNode":"100.64.0.5","acceptDns":false,"exitRegion":"us","exits":[{"region":"us","hostname":"hs-exitnode-us"}]}}`
	_, cc, err := ParseActivateResponse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if cc.ExitRegion != "us" || cc.ExitNode != "100.64.0.5" || len(cc.Exits) != 1 {
		t.Fatalf("clientConfig = %+v", cc)
	}
}
