// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Activate 走业务后端完整登录流程（UX §4）：POST {svc}/vpn/activate，
// Bearer = App access token，body 仅 orderId + deviceName。返回的 key 仅
// 内存使用，不落盘。
func Activate(svcBase, appToken, orderID, deviceName string) (*ActivateResponse, ClientConfig, error) {
	return ActivateDevice(svcBase, appToken, orderID, deviceName, "")
}

// ActivateDevice 同 Activate，但携带客户端安装级稳定 ID（deviceId；免费档单设备识别，2026-11-24）。
// deviceID 为空 = 旧客户端（服务端按"无 ID"处理，与其他设备共存时会被限制）。
func ActivateDevice(svcBase, appToken, orderID, deviceName, deviceID string) (*ActivateResponse, ClientConfig, error) {
	svcBase = strings.TrimRight(svcBase, "/")
	reqBody := map[string]string{"orderId": orderID, "deviceName": deviceName}
	if deviceID != "" {
		reqBody["deviceId"] = deviceID
	}
	body, _ := json.Marshal(reqBody)
	req, err := http.NewRequest(http.MethodPost, svcBase+"/vpn/activate", bytes.NewReader(body))
	if err != nil {
		return nil, ClientConfig{}, err
	}
	req.Header.Set("Authorization", "Bearer "+appToken)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, ClientConfig{}, fmt.Errorf("activate 请求失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, ClientConfig{}, ReadAPIError(resp) // 409 DEVICE_LIMIT / 403 DEVICE_REVOKED 等以服务端文案透出
	}
	var raw bytes.Buffer
	if _, err := raw.ReadFrom(resp.Body); err != nil {
		return nil, ClientConfig{}, err
	}
	return ParseActivateResponse(raw.Bytes())
}
