// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

// 桌面端母鸡账号登录（设备码流程，2026-11-26）。
//
// 产品规则：唯一获取令牌的通道是「母鸡账号登录之后」（免费账号也要注册）。
// 桌面端没有 Firebase UI：POST /vpn/login/device 拿设备码 → 打开浏览器登录页
// （服务端 /login?user_code=XXXX-XXXX，Firebase Web SDK）→ 轮询取会话令牌 g_…。
// 令牌随后走原有 activate/usage 契约（Bearer 不变）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"time"
)

// DeviceLoginResult 设备码登录成功后的会话信息。
type DeviceLoginResult struct {
	Token      string `json:"token"`
	UserID     string `json:"userId"`
	PlanID     string `json:"planId"`
	QuotaBytes int64  `json:"quotaBytes"`
	ExpiresAt  string `json:"expiresAt"`
}

// DeviceLoginOptions 设备码登录参数。
type DeviceLoginOptions struct {
	SvcBase     string                 // 业务后端地址（LOGIN_SERVER）
	OpenBrowser func(url string) error // 打开浏览器；nil = 只打印 URL
	Logf        Logf                   // 进度输出；nil = 不打印
	Interval    time.Duration          // 轮询间隔；0 = 服务端建议值（≥1s）
	HTTPClient  *http.Client           // 测试注入
}

// ErrDeviceLoginExpired 设备码过期或被服务端作废，需重新发起。
var ErrDeviceLoginExpired = errors.New("device login expired")

type deviceStartResp struct {
	DeviceCode      string `json:"deviceCode"`
	UserCode        string `json:"userCode"`
	VerificationURL string `json:"verificationUrl"`
	ExpiresIn       int    `json:"expiresIn"`
	Interval        int    `json:"interval"`
}

// DeviceLogin 执行完整设备码登录：发起 → 提示/打开浏览器 → 轮询直到授权或过期。
func DeviceLogin(ctx context.Context, opt DeviceLoginOptions) (*DeviceLoginResult, error) {
	base := strings.TrimRight(strings.TrimSpace(opt.SvcBase), "/")
	if base == "" {
		base = DefaultControlURL
	}
	logf := opt.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	client := opt.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	body := strings.NewReader(`{"platform":"` + runtime.GOOS + `"}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/vpn/login/device", body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("device login start: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("device login start: HTTP %d: %s", resp.StatusCode, apiErrorMessage(raw))
	}
	var start deviceStartResp
	if err := json.Unmarshal(raw, &start); err != nil || start.DeviceCode == "" || start.VerificationURL == "" {
		return nil, fmt.Errorf("device login start: bad response")
	}
	logf("请在浏览器完成母鸡账号登录：验证码 %s\n  %s", start.UserCode, start.VerificationURL)
	if opt.OpenBrowser != nil {
		if err := opt.OpenBrowser(start.VerificationURL); err != nil {
			logf("打开浏览器失败（请手动访问上面的链接）: %v", err)
		}
	}

	interval := opt.Interval
	if interval <= 0 {
		interval = time.Duration(start.Interval) * time.Second
		if interval < time.Second {
			interval = time.Second
		}
	}
	deadline := time.Now().Add(time.Duration(start.ExpiresIn) * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	for {
		if time.Now().After(deadline) {
			return nil, ErrDeviceLoginExpired
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(interval):
		}
		res, pending, err := pollDevice(ctx, client, base, start.DeviceCode)
		if err != nil {
			return nil, err
		}
		if pending {
			continue
		}
		logf("登录成功：%s（%s）", maskToken(res.Token), res.UserID)
		return res, nil
	}
}

// pollDevice 返回 (结果, 仍在等待, 错误)。
func pollDevice(ctx context.Context, client *http.Client, base, deviceCode string) (*DeviceLoginResult, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/vpn/login/device/poll?deviceCode="+deviceCode, nil)
	if err != nil {
		return nil, false, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("device login poll: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch resp.StatusCode {
	case http.StatusOK:
		var res DeviceLoginResult
		if err := json.Unmarshal(raw, &res); err != nil || !strings.HasPrefix(res.Token, "g_") {
			return nil, false, fmt.Errorf("device login poll: bad token response")
		}
		return &res, false, nil
	case http.StatusBadRequest:
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		switch e.Error.Code {
		case "authorization_pending", "slow_down":
			return nil, true, nil
		default:
			return nil, false, ErrDeviceLoginExpired
		}
	default:
		return nil, false, fmt.Errorf("device login poll: HTTP %d: %s", resp.StatusCode, apiErrorMessage(raw))
	}
}

// EnsureToken 桌面端取令牌的唯一入口：环境变量 → 令牌文件 → 设备码登录（成功后保存到令牌文件）。
func EnsureToken(ctx context.Context, svcBase, tokenFile string, getenv func(string) string, logf Logf, openBrowser func(string) error) (string, error) {
	if tok := strings.TrimSpace(getenv("TAILCOOP_TOKEN")); tok != "" {
		return tok, nil
	}
	if tok := LoadTokenFile(tokenFile); tok != "" {
		return tok, nil
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if openBrowser == nil {
		openBrowser = OpenBrowser
	}
	logf("尚未登录母鸡账号（免费 150MB/日 也需要登录），正在发起浏览器登录…")
	res, err := DeviceLogin(ctx, DeviceLoginOptions{SvcBase: svcBase, OpenBrowser: openBrowser, Logf: logf})
	if err != nil {
		return "", err
	}
	if err := SaveTokenFile(tokenFile, res.Token); err != nil {
		logf("WARN: 令牌未持久化（下次启动需重新登录）: %v", err)
	} else {
		logf("登录成功，令牌保存于 %s", tokenFile)
	}
	return res.Token, nil
}

// apiErrorMessage 从契约错误信封提取 message；非 JSON 时截断原文。
func apiErrorMessage(raw []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Error.Message != "" {
		return e.Error.Message
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	return s
}

func maskToken(tok string) string {
	if len(tok) <= 8 {
		return tok
	}
	return tok[:4] + "…" + tok[len(tok)-4:]
}
