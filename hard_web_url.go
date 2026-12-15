// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"net/url"
	"strings"
	"unicode"
)

// safeURL is the only way a URL that came from the account service reaches an href: http or
// https, a host, no userinfo, and nothing a browser would silently strip or re-interpret on the
// way (control and format characters, leading or trailing whitespace). Anything else is "",
// which the pages render as text without a link. `javascript:` and `data:` in an href run in
// the admin's session when clicked - in LuCI that is rpcd, i.e. root. The LuCI page and the
// console check again on their side (safeURL in their scripts), so a value that got past this
// function still has to start with http(s):// or // there.
func safeURL(raw string) string {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ""
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Opaque != "" || u.User != nil || u.Hostname() == "" {
		return ""
	}
	return raw
}
