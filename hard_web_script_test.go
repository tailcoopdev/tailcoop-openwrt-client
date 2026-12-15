// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// The language is read on every answer the console gives and written by every request that
// names one: concurrent readers and writers must not race (run under -race).
func TestUILangConcurrent(t *testing.T) {
	defer setUILang("zh-cn")
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			langs := []string{"en", "zh-cn", "", " auto ", "en-US"}
			for i := 0; i < 3000; i++ {
				if g%2 == 0 {
					setUILang(langs[i%len(langs)])
				}
				if got := tr("中文", "English"); got != "中文" && got != "English" {
					t.Errorf("tr() = %q, neither language", got)
					return
				}
				_ = uiLangIsEnglish()
			}
		}(g)
	}
	wg.Wait()
	setUILang("en")
	if tr("中文", "English") != "English" {
		t.Fatal("tr() after setUILang(en) is not English")
	}
	setUILang("zh-cn")
	if tr("中文", "English") != "中文" {
		t.Fatal("tr() after setUILang(zh-cn) is not Chinese")
	}
}

// runNode runs a script in node and returns its output; the test skips where node is absent.
func runNode(t *testing.T, src string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed: the page scripts are only executed where node exists")
	}
	file := filepath.Join(t.TempDir(), "page.js")
	if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, file).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return string(out)
}

// consoleScripts is the harness of web_console_test.go followed by the console page's own
// scripts (the shared shell, then the page), ready for a scenario.
func consoleScripts(t *testing.T) string {
	t.Helper()
	parts := inlineScript.FindAllStringSubmatch(webConsoleHTML, -1)
	if len(parts) != 2 {
		t.Fatalf("%d inline scripts, want 2", len(parts))
	}
	return consoleHarness + "\n" + parts[0][1] + "\n" + parts[1][1] + "\n"
}

// The three links the console renders from the service's answers (legal, device-code
// verification, purchase) are hrefs only for http(s) URLs; a javascript:, data:, userinfo,
// whitespace-prefixed or newline-bearing value is plain text. Executed: the real page scripts
// in node against the DOM stub, with the service answering maliciously.
func TestConsolePageRefusesUnsafeLinks(t *testing.T) {
	out := runNode(t, consoleScripts(t)+`
var evil = { ok: true, loggedIn: false, daemonUp: true, enabled: false, regions: [], tunnel: { state: 'stopped' }, legal: [
	{ label: 'JS', url: 'javascript:alert(1)' },
	{ label: 'Caps', url: 'JavaScript:alert(1)' },
	{ label: 'Data', url: 'data:text/html,<script>alert(1)</script>' },
	{ label: 'Space', url: ' https://ok.example' },
	{ label: 'Userinfo', url: 'https://user:pw@evil.example/' },
	{ label: 'Newline', url: 'https://ok.example/\nalert(1)' },
	{ label: 'Tab', url: 'java\tscript:alert(1)' },
	{ label: 'OK', url: 'https://ok.example/terms' },
	{ label: 'Relative', url: '//ok.example/x' },
] };
statusNow = function () { return evil; };
reply = function (cmd, body) {
	if (cmd === 'status') return statusNow();
	if (cmd === 'login-device-start') return { verificationUrl: 'JavaScript:alert(1)', userCode: 'ABC-123', expiresIn: 600, interval: 1, deviceCode: 'dc-x' };
	if (cmd === 'pay') return { ok: true, plans: [], buyUrl: 'data:text/html,<script>alert(1)</script>', telegram: {}, guide: '' };
	return { ok: true };
};
(async function () {
	await sleep(300);
	var html = byId.content.innerHTML;
	var hrefs = html.match(/href="[^"]*"/g) || [];
	assert(hrefs.length === 2, 'legal links rendered ' + hrefs.length + ' hrefs, want the two safe ones: ' + hrefs.join(' '));
	assert(/href="https:\/\/ok\.example\/terms"/.test(html), 'the https legal link is missing');
	assert(/href="\/\/ok\.example\/x"/.test(html), 'the protocol-relative legal link is missing');
	assert(!/href="[^"]*(javascript|data|user:pw| https|ok\.example\/\n)/i.test(html), 'an unsafe value became an href: ' + html);
	assert(/同意 JS、Caps、Data、/.test(html), 'the refused legal links are not shown as text: ' + html);
	byId.terms.checked = true;
	byId.dstart.onclick(); await sleep(200);
	assert(!/href=/i.test(byId.dinfo.innerHTML), 'device code: the unsafe verification link became an href: ' + byId.dinfo.innerHTML);
	assert(/JavaScript:alert\(1\)/.test(byId.dinfo.innerHTML), 'device code: the refused value is not shown as text');
	// logged in: the purchase link of the plan portal, with an unsafe buyUrl
	var home = JSON.parse(JSON.stringify(homeStatus));
	statusNow = function () { return home; };
	await refresh(); await sleep(200);
	assert(!/href=/i.test(byId.buyrow.innerHTML), 'plan portal: the unsafe purchase link became an href: ' + byId.buyrow.innerHTML);
	assert(/购买入口暂未开放/.test(byId.buyrow.innerHTML), 'plan portal: no purchase entry shown for a refused link: ' + byId.buyrow.innerHTML);
	// ... and with a proper one, the link is there (a changed device name rebuilds the page, and loadPlans with it)
	reply = function (cmd, body) {
		if (cmd === 'status') return statusNow();
		if (cmd === 'pay') return { ok: true, plans: [], buyUrl: 'https://t.me/example_bot?start=buy', telegram: {}, guide: '' };
		return { ok: true };
	};
	home.deviceName = 'rt-2';
	await refresh(); await sleep(200);
	assert(/href="https:\/\/t\.me\/example_bot\?start=buy"/.test(byId.buyrow.innerHTML), 'plan portal: the https purchase link is missing: ' + byId.buyrow.innerHTML);
	console.log('ok: unsafe links are text, http(s) links are links');
	process.exit(0);
})().catch(function (e) { console.error('FAIL ' + (e && e.stack || e)); process.exit(1); });
`)
	if !strings.Contains(out, "ok: unsafe links are text") {
		t.Fatalf("scenario output: %s", out)
	}
}

