// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// The account label is the sign-in e-mail address (login-email-verify stores it as the label).
// logread and the daemon log are readable by everything on the box and come back through
// `tailcoop logs`, so an address never reaches them whole.

// maskEmail keeps the first character and the domain of an address and masks the rest. A label
// without "@" (a user id from the device-code login, "token") is returned as is.
func maskEmail(label string) string {
	at := strings.LastIndex(label, "@")
	if at < 0 {
		return label
	}
	local, domain := label[:at], label[at+1:]
	if local == "" {
		return "***@" + domain
	}
	first, _ := utf8.DecodeRuneInString(local) // a rune, not a byte: the local part may be UTF-8
	return string(first) + "***@" + domain
}

// emailToken is what an address looks like inside a log line (`label=u@example.com`).
var emailToken = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+`)

// redactEmails masks every address-looking token of a text: the lines `rpc logs` returns,
// some of which were written before this rule existed.
func redactEmails(s string) string {
	return emailToken.ReplaceAllStringFunc(s, maskEmail)
}

// redactLines masks the addresses of every line and drops the empty ones.
func redactLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, redactEmails(l))
	}
	return out
}
