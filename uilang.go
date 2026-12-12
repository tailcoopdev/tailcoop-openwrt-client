// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"encoding/json"
	"strings"
)

// uiLang is the language of the texts this process answers in. The rpc speaks to the LuCI page,
// which names the language LuCI runs in ("lang" in every request); everything else - the CLI and
// the built-in web console - does not, and keeps Chinese. One rpc command is one short-lived
// process, and setUILang writes only for a request that names a language, which the web console's
// concurrent API requests (sharing rpcDispatch) never do.
var uiLang = "zh"

// setUILang makes the following answers follow the page's language; anything but English keeps
// Chinese. A request without a language leaves the current one alone.
func setUILang(lang string) {
	if lang == "" {
		return
	}
	uiLang = "zh"
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(lang)), "en") {
		uiLang = "en"
	}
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
	if uiLang == "en" {
		return en
	}
	return zh
}
