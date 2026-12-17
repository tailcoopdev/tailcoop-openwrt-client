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
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common"
	"github.com/tailcoopdev/tailcoop-openwrt-client/common/wgconfig"
)

const (
	stateFile = "state.json"
	keyFile   = "wg.key"
	// stateBackup is the previous good copy saveState keeps next to the main file; loadState
	// falls back to it when a power cut left the main file empty or half written.
	stateBackup = ".bak"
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

// errNoState is what loadState returns without a state file: not signed in (the message is the
// platform's login hint). The maintain loop ends on it, unlike on a corrupt file. It is one
// value, and its message is asked for when it is shown: the hint follows the language of the
// page, which a text fixed when the program starts could not.
var errNoState error = notSignedIn{}

type notSignedIn struct{}

func (notSignedIn) Error() string { return plat.LoginHint() }

func loadState() (*State, error) {
	main := statePath()
	b, err := os.ReadFile(main)
	if err != nil {
		// No main file means logged out: never fall back to the copy here, a logout removes the
		// main file and the leftover copy must not bring the account back.
		if errors.Is(err, fs.ErrNotExist) {
			dropOrphanStateBackup()
			return nil, errNoState
		}
		// Unreadable is not logged out: the maintain loop ends on errNoState, and a permission
		// or I/O error must reach the log and lastErr instead of ending it in silence.
		return nil, biErrf("设备态读取失败: %w", "Device state cannot be read: %w", err)
	}
	s, perr := parseState(b)
	if perr == nil {
		return s, nil
	}
	// A power cut under the old in-place write left the main file empty or half written. The
	// previous good copy is the way back in: without it the maintain loop of a box that
	// auto-connects at boot had nothing to start from, for good.
	bak, berr := os.ReadFile(main + stateBackup)
	if berr != nil {
		return nil, biErrf("%w（且没有可用的上一份副本）", "%w (and no usable previous copy)", perr)
	}
	s, berr = parseState(bak)
	if berr != nil {
		return nil, biErrf("%w（上一份副本也不可用: %v）", "%w (the previous copy is unusable too: %v)", perr, berr)
	}
	if stateFallbackLogged.CompareAndSwap(false, true) {
		logf("state: %s is unusable (%v), using the previous copy %s%s", stateFile, perr, stateFile, stateBackup)
	}
	return s, nil
}

// stateFallbackLogged keeps the fallback to one log line per process: the daemon re-reads the
// state every few seconds.
var stateFallbackLogged atomic.Bool

// dropOrphanStateBackup removes a leftover copy whose main file is gone: it still holds the
// credentials of an account that is logged out.
func dropOrphanStateBackup() {
	if err := os.Remove(statePath() + stateBackup); err == nil {
		logf("state: removed an orphaned %s%s (no %s)", stateFile, stateBackup, stateFile)
	}
}

// parseState decodes a state file and checks it is usable (token + service address).
func parseState(b []byte) (*State, error) {
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, biErrf("设备态损坏: %w", "Device state is corrupt: %w", err)
	}
	if strings.TrimSpace(s.Token) == "" || strings.TrimSpace(s.SvcBase) == "" {
		return nil, biErrf("设备态不完整（缺少令牌或服务地址），请重新登录", "Device state is incomplete (token or service address missing): sign in again")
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
	main := statePath()
	// Keep the last good copy before replacing the main file. Only a main file that is complete
	// counts, so a corrupt one never overwrites the copy that is the way back in; failing to
	// write the copy is no reason not to write the new state.
	if old, err := os.ReadFile(main); err == nil {
		if _, perr := parseState(old); perr == nil {
			if err := writeFileAtomic(main+stateBackup, old, 0o600); err != nil {
				logf("state: keeping the previous copy: %v", err)
			}
		}
	}
	// These boxes lose power without warning: the main file is replaced whole or not at all.
	return writeFileAtomic(main, data, 0o600)
}

// writeFileAtomic replaces path with data in the way a power cut leaves intact: a neighbour
// file, fsync, rename over, then the directory entry itself (best effort: not every filesystem
// lets a directory be opened for fsync).
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		if tmpName != "" {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	tmpName = ""
	syncDir(dir)
	return nil
}

// syncDir flushes the directory entry so the rename survives a power cut.
func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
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

// clearState logs out: removes credentials (+ their previous copy) and the key. The daemon must
// already be down. Whatever could not be removed is reported — the first real error, then
// anything still on disk — instead of answering nil for a box that only looks logged out.
func clearState() error {
	paths := []string{statePath(), statePath() + stateBackup, keyPath()}
	var first error
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) && first == nil {
			first = err
		}
	}
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			if first == nil {
				first = biErrf("退出登录后仍未删除: %s", "still present after logout: %s", p)
			}
			continue
		} else if !errors.Is(err, fs.ErrNotExist) && first == nil {
			first = err
		}
	}
	return first
}

// regionLabel is the name of the preferred exit (or of the default one) in the page's
// language: what the service sent for it (labelEn on an English page), else the built-in name
// of the code.
func (s *State) regionLabel() string {
	english := uiLangIsEnglish()
	code := s.PreferredRegion
	if code == "" {
		code = s.ExitRegion
	}
	for _, e := range s.Exits {
		if e.Region == code {
			return common.RegionLabelIn(code, e.Label, e.LabelEN, english)
		}
	}
	return common.RegionNameForIn(s.PreferredRegion, s.ExitRegion, "", nil, english)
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
