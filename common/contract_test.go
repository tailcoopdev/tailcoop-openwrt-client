// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"strings"
	"testing"
)

// Contract form: clientConfig top-level, sibling of activation (contract §3
// schema AND both §3 examples agree).
const contractForm = `{
  "orderId": "ord-1",
  "activation": {"key": "hskey-schema", "keyExpiresAt": "2026-11-23T22:00:00Z", "replayed": false, "keyVersion": 1},
  "clientConfig": {"loginServer": "https://vpn.axp.org.uk:8443", "exitNode": "100.64.0.2", "acceptDns": false}
}`

// Malformed nested form - the exact shape of the initial P3.1 bug (clientConfig
// misread as nested inside activation). Must be rejected, not tolerated.
const nestedForm = `{
  "orderId": "ord-2",
  "activation": {
    "key": "hskey-nested", "keyExpiresAt": "2026-11-23T22:00:00Z", "replayed": true, "keyVersion": 2,
    "clientConfig": {"loginServer": "https://alt.example/", "exitNode": "100.64.0.9", "acceptDns": true}
  }
}`

func TestParseContractForm(t *testing.T) {
	ar, cfg, err := ParseActivateResponse([]byte(contractForm))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ar.Activation.Key != "hskey-schema" {
		t.Fatalf("key = %q", ar.Activation.Key)
	}
	if cfg.LoginServer != "https://vpn.axp.org.uk:8443" || cfg.ExitNode != "100.64.0.2" || cfg.AcceptDNS {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestParseNestedFormRejected(t *testing.T) {
	if _, _, err := ParseActivateResponse([]byte(nestedForm)); err == nil || !strings.Contains(err.Error(), "clientConfig missing") {
		t.Fatalf("want clientConfig-missing rejection, got %v", err)
	}
}

func TestParseErrors(t *testing.T) {
	if _, _, err := ParseActivateResponse([]byte("{not json")); err == nil || !strings.Contains(err.Error(), "parse") {
		t.Fatalf("want parse error, got %v", err)
	}
	if _, _, err := ParseActivateResponse([]byte(`{"orderId":"o","clientConfig":{"exitNode":"100.64.0.2"},"activation":{"replayed":false}}`)); err == nil || !strings.Contains(err.Error(), "activation.key is empty") {
		t.Fatalf("want empty-key error, got %v", err)
	}
	if _, _, err := ParseActivateResponse([]byte(`{"orderId":"o","activation":{"key":"k"}}`)); err == nil || !strings.Contains(err.Error(), "clientConfig missing") {
		t.Fatalf("want missing-clientConfig error, got %v", err)
	}
}

// TestParseExitsArray：双 region 下发解析（②验收：mock 下发 exits → 客户端解析）。
func TestParseExitsArray(t *testing.T) {
	body := `{"orderId":"o","activation":{"key":"k","replayed":false},
	  "clientConfig":{"loginServer":"https://c","exitNode":"100.64.0.8","acceptDns":true,
	    "exits":[{"region":"hk","hostname":"exit-hk-1"},{"region":"sg","hostname":"exit-sg-1"}]}}`
	ar, cc, err := ParseActivateResponse([]byte(body))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(cc.Exits) != 2 || cc.Exits[0].Region != "hk" || cc.Exits[1].Hostname != "exit-sg-1" {
		t.Fatalf("exits = %+v", cc.Exits)
	}
	if ar.OrderID != "o" {
		t.Fatalf("orderId = %q", ar.OrderID)
	}
}

// TestParseBackwardCompatNoExits：③ 单节点向后兼容——无 exits 字段的现役
// 响应解析结果不变（ExitNode 直用，Exits 为空）。
func TestParseBackwardCompatNoExits(t *testing.T) {
	_, cc, err := ParseActivateResponse([]byte(`{"orderId":"o","activation":{"key":"k"},
	  "clientConfig":{"loginServer":"https://c","exitNode":"100.64.0.2","acceptDns":false}}`))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if cc.ExitNode != "100.64.0.2" || len(cc.Exits) != 0 {
		t.Fatalf("cc = %+v", cc)
	}
}
