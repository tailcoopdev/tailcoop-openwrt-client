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
	"testing"
	"time"
)

var inlineScript = regexp.MustCompile(`(?s)<script>(.*?)</script>`)

// The console pages are static HTML whose behaviour lives in their inline scripts. Nothing else
// executes them - the e2e harness only curls the markup - which is how a page that rebuilt
// itself in a tight loop (no keystroke survived, no click landed on one element) reached the
// bench router. This runs the real scripts in node against a small DOM stub.
//
// node is a dev-machine tool, not a build dependency: where it is absent the test skips.
func TestConsolePageScripts(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed: the console page scripts are only executed where node exists")
	}
	for _, sc := range []struct{ name, page, pre, body string }{
		{"key prompt", webLoginHTML, "byId.key = new El('key', 'input'); byId.go = new El('go', 'button');", consoleScenarioKeyPrompt},
		{"logged-out login card", webConsoleHTML, "", consoleScenarioLoggedOut},
		{"login card: device code / activation", webConsoleHTML, "", consoleScenarioOtherWaysIn},
		{"login card: device code confirmed elsewhere / refused", webConsoleHTML, "", consoleScenarioDevicePoll},
		{"logged-in console", webConsoleHTML, "", consoleScenarioLoggedIn},
		{"console: plan portal", webConsoleHTML, "", consoleScenarioPlanPortal},
	} {
		parts := inlineScript.FindAllStringSubmatch(sc.page, -1)
		if len(parts) != 2 {
			t.Fatalf("%s: %d inline scripts, want 2 (shared shell + page)", sc.name, len(parts))
		}
		var src strings.Builder
		src.WriteString(consoleHarness)
		src.WriteString("\n")
		src.WriteString(sc.pre) // elements the page carries as static markup (not built by its script)
		for _, p := range parts {
			src.WriteString("\n")
			src.WriteString(p[1])
		}
		file := filepath.Join(t.TempDir(), "console.js")
		if err := os.WriteFile(file, []byte(src.String()+"\n"+sc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cmd := exec.CommandContext(ctx, node, file)
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Errorf("%s: %v\n%s", sc.name, err, out)
			continue
		}
		t.Logf("%s: %s", sc.name, strings.TrimSpace(string(out)))
	}
}

