// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

// Package main implements the TailCoop router client: one static multi-call binary
// (/usr/bin/tailcoop) serving OpenWrt (procd + LuCI) as well as ASUSWrt-Merlin, DD-WRT and
// generic Linux router boxes (see platform.go). It provides
//
//	tailcoop tunneld            privileged tunnel daemon, control via unix socket
//	tailcoop rpc <cmd> [json]    JSON helpers for the LuCI app (rpcd file.exec) and the web console
//	tailcoop <cmd>               human CLI over SSH (status/up/down/login/exit/usage/logout)
//
// Data plane is wireguard-go + wgbind (the obfuscation layer is mandatory server-side:
// docs/plan/wg-obfuscation-design.md — "不再有任何明文 WireGuard"), so kernel WireGuard
// cannot be used on the router; the daemon reuses clients/common exactly like clients/linux.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common"
	"github.com/tailcoopdev/tailcoop-openwrt-client/common/wgconfig"
)

const (
	stateFile = "state.json"
	keyFile   = "wg.key"
)

// State is the router's persistent device state (/etc/tailcoop/state.json, 0600).
// It is the single source of truth: credentials, install-stable device id, exit
// preference and whether the tunnel should be (kept) up.
type State struct {
	SvcBase         string             `json:"svc"`
	Token           string             `json:"token"`
	OrderID         string             `json:"orderId"`
	DeviceName      string             `json:"deviceName"`
	DeviceID        string             `json:"deviceId"` // 安装级稳定 ID（免费档单设备识别）
	Label           string             `json:"label,omitempty"`
	PreferredRegion string             `json:"preferredRegion,omitempty"`
	ExitRegion      string             `json:"exitRegion,omitempty"`
	Exits           []common.ExitEntry `json:"exits,omitempty"`
	// PlanID / PlanUntil are what the server reported as the account's entitlement at the
	// last activation: they tell the console free from paid without another round trip.
	PlanID          string `json:"planId,omitempty"`
	PlanUntil       string `json:"planUntil,omitempty"`
	Enabled         bool   `json:"enabled"` // 开机自连 / 断线重连（LuCI / Web 开关）
	TermsAcceptedAt string `json:"termsAcceptedAt,omitempty"`
}

func stateDir() string {
	if d := os.Getenv("TAILCOOP_STATE_DIR"); d != "" {
		return d
	}
	return plat.StateDir()
}

func statePath() string { return filepath.Join(stateDir(), stateFile) }
func keyPath() string   { return filepath.Join(stateDir(), keyFile) }
func socketPath() string {
	if s := os.Getenv("TAILCOOP_SOCKET"); s != "" {
		return s
	}
	return "/var/run/tailcoop/tunneld.sock"
}

func loadState() (*State, error) {
	b, err := os.ReadFile(statePath())
	if err != nil {
		return nil, errors.New(plat.LoginHint())
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", tr("设备态损坏", "Device state is corrupt"), err)
	}
	if strings.TrimSpace(s.Token) == "" || strings.TrimSpace(s.SvcBase) == "" {
		return nil, errors.New(tr("设备态不完整（缺少令牌或服务地址），请重新登录", "Device state is incomplete (token or service address missing): sign in again"))
	}
	return &s, nil
}

// loggedIn reports whether a usable state file exists.
func loggedIn() bool {
	_, err := loadState()
	return err == nil
}

func saveState(s *State) error {
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(statePath(), data, 0o600)
}

// mutateState loads, applies f and persists atomically enough for a single daemon.
func mutateState(f func(*State)) error {
	s, err := loadState()
	if err != nil {
		return err
	}
	f(s)
	return saveState(s)
}

// clearState logs out: removes credentials + key (the daemon must already be down).
func clearState() error {
	_ = os.Remove(statePath())
	_ = os.Remove(keyPath())
	return nil
}

func (s *State) regionLabel() string {
	return common.RegionNameFor(s.PreferredRegion, s.ExitRegion, "", nil)
}

// regionAllowed checks a region code against the server-provided exits. Single-node
// accounts (no exits) leave the decision to the server.
func (s *State) regionAllowed(code string) bool {
	if code == "" || len(s.Exits) == 0 {
		return true
	}
	for _, e := range s.Exits {
		if e.Region == code {
			return true
		}
	}
	return false
}

// refreshExits re-reads the exit candidates from /vpn/wg/regions into the state and reports
// whether they changed (the caller saves). The list stored at login goes stale by itself: regions
// are added or retired on the server, and builds before 2026-12-11 stored the legacy
// clientConfig.exits, which held 2 of production's 6 regions and, through regionAllowed, also
// narrowed region switching to those 2.
func refreshExits(s *State) bool {
	if s == nil || s.Token == "" {
		return false
	}
	next := wgconfig.ExitCandidates(s.SvcBase, s.Token, s.Exits)
	if slices.Equal(s.Exits, next) {
		return false
	}
	s.Exits = next
	return true
}

// ensureDevice fills install-stable ids when missing (first login).
func (s *State) ensureDevice() {
	if s.DeviceName == "" {
		host, _ := os.Hostname()
		host = strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
				return r
			}
			return -1
		}, host)
		if host == "" {
			host = "openwrt"
		}
		s.DeviceName = "owrt-" + host + "-" + common.RandomHex(2)
	}
	if s.DeviceID == "" {
		s.DeviceID = "owrt-" + common.RandomHex(8)
	}
}

// termsOK gates login behind the legal-consent checkbox (same gate as clients/linux terms.go).
func termsOK(accept bool) error {
	if accept {
		return nil
	}
	if s, err := loadState(); err == nil && s.TermsAcceptedAt != "" {
		return nil
	}
	return errors.New(tr("请先勾选同意服务条款 / 隐私政策 / 退款政策", "Please accept the Terms of Service, Privacy Policy and Refund Policy first"))
}

func markTermsAccepted(s *State) {
	if s.TermsAcceptedAt == "" {
		s.TermsAcceptedAt = time.Now().UTC().Format(time.RFC3339)
	}
}
