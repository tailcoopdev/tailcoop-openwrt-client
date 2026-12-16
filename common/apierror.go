// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// APIError 服务端统一错误体 {"error":{"code","message","details"}} 的客户端表示。
type APIError struct {
	Status  int
	Code    string
	Message string // 服务端已本地化的用户可读文案（中文）
	// MessageEN 是服务端随 message 给出的英文说明（i18n，2026-12-16）；老服务端与动态文案没有，为空。
	MessageEN string
	Details   map[string]any
	// RetryAfter 来自 429 响应的 Retry-After 头（秒数或 HTTP 日期）；0 表示未给出。
	// 客户端重连退避据此决定等待时长，避免在限流窗口内空转（2026-12-01 真机踩到：
	// 10 次/小时限流被反复重启打满，指数退避仍在 30s 一次地 hammer 服务端）。
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	switch e.Code {
	case "DEVICE_LIMIT":
		return e.Message // 服务端文案已含指引："免费账号仅限 1 台设备：请先在另一台设备退出登录…"
	case "DEVICE_REVOKED":
		return "设备已被踢出，请重新登录"
	}
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("HTTP %d", e.Status)
}

// English 是英文页面展示用的说明：服务端给了英文就用它；设备被踢出是客户端自己的措辞，这里给
// 对应的英文；其余与服务端的中文原话相同——英文页面也不替服务端猜一句。
func (e *APIError) English() string {
	if e.Code == "DEVICE_REVOKED" {
		return "The device was signed out, sign in again"
	}
	if e.MessageEN != "" {
		return e.MessageEN
	}
	return e.Error()
}

// Friendly 桌面 CLI/托盘展示用：保留服务端文案，补上常见状态的中文兜底。
func (e *APIError) Friendly() string { return e.Error() }

// ParseAPIError 从非 2xx 响应体解析 APIError；不是统一格式时退化为 HTTP 状态码。
func ParseAPIError(status int, body []byte) *APIError {
	e := &APIError{Status: status}
	var env struct {
		Error struct {
			Code      string         `json:"code"`
			Message   string         `json:"message"`
			MessageEN string         `json:"messageEn"`
			Details   map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err == nil && (env.Error.Code != "" || env.Error.Message != "") {
		e.Code, e.Message, e.Details = env.Error.Code, env.Error.Message, env.Error.Details
		e.MessageEN = env.Error.MessageEN
		return e
	}
	// 服务端没有给统一错误体：按状态码兜底，两种语言各一句（与下面中文一一对应）。
	e.Message = map[int]string{
		http.StatusUnauthorized:       "登录已过期，请重新登录",
		http.StatusForbidden:          "请求被拒绝（设备校验失败或账号停用），请重新登录",
		http.StatusTooManyRequests:    "请求过于频繁，请稍后再试",
		http.StatusServiceUnavailable: "服务暂不可用，请稍后再试",
	}[status]
	e.MessageEN = map[int]string{
		http.StatusUnauthorized:       "Your login has expired, please sign in again",
		http.StatusForbidden:          "Request refused (device check failed or the account is disabled), please sign in again",
		http.StatusTooManyRequests:    "Too many requests, please try again later",
		http.StatusServiceUnavailable: "The service is temporarily unavailable, please try again later",
	}[status]
	return e
}

// ReadAPIError 读完 resp.Body 并解析（调用方负责 Close），顺带取 429 的 Retry-After。
func ReadAPIError(resp *http.Response) *APIError {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	e := ParseAPIError(resp.StatusCode, b)
	if resp.StatusCode == http.StatusTooManyRequests {
		e.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
	}
	return e
}

// parseRetryAfter 支持两种格式：秒数（"600"）与 HTTP 日期（RFC1123）。
func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}