// consoleHarness is the DOM and network the page scripts run against. It is deliberately
// literal about the one thing that matters here: setting #content's innerHTML is a rebuild -
// every element inside is replaced, exactly as in a browser.
const consoleHarness = `
var assert = require('assert');
var byId = {}, tabs = [], handlers = {}, calls = [];
function El(id, tag) {
	// only form fields have a value / disabled state; on anything else they are undefined, as in a browser
	var field = /^(INPUT|SELECT|TEXTAREA|BUTTON)$/.test(String(tag || '').toUpperCase());
	var e = {
		id: id || '', tagName: String(tag || 'div').toUpperCase(), textContent: '', value: field ? '' : undefined,
		disabled: field ? false : undefined, checked: /INPUT/.test(String(tag || '').toUpperCase()) ? false : undefined, selected: field ? false : undefined, style: {}, dataset: {}, children: [], className: '',
		classList: { add: function () {}, remove: function () {} },
		appendChild: function (c) { c.parent = e; e.children.push(c); return c; },
		remove: function () { if (e.parent) { var i = e.parent.children.indexOf(e); if (i >= 0) e.parent.children.splice(i, 1); } },
		querySelectorAll: function (sel) { return e === byId.content && sel === '.tabs button' ? tabs : []; },
		addEventListener: function () {}, focus: function () { document.activeElement = e; },
	};
	var html = '';
	Object.defineProperty(e, 'innerHTML', {
		get: function () { return html; },
		set: function (v) {
			html = v;
			// the whole page is rebuilt through #content; #dinfo is rebuilt on its own while the login card stays
			var page = e === byId.content;
			if (page) {
				Object.keys(byId).forEach(function (k) { if (['hdr', 'main', 'msgs', 'content'].indexOf(k) < 0) delete byId[k]; });
				tabs = [];
			}
			var m, tags = /<([a-z]+)\b([^>]*)>/g, seen = {};
			while ((m = tags.exec(v))) {
				var id = /(?:^|\s)id="([^"]+)"/.exec(m[2]);
				if (!id) continue;
				// in a browser getElementById returns the first match and the others are unreachable
				if (seen[id[1]]) throw new Error('duplicate id in the page markup: ' + id[1]);
				seen[id[1]] = true;
				var el = new El(id[1], m[1]);
				if (/(?:^|\s)disabled(?:\s|$)/.test(m[2])) el.disabled = true;
				byId[id[1]] = el;
			}
			if (!page) return;
			var buttons = /<button data-t="([a-z]+)"/g;
			while ((m = buttons.exec(v))) { var b = new El('', 'button'); b.dataset.t = m[1]; tabs.push(b); }
		},
	});
	return e;
}
var document = {
	hidden: false, activeElement: null,
	getElementById: function (id) { return byId[id] || null; },
	createElement: function (tag) { return new El('', tag); },
	addEventListener: function (type, fn) { handlers[type] = fn; },
};
['hdr', 'main', 'msgs', 'content'].forEach(function (id) { byId[id] = new El(id); });
var location = { reload: function () { calls.push({ cmd: 'reload' }); } };
function sleep(ms) { return new Promise(function (r) { setTimeout(r, ms); }); }
function count(cmd) { return calls.filter(function (c) { return c.cmd === cmd; }).length; }
var loggedOutStatus = { ok: true, loggedIn: false, daemonUp: true, enabled: false, regions: [], legal: [{ label: '服务条款', url: 'https://example.invalid/terms' }], tunnel: { state: 'stopped' } };
var homeStatus = { ok: true, loggedIn: true, enabled: false, daemonUp: true, label: 'u@example.com', deviceId: 'dev-1', deviceName: 'rt', regions: [{ code: 'mock', label: '测试出口', current: true }], tunnel: { state: 'stopped', handshakeAgeSec: -1, rxBytes: 0, txBytes: 0 } };
var connectedStatus = JSON.parse(JSON.stringify(homeStatus));
connectedStatus.tunnel = { state: 'connected', handshakeAgeSec: 3, rxBytes: 10, txBytes: 20, candidate: '192.0.2.1:51820', obfs: true, since: '2026-12-10T00:00:00Z' };
var autoStatus = JSON.parse(JSON.stringify(connectedStatus));
autoStatus.enabled = true;
autoStatus.tunnel.state = 'connecting';
var paidStatus = JSON.parse(JSON.stringify(homeStatus));
paidStatus.planId = 'day_10g';
paidStatus.planUntil = '2026-12-11T00:00:00Z';
var statusNow = function () { return loggedOutStatus; };
// what the account server says about the device login: pending until a scenario decides otherwise
var devSeq = 0;
var devicePoll = function (a) { return { pending: true }; };
// what redeeming a code does; the plan portal scenario sets it before clicking 兑换
var redeemAnswer = { ok: true };
function reply(cmd, body) {
	if (cmd === 'status') return statusNow();
	if (cmd === 'usage') return { line: '80 GB / 200 GB', devices: [] };
	if (cmd === 'doctor') return { checks: [{ name: 'x', ok: true, detail: 'y' }] };
	if (cmd === 'logs') return { lines: ['line one', 'line two'] };
	if (cmd === 'login-email-request') return { expiresIn: 600 };
	if (cmd === 'login-device-start') return { verificationUrl: 'https://example.invalid/dev', userCode: 'ABC-123', expiresIn: 600, interval: 1, deviceCode: 'dc-' + (++devSeq) };
	if (cmd === 'login-device-poll') return devicePoll(body.args);
	if (cmd === 'pay') return { ok: true, plans: [{ planId: 'day_10g', name: '单日 10G', price: '$1', quota: '10GB', durationDays: 1, period: '天' }, { planId: 'month_100g', name: '包月 100G', price: '$5', quota: '100GB', durationDays: 30, period: '月' }], buyUrl: 'https://t.me/example_bot?start=buy', telegram: { methods: ['alipay', 'usdt'] }, guide: '购买步骤：\n  1. 加入 Telegram 群组（下方链接）' };
	if (cmd === 'redeem') return redeemAnswer;
	return { ok: true };
}
function fetch(url, opts) {
	var body = {};
	try { body = JSON.parse(opts.body); } catch (err) {}
	calls.push({ cmd: body.cmd, args: body.args, body: body, url: url });
	return new Promise(function (res) { setTimeout(function () { res({ json: async function () { return reply(body.cmd, body); } }); }, 5); });
}
`