var luciSafeURL = regexp.MustCompile(`(?ms)^function safeURL\(url\) \{.*?^\}`)

// The LuCI page's own check: safeURL of overview.js, extracted and run as it is.
func TestLuciPageSafeURL(t *testing.T) {
	src, err := os.ReadFile("luci-app-tailcoop/htdocs/luci-static/resources/view/tailcoop/overview.js")
	if err != nil {
		t.Fatal(err)
	}
	fn := luciSafeURL.FindString(string(src))
	if fn == "" {
		t.Fatal("overview.js has no function safeURL(url)")
	}
	// link() is what every URL of the status goes through; it must use safeURL and no other href.
	view := string(src)
	if strings.Count(view, "E('a',") != 1 || !strings.Contains(view, "if (!safeURL(url))") {
		t.Fatal("overview.js: links must be built by link() alone, and only for a safe URL")
	}
	out := runNode(t, fn+`
var assert = require('assert');
var refused = ['javascript:alert(1)', 'JavaScript:alert(1)', 'javascript\t:alert(1)', 'data:text/html,<script>alert(1)</script>',
	' https://ok.example', 'https://ok.example ', 'https://user:pw@evil.example/', 'vbscript:x', 'file:///etc/passwd', '', 'https:///path',
	'https://ok.example/\nalert(1)', null, undefined, 42];
var allowed = ['https://ok.example/terms', 'http://192.168.1.1/x?a=1&b=2', 'HTTPS://OK.EXAMPLE', '//ok.example/x', 'https://ok.example/@handle'];
refused.forEach(function (u) { assert.strictEqual(safeURL(u), '', 'safeURL accepted ' + JSON.stringify(u)); });
allowed.forEach(function (u) { assert.strictEqual(safeURL(u), u, 'safeURL refused ' + u); });
console.log('ok: ' + refused.length + ' refused, ' + allowed.length + ' allowed');
`)
	if !strings.Contains(out, "ok: 15 refused, 5 allowed") {
		t.Fatalf("safeURL scenario output: %s", out)
	}
}
