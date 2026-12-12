// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadActivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activate.json")
	if err := os.WriteFile(path, []byte(contractForm), 0o600); err != nil {
		t.Fatal(err)
	}
	ar, cfg, err := LoadActivateFile(path)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ar.OrderID != "ord-1" || ar.Activation.Key != "hskey-schema" || cfg.ExitNode != "100.64.0.2" {
		t.Fatalf("ar=%+v cfg=%+v", ar, cfg)
	}
}

func TestLoadActivateFileErrors(t *testing.T) {
	if _, _, err := LoadActivateFile(filepath.Join(t.TempDir(), "missing.json")); err == nil || !strings.Contains(err.Error(), "read activate file") {
		t.Fatalf("want read error, got %v", err)
	}
	path := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(path, []byte(nestedForm), 0o600)
	if _, _, err := LoadActivateFile(path); err == nil || !strings.Contains(err.Error(), "clientConfig missing") {
		t.Fatalf("want rejection, got %v", err)
	}
}

func TestValidateAndHelpers(t *testing.T) {
	if err := (&Config{}).Validate(); err == nil || !strings.Contains(err.Error(), "缺少激活凭据") {
		t.Fatalf("want auth key error, got %v", err)
	}
	if err := (&Config{AuthKey: "k"}).Validate(); err == nil || !strings.Contains(err.Error(), "缺少出口节点配置") {
		t.Fatalf("want exit error, got %v", err)
	}
	if got := FirstNonEmpty("", "", "third", "fourth"); got != "third" {
		t.Fatalf("FirstNonEmpty = %q", got)
	}
	// P4-1r：exits 为可选字段，不参与必填校验（未下发即回落单 exitNode）
	if err := (&Config{AuthKey: "k", ControlURL: "https://c", ExitNode: "100.64.0.8", Exits: []ExitEntry{{Region: "hk", Hostname: "exit-hk-1"}}}).Validate(); err != nil {
		t.Fatalf("exits 可选字段不应影响校验: %v", err)
	}
	if len(RandomHex(3)) != 6 {
		t.Fatal("RandomHex(3) length != 6")
	}
	if d := (&Config{AuthKey: "hskey-auth-0123456789abcdef"}).Describe(); strings.Contains(d, "0123456789abcdef") {
		t.Fatalf("Describe leaks full key: %s", d)
	}
}