// consoleScenarioLoggedOut: the first screen a user sees. It has to hold still - one status
// request, nothing rebuilt - so the form can be typed in and the tabs and buttons work.
const consoleScenarioLoggedOut = `
var statusNow = function () { return loggedOutStatus; };
(async function () {
	await sleep(300);
	assert(byId.email_in, 'login card rendered');
	assert(byId.email_in.tagName === 'INPUT' && byId.email.tagName === 'DIV', 'tab panel and email input do not each have their own id');
	var typed = byId.email_in;
	typed.focus(); typed.value = 'user@example.com';
	await sleep(700);
	assert.strictEqual(count('status'), 1, 'status requests while the login card sits idle');
	assert(byId.email_in === typed, 'the login card was rebuilt while idle');
	assert.strictEqual(byId.email_in.value, 'user@example.com', 'the typed email was lost');
	assert.strictEqual(byId.verify.disabled, true, '登录 must wait for a code to be sent');
	// off to another tab and back: the card stays exactly as it is, typed email included
	document.hidden = true; document.hidden = false; handlers.visibilitychange();
	await sleep(200);
	assert(byId.email_in === typed && byId.email_in.value === 'user@example.com', 'coming back to the tab replaced the login card');
	tabs[1].onclick();
	assert.strictEqual(byId.device.style.display, '', 'device tab not shown');
	assert.strictEqual(byId.email.style.display, 'none', 'email tab not hidden');
	byId.send.onclick(); await sleep(60);
	assert.strictEqual(count('login-email-request'), 0, 'code requested without accepting the terms');
	assert(byId.msgs.children.some(function (c) { return c.className === 'error' && /服务条款/.test(c.textContent); }), 'no message for the missing terms');
	byId.terms.checked = true;
	byId.send.onclick(); await sleep(80);
	var sent = calls.filter(function (c) { return c.cmd === 'login-email-request'; })[0];
	assert(sent && sent.args.email === 'user@example.com', 'the code request did not carry the typed email');
	assert.strictEqual(byId.verify.disabled, false, '登录 stays disabled after the code was sent');
	statusNow = function () { return homeStatus; };
	byId.code.value = '123456';
	byId.verify.onclick(); await sleep(300);
	assert.strictEqual(count('login-email-verify'), 1, 'login was not submitted');
	assert(byId.up, 'the console did not move on after logging in');
	console.log('ok: login card holds still, tabs / send / login work, no polling while idle');
	process.exit(0);
})().catch(function (e) { console.error('FAIL ' + (e && e.stack || e)); process.exit(1); });
`

// consoleScenarioLoggedIn: idle (no polling), a live update (same page, new numbers) must not
// replace the form, a structural change must, and usage / diagnostics are not refetched on
// every tick.
const consoleScenarioLoggedIn = `
var statusNow = function () { return homeStatus; };
(async function () {
	await sleep(300);
	assert(byId.up, 'home rendered');
	var typed = byId.rcode; typed.value = 'CODE-1234';
	var n = count('status');
	await sleep(700);
	assert.strictEqual(count('status'), n, 'polling while logged in and idle');

	// the tunnel comes up elsewhere (CLI, plugin page) and the user returns to this tab
	statusNow = function () { return connectedStatus; };
	document.hidden = true; document.hidden = false; handlers.visibilitychange();
	await sleep(200);
	assert.strictEqual(count('status'), n + 1, 'coming back to the tab did not refresh');
	assert(byId.rcode === typed && byId.rcode.value === 'CODE-1234', 'a live update replaced the form');
	assert(/已连接/.test(byId.st.innerHTML), 'badge not updated');
	assert(/握手/.test(byId.detail.innerHTML), 'detail line not updated');

	// a live tick of the same shape is still in place
	refresh(); await sleep(200);
	assert(byId.rcode === typed && byId.rcode.value === 'CODE-1234', 'a same-shape tick replaced the form');

	// 开机自连 switched on is part of the page: it is rebuilt
	statusNow = function () { return autoStatus; };
	refresh(); await sleep(200);
	assert(byId.rcode !== typed, 'a structural change did not rebuild the page');
	assert(byId.up, 'home gone after the rebuild');
	var usage = count('usage');
	refresh(); await sleep(200);
	assert(byId.rcode && byId.rcode.value === '', 'rebuilt form is not the new one');

	// connecting: the page keeps polling, without refetching usage and diagnostics every tick
	var s = count('status');
	await sleep(3300);
	assert(count('status') > s, 'no polling while connecting');
	assert.strictEqual(count('usage'), usage, 'usage refetched on every tick');
	assert(/\n/.test(byId.logs.textContent) && !/\\n/.test(byId.logs.textContent), 'log lines are not separated by real newlines');
	console.log('ok: no idle polling, live updates keep the form, structural change rebuilds, slow usage refresh');
	process.exit(0);
})().catch(function (e) { console.error('FAIL ' + (e && e.stack || e)); process.exit(1); });
`

