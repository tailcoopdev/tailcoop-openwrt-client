// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// Login flows for the router. Same endpoints as the Apple/Linux clients:
//
//	email    POST /vpn/login/email/request {email, platform} → {expiresIn}
//	         POST /vpn/login/email/verify  {email, code, deviceId, platform} → {token, userId}
//	device   POST /vpn/login/device {platform} → {deviceCode, userCode, verificationUrl, …}
//	         GET  /vpn/login/device/poll?deviceCode=… → 200 {token…} | 400 pending/expired
//	         (device login is split into start/poll here: LuCI polls from the browser)
//	activate POST /vpn/activate {token, orderId, deviceName, deviceId} → clientConfig (exits/exitRegion)
//
// The router has no browser of its own: LuCI shows the verification URL + user code and
// the user completes the 母鸡账号 login on any device.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common"
	"github.com/tailcoopdev/tailcoop-openwrt-client/common/wgconfig"
)

var httpClient = &http.Client{Timeout: 15 * time.Second} // LuCI's ubus calls time out at 20s

func svcBase(svc string) string {
	s := strings.TrimRight(strings.TrimSpace(common.FirstNonEmpty(svc, common.DefaultControlURL)), "/")
	return s
}

func apiErrorMessage(raw []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &e); err == nil {
		if e.Error.Message != "" {
			return e.Error.Message
		}
		if e.Error.Code != "" {
			return e.Error.Code
		}
		if e.Message != "" {
			return e.Message
		}
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 160 {
		s = s[:160] + "…"
	}
	return s
}

func requestJSON(method, svc, path string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, svcBase(svc)+path, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := apiErrorMessage(raw)
		if resp.StatusCode == http.StatusTooManyRequests {
			if ra := resp.Header.Get("Retry-After"); ra != "" {
				msg = fmt.Sprintf("%s%s%s", tr("发送太频繁，请 ", "Sent too often: try again in "), ra, tr(" 秒后再试", " seconds"))
			}
		}
		return nil, fmt.Errorf("%s%s%d%s", msg, tr("（HTTP ", " (HTTP "), resp.StatusCode, tr("）", ")"))
	}
	return raw, nil
}

// ---- email code ----

// mailLang is the language the service words the verification e-mail in: "en" when the page that asked
// is English, "zh" for every other page. The command line and the built-in console name no language, so
// they keep the Chinese mail. (The service decides the same way about the field: "en…" is English, the rest
// and a missing field are Chinese.)
func mailLang() string {
	if uiLangIsEnglish() {
		return "en"
	}
	return "zh"
}

func emailRequest(svc, email string) (int, error) {
	raw, err := requestJSON(http.MethodPost, svc, "/vpn/login/email/request", map[string]string{
		"email": email, "platform": plat.Name(), "lang": mailLang(),
	})
	if err != nil {
		return 0, fmt.Errorf("%s：%w", tr("验证码发送失败", "Sending the code failed"), err)
	}
	var out struct {
		ExpiresIn int `json:"expiresIn"`
	}
	_ = json.Unmarshal(raw, &out)
	if out.ExpiresIn <= 0 {
		out.ExpiresIn = 600
	}
	return out.ExpiresIn, nil
}

