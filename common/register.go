// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Register 创建匿名账号（POST /vpn/register，无需鉴权；2026-11-24 免费档先行）。
// 返回可直接用于 Activate 的 Bearer 令牌（u_<32 位随机>），客户端持久化即身份。
func Register(svcBase string) (string, error) {
	body, _ := json.Marshal(map[string]string{"platform": runtime.GOOS})
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(svcBase, "/")+"/vpn/register", strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return "", fmt.Errorf("注册失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("注册失败: HTTP %d", resp.StatusCode)
	}
	var out struct {
		Token  string `json:"token"`
		PlanID string `json:"planId"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if !strings.HasPrefix(out.Token, "u_") || len(out.Token) < 8 {
		return "", fmt.Errorf("注册失败: 服务端返回无效令牌")
	}
	return out.Token, nil
}

// SaveTokenFile / LoadTokenFile 令牌持久化（0600，用户态目录）。
// 令牌 = 身份：g_… 母鸡账号会话（2026-11-26 起唯一获取通道=登录之后）或历史 u_… 匿名令牌（仍接受）。
// 丢失即需重新登录（历史匿名身份丢失即换新）。
func SaveTokenFile(path, token string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(token+"\n"), 0o600)
}

func LoadTokenFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	t := strings.TrimSpace(string(b))
	if (strings.HasPrefix(t, "u_") || strings.HasPrefix(t, "g_")) && len(t) >= 8 && !strings.ContainsAny(t, " \t") {
		return t
	}
	return ""
}
