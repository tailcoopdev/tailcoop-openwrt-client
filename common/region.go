// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"encoding/json"
	"os"
)

// regionByIP 内置 tailnet IP → 地区表：**刻意留空**。历史上曾把 100.64.0.2/.8 写成「香港」，但
// (1) ephemeral 出口重注册后 IP 会漂移（现役默认出口已从 .2 变为 .5），(2) 207 的出口实际落在美国 LAX
// （cloudflare trace 实测）而非香港。地区以服务端 clientConfig.exitRegion / exits[].region 为准
// （取法见 RegionNameFor）；这里只保留 regions.json 覆盖通道给旧服务端兜底。
var regionByIP = map[string]string{}

func LoadRegionOverrides(stateDir string) map[string]string {
	out := map[string]string{}
	data, err := os.ReadFile(stateDir + "/regions.json")
	if err != nil {
		return out
	}
	_ = json.Unmarshal(data, &out)
	return out
}

// RegionFor returns the user-facing region label for an exit-node IP
// (overrides first, then the built-in table, else 「出口节点」).
func RegionFor(ip string, overrides map[string]string) string {
	if name, ok := overrides[ip]; ok && name != "" {
		return name
	}
	if name, ok := regionByIP[ip]; ok {
		return name
	}
	return "出口节点"
}

// RegionNameFor is the single way to derive the status-line region label
// (UX §2: 出口地区来自服务端下发，客户端不自造). Precedence:
//  1. regionCode - the user's preferred region (P4-1r 选点), a region CODE;
//  2. exitRegion - the server-handed region CODE of the default exit
//     (clientConfig.exitRegion, 2026-11-27);
//  3. overrides  - regions.json / built-in IP table (legacy servers only);
//  4. 「出口节点」.
//
// Region codes map through RegionLabel (unknown codes render as-is, so a
// server that already sends a display label keeps working).
func RegionNameFor(regionCode, exitRegion, exitNode string, overrides map[string]string) string {
	if regionCode != "" {
		return RegionLabel(regionCode)
	}
	if exitRegion != "" {
		return RegionLabel(exitRegion)
	}
	return RegionFor(exitNode, overrides)
}

// RegionName applies RegionNameFor to a resolved Config (nil-safe).
func (c *Config) RegionName(overrides map[string]string) string {
	if c == nil {
		return RegionNameFor("", "", "", overrides)
	}
	return RegionNameFor(c.RegionCode, c.ExitRegion, c.ExitNode, overrides)
}

// RegionLabel maps a region CODE (hk/sg/us…，来自服务端下发 exits) to the
// user-facing label; unknown codes render as-is.
func RegionLabel(code string) string {
	if label, ok := map[string]string{
		"hk": "香港", "sg": "新加坡", "us": "美国", "usw": "美国西部", "jp": "日本", "de": "德国",
	}[code]; ok {
		return label
	}
	return code
}

// ExitForRegion 按区域码在服务端下发的 exits 中查找出口候选（P4-1r 卡面
// 要求的具名入口）。找到返回条目与 true；未下发 exits 或码不存在返回 false
// （调用方回落单 exitNode IP 直解，保持向后兼容）。解析为 stable-id 由
// FindExitNodeByHostname 负责（Live 状态下经 LocalAPI 完成）。
func ExitForRegion(cfg *Config, region string) (ExitEntry, bool) {
	if cfg == nil || region == "" {
		return ExitEntry{}, false
	}
	for _, e := range cfg.Exits {
		if e.Region == region {
			return e, true
		}
	}
	return ExitEntry{}, false
}