// consoleScenarioOtherWaysIn: the other two entries on the same card - 账号设备码 and 令牌激活.
const consoleScenarioOtherWaysIn = `
var statusNow = function () { return loggedOutStatus; };
(async function () {
	await sleep(300);
	tabs[1].onclick();
	byId.dstart.onclick(); await sleep(60);
	assert.strictEqual(count('login-device-start'), 0, 'device code requested without accepting the terms');
	assert(byId.msgs.children.some(function (c) { return c.className === 'error' && /服务条款/.test(c.textContent); }), 'no message for the missing terms (device code)');
	byId.terms.checked = true;
	byId.dstart.onclick(); await sleep(80);
	assert.strictEqual(count('login-device-start'), 1, 'device code not requested');
	assert(/ABC-123/.test(byId.dinfo.innerHTML) && /example\.invalid\/dev/.test(byId.dinfo.innerHTML), 'device code and verification link not shown');
	// the verification link opens in another tab; coming back to this one must not reset the card
	var info = byId.dinfo, shown = byId.dinfo.innerHTML, panel = byId.dstart;
	document.hidden = true; document.hidden = false; handlers.visibilitychange();
	await sleep(200);
	assert(byId.dinfo === info && byId.dinfo.innerHTML === shown, 'coming back to the tab wiped the device code');
	assert.strictEqual(byId.device.style.display, '', 'coming back to the tab switched away from the device-code tab');
	assert(panel === byId.dstart, 'the device-code panel was rebuilt');
	tabs[2].onclick();
	assert.strictEqual(byId.token.style.display, '', 'token tab not shown');
	assert.strictEqual(byId.device.style.display, 'none', 'device tab not hidden');
	byId.tok.value = 'g_test_token'; byId.order.value = 'order-1';
	statusNow = function () { return homeStatus; };
	byId.act.onclick(); await sleep(300);
	var act = calls.filter(function (c) { return c.cmd === 'login-activate'; })[0];
	assert(act && act.args.token === 'g_test_token' && act.args.order === 'order-1', 'activation did not carry the typed token and order');
	assert(byId.up, 'the console did not move on after activating');
	console.log('ok: device code and token activation work, both gated on the terms');
	process.exit(0);
})().catch(function (e) { console.error('FAIL ' + (e && e.stack || e)); process.exit(1); });
`

// consoleScenarioDevicePoll: the second half of the device-code login. A refusal from the
// account server has to be said out loud (it used to stop the polling silently and leave
// "等待确认…" on screen for good); a confirmation moves the console on by itself.
const consoleScenarioDevicePoll = `
var statusNow = function () { return loggedOutStatus; };
(async function () {
	await sleep(300);
	byId.terms.checked = true;
	tabs[1].onclick();
	// two codes in a row: the one left behind is abandoned, and must not speak up afterwards
	byId.dstart.onclick(); await sleep(80); byId.dstart.onclick(); await sleep(1400);
	var polled = calls.filter(function (c) { return c.cmd === 'login-device-poll'; });
	assert(polled.length >= 1 && polled.every(function (c) { return c.args.deviceCode === 'dc-2'; }), 'the abandoned device code is still being polled');
	assert(/等待确认/.test(byId.dinfo.innerHTML) && !/badge warn/.test(byId.dinfo.innerHTML), 'the abandoned device login changed the panel');
	// the account server refuses: that has to be said, not swallowed
	devicePoll = function () { return { ok: false, error: '设备码已过期，请重新获取' }; };
	byId.dstart.onclick(); await sleep(1400);
	assert(count('login-device-poll') >= 1, 'the page never polled for the device login');
	assert(/设备码已过期/.test(byId.dstate.textContent), 'a refused device login is not reported next to the user code');
	assert(byId.dstate.className === 'badge warn', 'the refusal is not marked as a warning');
	assert(/example\.invalid\/dev/.test(byId.dinfo.innerHTML), 'the link disappeared with the refusal');
	// the user confirms on the other device: the next poll completes the login
	devicePoll = function () { return { ok: true, loggedIn: true, tunnel: { state: 'stopped' } }; };
	statusNow = function () { return homeStatus; };
	byId.dstart.onclick(); await sleep(1400);
	assert(byId.up, 'confirming on the other device did not move the console on');
	console.log('ok: device login polls until confirmed, stays quiet when abandoned, and says so when refused');
	process.exit(0);
})().catch(function (e) { console.error('FAIL ' + (e && e.stack || e)); process.exit(1); });
`

