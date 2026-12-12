// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// DefaultControlURL is the production login server (443 occupied by
	// hysteria; 8443 is the single-port nginx entry - docs/api-integration.md).
	DefaultControlURL = "https://vpn.axp.org.uk:8443"
)

// Config is the fully resolved run configuration (activation inputs + exit selection).
type Config struct {
	AuthKey    string
	ControlURL string
	ExitNode   string // exit node WireGuard endpoint/IP; fixed (business-side下发), never auto
	Hostname   string // prod form: hen-<userid>-<deviceid>
	StateDir   string // node state dir; must never live inside the repo
	AcceptDNS  bool   // MVP: false (Phase 3 moves DNS into the tunnel)
	CheckURL   string // optional post-connect tunnel self-test
	SvcBase    string // 业务后端（连接后一次性 /vpn/status 上报，服务端据此把节点绑回设备；2026-11-24）
	AppToken   string // App 账号令牌（仅内存；上报用）
	Verbose    bool
	// P4-1r 选点：ExitHostname 由 PreferredRegion 经服务端下发的 exits 映射
	// 而来（非空则优先于 ExitNode 解析）；RegionCode 用于状态行地区标签。
	ExitHostname   string
	RegionCode     string
	ClientDeviceID string      // 安装级稳定 ID（WG 数据面 /vpn/wg/config 的 deviceId；免费档单设备识别）
	Exits          []ExitEntry // 服务端下发的多地域出口候选（可选）
	// ExitRegion 服务端随 clientConfig 下发的默认出口区域码（可选）；状态行地区取法见 RegionName。
	ExitRegion string
	// Ephemeral 临时节点（断连后服务端回收，适合单进程内用完即弃的 demo）。
	// 完整客户端（Linux/macOS 常驻）必须为 false，设备态才能跨进程恢复。
	Ephemeral bool
	// Extra carries platform-specific frontend options (e.g. windows -tray);
	// common ignores it. Lazily set by platform mains.
	Extra map[string]string
}

// Validate reports whether the config is complete enough to connect.
func (c *Config) Validate() error {
	switch {
	case c.AuthKey == "":
		return fmt.Errorf("缺少激活凭据：请先 login 或提供激活文件")
	case c.ExitNode == "":
		return fmt.Errorf("缺少出口节点配置（服务端下发）")
	case c.ControlURL == "":
		return fmt.Errorf("no control url")
	}
	return nil
}

// DefaultStateDir returns the per-host state dir used when -state is empty.
func DefaultStateDir(hostname string) string {
	return filepath.Join(os.TempDir(), "tailcoop", hostname)
}

// LoadActivateFile reads and parses a POST /vpn/activate response JSON from
// path (contract §3 form).
func LoadActivateFile(path string) (*ActivateResponse, ClientConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, ClientConfig{}, fmt.Errorf("read activate file: %w", err)
	}
	ar, cfg, err := ParseActivateResponse(raw)
	if err != nil {
		return nil, ClientConfig{}, fmt.Errorf("%s: %w", path, err)
	}
	return ar, cfg, nil
}

// Describe returns a human log line with the auth key redacted to a prefix.
func (c *Config) Describe() string {
	keyInfo := "(none)"
	if len(c.AuthKey) > 12 {
		keyInfo = fmt.Sprintf("%s... (%d chars, redacted)", c.AuthKey[:10], len(c.AuthKey))
	} else if c.AuthKey != "" {
		keyInfo = "(short key, redacted)"
	}
	return fmt.Sprintf("hostname=%s control=%s 出口=%s accept-dns=%t state=%s 凭据=%s",
		c.Hostname, c.ControlURL, c.ExitNode, c.AcceptDNS, c.StateDir, keyInfo)
}

// FirstNonEmpty returns the first non-empty argument.
func FirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// RandomHex returns n random bytes hex-encoded (hostnames etc.).
func RandomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return strings.Repeat("0", n*2)
	}
	return hex.EncodeToString(b)
}

// ExpireString formats an activation expiry for logs.
func ExpireString(t time.Time) string { return t.Format(time.RFC3339) }
