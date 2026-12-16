// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"encoding/json"
	"strings"
	"sync"
)

// uiLang is the language of the texts this process answers in. The rpc speaks to the LuCI page,
// which names the language LuCI runs in ("lang" in every request); everything else - the CLI and
// the built-in web console - does not, and keeps Chinese. One rpc command is one short-lived
// process; the web console, which shares rpcDispatch, answers concurrent API requests, so every
// read and write of the language goes through uiLangMu (setUILang writes, uiLangIsEnglish
// reads): nothing else may touch the variable - a race on it would be a race on every answer.
var (
	uiLangMu sync.RWMutex
	uiLang   = "zh" // "zh" or "en", guarded by uiLangMu
)

// isEnglishLang says whether a language name ("en", "en-US", …) asks for English; anything
// else keeps Chinese. The page's language goes through here, and so does the language a rpc
// process names to the daemon with a control request (ctlReq.Lang).
func isEnglishLang(lang string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(lang)), "en")
}

// setUILang makes the following answers follow the page's language; anything but English keeps
// Chinese. A request without a language leaves the current one alone.
func setUILang(lang string) {
	if lang == "" {
		return
	}
	next := "zh"
	if isEnglishLang(lang) {
		next = "en"
	}
	uiLangMu.Lock()
	uiLang = next
	uiLangMu.Unlock()
}

// uiLangIsEnglish reads the language under the lock.
func uiLangIsEnglish() bool {
	uiLangMu.RLock()
	defer uiLangMu.RUnlock()
	return uiLang == "en"
}

// rpcArgLang reads the language the LuCI page put next to a command's arguments.
func rpcArgLang(arg string) string {
	var l struct {
		Lang string `json:"lang"`
	}
	_ = json.Unmarshal([]byte(arg), &l)
	return l.Lang
}

// tr is one message in both languages: Chinese, then English.
func tr(zh, en string) string {
	if uiLangIsEnglish() {
		return en
	}
	return zh
}