// consoleScenarioPlanPortal: where an account without a plan lands after logging in. The current
// plan, the catalogue and the purchase link come from the pay command, and a redeemed plan is
// on screen at once. (The purchase button used to render a "[object Object]" link, and a
// redeem never changed what the device showed or used.)
const consoleScenarioPlanPortal = `
var statusNow = function () { return homeStatus; };
(async function () {
	await sleep(300);
	assert(byId.up, 'home rendered');
	assert(/免费档/.test(byId.plannow.innerHTML), 'an account without a plan is not told it is on the free tier');
	assert(/单日 10G/.test(byId.plans.innerHTML) && /包月 100G/.test(byId.plans.innerHTML), 'the catalogue is not listed');
	assert(/\$1/.test(byId.plans.innerHTML) && /10GB \/ 天/.test(byId.plans.innerHTML) && /100GB \/ 月/.test(byId.plans.innerHTML), 'price / quota / period missing from the catalogue');
	assert(/href="https:\/\/t\.me\/example_bot\?start=buy"/.test(byId.buyrow.innerHTML), 'the purchase link does not open the bot order flow');
	assert(/支付宝 \/ USDT-TRC20/.test(byId.buyrow.innerHTML), 'payment methods not named');
	byId.pay.onclick(); await sleep(80);
	assert(/加入 Telegram 群组/.test(byId.pguide.innerHTML), 'the purchase steps are not shown');
	// redeem: the device moves to the plan and says so, by the plan's name
	byId.rcode.value = 'ABCD-EFGH-JKLM-NPQR';
	redeemAnswer = { ok: true, planId: 'day_10g', durationDays: 1, activated: true };
	statusNow = function () { return paidStatus; };
	byId.redeem.onclick(); await sleep(300);
	var r = calls.filter(function (c) { return c.cmd === 'redeem'; })[0];
	assert(r && r.args.code === 'ABCD-EFGH-JKLM-NPQR', 'the typed code was not redeemed');
	assert(byId.msgs.children.some(function (c) { return c.className === 'ok' && /单日 10G/.test(c.textContent); }), 'the redeemed plan is not confirmed with its name');
	assert(/单日 10G/.test(byId.plannow.innerHTML) && /2026-12-11/.test(byId.plannow.innerHTML) && !/免费档/.test(byId.plannow.innerHTML), 'the plan line still shows the free tier after the redeem');
	assert(byId.rcode.value === '', 'the used code is still in the box after a successful redeem');
	// a rejected code: the server's own words, in the message area (not at the bottom of the page)
	byId.rcode.value = 'TOO-SHORT';
	redeemAnswer = { ok: false, error: '激活码格式不正确（16 位）' };
	byId.redeem.onclick(); await sleep(300);
	assert(byId.msgs.children.some(function (c) { return c.className === 'error' && /格式不正确/.test(c.textContent); }), 'a rejected code is not reported in the message area');
	assert(byId.rcode.value === 'TOO-SHORT', 'a rejected code was cleared from the box');
	console.log('ok: plan portal lists the catalogue with the Telegram entry, a redeemed plan shows at once');
	process.exit(0);
})().catch(function (e) { console.error('FAIL ' + (e && e.stack || e)); process.exit(1); });
`

// consoleScenarioKeyPrompt: the page a session-less visitor gets (no key in the URL, or after
// the 12 h session). One request, no polling, focus in the key field.
const consoleScenarioKeyPrompt = `
(async function () {
	await sleep(100);
	assert(byId.key && byId.key.tagName === 'INPUT', 'key prompt rendered');
	assert.strictEqual(document.activeElement, byId.key, 'the key field is not focused on load');
	byId.key.value = 'K123';
	byId.go.onclick(); await sleep(80);
	var sent = calls.filter(function (c) { return c.url === '/login'; })[0];
	assert(sent && sent.body.key === 'K123', 'the key was not submitted');
	assert.strictEqual(location.href, '/', 'the page did not move on after the key was accepted');
	await sleep(400);
	assert.strictEqual(calls.length, 1, 'the key prompt repeats requests');
	console.log('ok: key prompt submits once and moves on, nothing polls');
	process.exit(0);
})().catch(function (e) { console.error('FAIL ' + (e && e.stack || e)); process.exit(1); });
`
