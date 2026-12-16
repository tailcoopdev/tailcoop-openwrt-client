// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"fmt"
	"net/http"
	"strings"
	"time"
)

// 流量统计客户端侧（2026-11-24）：/vpn/usage（实时，当前周期）与 /vpn/usage/history?days=N（历史周期）。

type UsageDevice struct {
	DeviceID   string `json:"deviceId"`
	NodeID     int64  `json:"nodeId"`
	Name       string `json:"name"`
	RxBytes    int64  `json:"rxBytes"`
	TxBytes    int64  `json:"txBytes"`
	PlanID     string `json:"planId"`
	QuotaBytes int64  `json:"quotaBytes"`
	CycleStart string `json:"cycleStart"`
	CycleEnd   string `json:"cycleEnd"`
}

type Usage struct {
	Usage       []UsageDevice `json:"usage"`
	Since       string        `json:"since"`
	GeneratedAt string        `json:"generatedAt"`
	CycleStart  string        `json:"cycleStart"`
	CycleEnd    string        `json:"cycleEnd"`
	PlanID      string        `json:"planId"`
	QuotaBytes  int64         `json:"quotaBytes"`
	UsedBytes   int64         `json:"usedBytes"`
}

type UsageHistoryRow struct {
	Label    string `json:"label"`
	RxBytes  int64  `json:"rxBytes"`
	TxBytes  int64  `json:"txBytes"`
	Total    int64  `json:"totalBytes"`
	CycleEnd string `json:"cycleEnd,omitempty"`
	Current  bool   `json:"current"`
}

func usageGet(svcBase, token, path string, out any) error {
	req, err := payRequest(svcBase, path, token)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return bilingualErr("用量请求失败", "usage request failed", err)
	}
	if err := decodePayBody(resp, out); err != nil {
		return bilingualErr("用量拉取失败", "usage could not be read", err)
	}
	return nil
}

// FetchUsage 当前周期实时用量。
func FetchUsage(svcBase, token string) (*Usage, error) {
	var u Usage
	if err := usageGet(svcBase, token, "/vpn/usage", &u); err != nil {
		return nil, err
	}
	return &u, nil
}

// FetchUsageHistory 历史周期用量（days=最近 N 个自然日含今日，1..365，默认 30）。
func FetchUsageHistory(svcBase, token string, days int) ([]UsageHistoryRow, int64, error) {
	if days <= 0 || days > 365 {
		days = 30
	}
	var out struct {
		History    []UsageHistoryRow `json:"history"`
		QuotaBytes int64             `json:"quotaBytes"`
	}
	if err := usageGet(svcBase, token, fmt.Sprintf("/vpn/usage/history?days=%d", days), &out); err != nil {
		return nil, 0, err
	}
	return out.History, out.QuotaBytes, nil
}

// FormatBytes 字节人类可读（与移动端 UiFormat 同口径：B/KB/MB/GB，一位小数，≥100 取整）。
func FormatBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	v := float64(n) / 1024
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if v >= 100 {
		return fmt.Sprintf("%.0f %s", v, units[i])
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// FormatRate 速率（字节/秒）。
func FormatRate(bytesPerSec float64) string {
	if bytesPerSec < 1 {
		return "0 KB/s"
	}
	return FormatBytes(int64(bytesPerSec)) + "/s"
}

// UsageLine 托盘/CLI 单行：本周期已用 X / 配额 · 近 1 分钟 ≈ Y/s · 重置 MM-DD HH:mm。
func (u *Usage) UsageLine(rate float64) string {
	var b strings.Builder
	if u.QuotaBytes > 0 {
		fmt.Fprintf(&b, "本周期已用 %s / %s", FormatBytes(u.UsedBytes), FormatBytes(u.QuotaBytes))
	} else {
		fmt.Fprintf(&b, "本周期已用 %s", FormatBytes(u.UsedBytes))
	}
	if rate > 0 {
		fmt.Fprintf(&b, " · ≈ %s", FormatRate(rate))
	}
	if t, err := time.Parse(time.RFC3339, u.CycleEnd); err == nil {
		fmt.Fprintf(&b, " · 重置 %s", t.Local().Format("01-02 15:04"))
	}
	return b.String()
}

// UsageRate 相邻采样差 → 速率（字节/秒）。
func UsageRate(prev, cur *Usage, dt time.Duration) float64 {
	if prev == nil || dt <= 0 || cur.UsedBytes < prev.UsedBytes {
		return 0
	}
	return float64(cur.UsedBytes-prev.UsedBytes) / dt.Seconds()
}

// HistoryText 历史多行文本（托盘消息框 / CLI 输出共用）。
func HistoryText(rows []UsageHistoryRow) string {
	if len(rows) == 0 {
		return "暂无历史用量"
	}
	var b strings.Builder
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		label := strings.TrimPrefix(r.Label, "20")
		if r.Current {
			label = "本周期 " + label
		}
		fmt.Fprintf(&b, "%-16s ↓ %-10s ↑ %-10s 合计 %s\n", label, FormatBytes(r.RxBytes), FormatBytes(r.TxBytes), FormatBytes(r.Total))
	}
	return strings.TrimRight(b.String(), "\n")
}
