// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

// Package tunnelctl 定义 tailcoop-tunneld（特权隧道守护进程）与客户端之间的控制协议与 unix socket 客户端。
// 同一套 Request/Response 后续 Windows 用命名管道承载（P3）。
package tunnelctl

import (
	"encoding/json"
)

// Op 取值
const (
	OpStart  = "start"
	OpStop   = "stop"
	OpStatus = "status"
)

// Request 一行 JSON。Start 携带 /vpn/wg/config 的原始 JSON + 客户端私钥（base64，仅经本机 socket 传给 root 守护进程）。
type Request struct {
	Op         string          `json:"op"`
	Config     json.RawMessage `json:"config,omitempty"` // wgconfig JSON
	PrivateKey string          `json:"privateKey,omitempty"`
}

// Response 一行 JSON。Error 非空即失败（daemon 侧已整理为用户可读）。
type Response struct {
	OK     bool            `json:"ok"`
	Error  string          `json:"error,omitempty"`
	Status json.RawMessage `json:"status,omitempty"` // op=status
}

// Status 守护进程上报的隧道状态。
type Status struct {
	State           string `json:"state"` // stopped|connecting|connected
	Region          string `json:"region,omitempty"`
	HandshakeAgeSec int64  `json:"handshakeAgeSec"` // -1 = 从未握手
	RX, TX          int64  `json:"-"`
	RXBytes         int64  `json:"rxBytes"`
	TXBytes         int64  `json:"txBytes"`
	Candidate       string `json:"candidate,omitempty"`
	Rotated         int    `json:"rotated"`
	Obfs            bool   `json:"obfs"`
	Since           string `json:"since,omitempty"`
	LastError       string `json:"lastError,omitempty"`
}

// PipeName Windows 特权守护进程的控制命名管道（ACL：SYSTEM/管理员完全、交互用户读写——守护进程只按用户给的配置建隧道）。
const PipeName = `\\.\pipe\tailcoop-tunneld`