func emailVerify(svc, email, code, deviceID string) (string, string, error) {
	raw, err := requestJSON(http.MethodPost, svc, "/vpn/login/email/verify", map[string]string{
		"email": email, "code": code, "deviceId": deviceID, "platform": plat.Name(),
	})
	if err != nil {
		return "", "", fmt.Errorf("%s：%w", tr("登录失败", "Sign-in failed"), err)
	}
	var out struct {
		Token  string `json:"token"`
		UserID string `json:"userId"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || !strings.HasPrefix(out.Token, "g_") {
		return "", "", errors.New(tr("登录失败：服务端返回无效令牌", "Sign-in failed: the service returned an invalid token"))
	}
	return out.Token, out.UserID, nil
}

// ---- device code (母鸡账号 browser login) ----

type deviceStart struct {
	DeviceCode      string `json:"deviceCode"`
	UserCode        string `json:"userCode"`
	VerificationURL string `json:"verificationUrl"`
	ExpiresIn       int    `json:"expiresIn"`
	Interval        int    `json:"interval"`
}

func deviceLoginStart(svc string) (*deviceStart, error) {
	raw, err := requestJSON(http.MethodPost, svc, "/vpn/login/device", map[string]string{"platform": plat.Name()})
	if err != nil {
		return nil, err
	}
	var st deviceStart
	if err := json.Unmarshal(raw, &st); err != nil || st.DeviceCode == "" || safeURL(st.VerificationURL) == "" {
		// The verification link is opened from two admin pages: one that is not http(s) is not
		// a link to the sign-in page but an answer the service should never have given.
		return nil, errors.New(tr("设备码登录：服务端响应异常", "Device code sign-in: unexpected answer from the service"))
	}
	if st.Interval <= 0 {
		st.Interval = 5
	}
	return &st, nil
}

// deviceLoginPoll returns (token, userID, pending, err). pending = user hasn't finished yet.
func deviceLoginPoll(svc, deviceCode string) (string, string, bool, error) {
	base := svcBase(svc)
	req, err := http.NewRequest(http.MethodGet, base+"/vpn/login/device/poll?deviceCode="+deviceCode, nil)
	if err != nil {
		return "", "", false, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", "", false, fmt.Errorf("%s：%w", tr("设备码轮询", "Device code polling"), err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch resp.StatusCode {
	case http.StatusOK:
		var res struct {
			Token  string `json:"token"`
			UserID string `json:"userId"`
		}
		if err := json.Unmarshal(raw, &res); err != nil || !strings.HasPrefix(res.Token, "g_") {
			return "", "", false, errors.New(tr("设备码登录：服务端返回无效令牌", "Device code sign-in: the service returned an invalid token"))
		}
		return res.Token, res.UserID, false, nil
	case http.StatusBadRequest:
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		switch e.Error.Code {
		case "authorization_pending", "slow_down":
			return "", "", true, nil
		default:
			return "", "", false, common.ErrDeviceLoginExpired
		}
	default:
		return "", "", false, fmt.Errorf("%s%d%s%s", tr("设备码轮询：HTTP ", "Device code polling: HTTP "), resp.StatusCode, ": ", apiErrorMessage(raw))
	}
}

// activateAndSave runs POST /vpn/activate for the account token and persists device state.
//
// order="" is sent as is: the server then picks the plan for this account (the free tier
// for an account without a purchase). It used to become "order-default", a placeholder
// from dev-billing days that the paid-mode server rejects with ORDER_NOT_FOUND, so no
// account without an order could ever log in from a router. A fresh login also must not
// inherit the order of whichever account was logged in before. deviceID non-empty keeps
// the install id the email verify step already used.
func activateAndSave(svc, token, label, order string, acceptTerms bool, deviceID string) (*State, error) {
	if err := termsOK(acceptTerms); err != nil {
		return nil, err
	}
	s, _ := loadState() // nil on first login
	if s == nil {
		s = &State{}
	}
	if deviceID != "" {
		s.DeviceID = deviceID
	}
	s.SvcBase, s.Token, s.OrderID, s.Label = svcBase(svc), token, order, label
	s.ensureDevice()
	markTermsAccepted(s)
	ar, cc, err := common.ActivateDevice(s.SvcBase, token, order, s.DeviceName, s.DeviceID)
	if err != nil {
		return nil, fmt.Errorf("%s：%w", tr("激活失败", "Activation failed"), err)
	}
	// The selector's candidates are the WireGuard region list, not clientConfig.exits: the latter is
	// the legacy exit mapping, which on production held 2 of the 6 regions (2026-12-11) and, once
	// stored here, also gated region switching down to those 2. It is only the fallback.
	s.ExitRegion = cc.ExitRegion
	s.Exits = wgconfig.ExitCandidates(s.SvcBase, s.Token, cc.Exits)
	s.PlanID, s.PlanUntil = "", ""
	if ar.Entitlement != nil {
		s.PlanID, s.PlanUntil = ar.Entitlement.PlanID, ar.Entitlement.ValidUntil.UTC().Format(time.RFC3339)
	}
	if err := saveState(s); err != nil {
		return nil, err
	}
	// The label is the account's e-mail address: logread is readable by everything on the box.
	logf("activated order=%s plan=%s keyVersion=%d label=%s", ar.OrderID, s.PlanID, ar.Activation.KeyVersion, maskEmail(label))
	return s, nil
}

// redeemAndActivate redeems an activation code for the logged-in account and switches this
// device to the plan it grants. The grant exists on the server as soon as the redeem
// succeeds, so the order is recorded before the re-activation; if that fails the plan is
// not lost (the server meters by account), the caller just gets ok + warn instead of an
// error. Before this the order stayed with the free tier on this device after a redeem.
func redeemAndActivate(s *State, code string) (map[string]any, error) {
	res, err := common.Redeem(s.SvcBase, s.Token, strings.TrimSpace(code))
	if err != nil {
		return nil, err
	}
	out := map[string]any{"ok": true, "orderId": res.OrderID, "planId": res.PlanID,
		"durationDays": res.DurationDays, "startAt": res.StartAt}
	s.OrderID = res.OrderID
	_ = saveState(s)
	ns, err := activateAndSave(s.SvcBase, s.Token, s.Label, res.OrderID, true, s.DeviceID)
	if err != nil {
		out["activated"] = false
		out["warn"] = tr("套餐已到账，但本机的出口列表没有刷新（不影响使用）：", "The plan was credited, but the exit list of this device was not refreshed (no impact on use):") + err.Error()
		return out, nil
	}
	out["activated"] = true
	out["planUntil"] = ns.PlanUntil
	return out, nil
}
