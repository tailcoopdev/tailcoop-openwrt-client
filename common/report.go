// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"net/http"
	"time"
)

// ReportStatus 连接成功后一次性 GET /vpn/status?refresh=true：服务端借此拉 headscale 节点列表并把
// 本机节点按激活 key 指纹绑回业务设备（CLI/桌面端不轮询状态，否则永不绑定 → 按节点配额/流量统计缺失）。
// 失败只记日志，不影响隧道。
func ReportStatus(svcBase, token string, logf Logf) {
	req, err := payRequest(svcBase, "/vpn/status?refresh=true", token)
	if err != nil {
		return
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		logf("status report failed (non-fatal): %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		logf("status report HTTP %d (non-fatal)", resp.StatusCode)
		return
	}
	logf("status report ok")
}
