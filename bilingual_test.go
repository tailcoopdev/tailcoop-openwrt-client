// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common"
	"github.com/tailcoopdev/tailcoop-openwrt-client/common/wgconfig"
)

// bilingual_test.go — 守护进程的两种语言（bilingual.go）。守护进程常驻、没有页面语言：它把
// 自己措辞的失败和经历各记两份，控制请求用 ctlReq.Lang 指明要哪一种；rpc 进程再把 LuCI
// 页面的语言传进去。

// useLanguage sets the language of this test process's answers and puts it back afterwards.
func useLanguage(t *testing.T, lang string) {
	t.Helper()
	setUILang(lang)
	t.Cleanup(func() { setUILang("zh-cn") })
}

func TestBiErrfFollowsTheLanguageOfItsProcess(t *testing.T) {
	inner := errors.New("dial tcp 192.0.2.1:443: connect: connection refused")
	err := biErrf("获取 WireGuard 配置: %w", "fetching the WireGuard config: %w", inner)
	useLanguage(t, "zh-cn")
	if got := err.Error(); got != "获取 WireGuard 配置: "+inner.Error() {
		t.Errorf("Chinese process: %q", got)
	}
	if got := englishOf(err); got != "fetching the WireGuard config: "+inner.Error() {
		t.Errorf("englishOf: %q", got)
	}
	if !errors.Is(err, inner) {
		t.Error("the wrapped error must still be found through errors.Is")
	}
	setUILang("en")
	if got := err.Error(); got != "fetching the WireGuard config: "+inner.Error() {
		t.Errorf("English process (a rpc process on an English page): %q", got)
	}
}

func TestEnglishOfWrappedAndServiceFailures(t *testing.T) {
	useLanguage(t, "zh-cn")
	b := biErrf("获取 WireGuard 配置: %w", "fetching the WireGuard config: %w", errors.New("x"))
	if got := englishOf(fmt.Errorf("wg key: %w", b)); got != "wg key: fetching the WireGuard config: x" {
		t.Errorf("a wrapper around a bilingual failure: %q", got)
	}
	// The service's own message: English when it sent one next to the Chinese, as it is otherwise.
	se := &wgconfig.ErrServer{Code: "DEVICE_LIMIT", Message: "设备数已达上限，请先移除其他设备", MessageEN: "Device limit reached, please remove another device first"}
	want := "fetching the WireGuard config: DEVICE_LIMIT: Device limit reached, please remove another device first"
	if got := englishOf(biErrf("获取 WireGuard 配置: %w", "fetching the WireGuard config: %w", se)); got != want {
		t.Errorf("a service error with an English message: %q", got)
	}
	if got := biErrf("获取 WireGuard 配置: %w", "fetching the WireGuard config: %w", se).Error(); got != "获取 WireGuard 配置: DEVICE_LIMIT: 设备数已达上限，请先移除其他设备" {
		t.Errorf("the Chinese text changed: %q", got)
	}
	plain := &wgconfig.ErrServer{Code: "X_Y", Message: "服务端没有给英文"}
	if got := englishOf(plain); got != plain.Error() {
		t.Errorf("a service error without English must stay as it is: %q", got)
	}
	api := &common.APIError{Status: 429, Code: "RATE_LIMITED", Message: "请求过于频繁，请稍后再试", MessageEN: "Too many requests, please try again later"}
	if got := englishOf(fmt.Errorf("redeem: %w", api)); got != "redeem: Too many requests, please try again later" {
		t.Errorf("a wrapper around an APIError: %q", got)
	}
	if got := englishOf(errors.New("ipc: invalid key")); got != "ipc: invalid key" {
		t.Errorf("a system error: %q", got)
	}
	// A failure the common library words (nothing listens on port 1), wrapped the way rpc wraps it.
	_, lib := common.FetchPlans("http://127.0.0.1:1", "tok")
	if lib == nil {
		t.Fatal("FetchPlans against a closed port must fail")
	}
	if got := lib.Error(); !strings.HasPrefix(got, "套餐拉取失败: ") {
		t.Errorf("the library's Chinese changed: %q", got)
	}
	if got := englishOf(fmt.Errorf("pay: %w", lib)); !strings.HasPrefix(got, "pay: plans could not be read: ") {
		t.Errorf("the library's failure in English: %q", got)
	}
	if got := englishOf(nil); got != "" {
		t.Errorf("no failure: %q", got)
	}
}

// The daemon answers in the language a control request names: lastError of the status and the
// text of a failed `up`. The CLI and the web console send no language and keep Chinese.
func TestCtlAnswerFollowsTheRequestedLanguage(t *testing.T) {
	startCtlServer(t)
	useLanguage(t, "zh-cn")
	mu.Lock()
	setLastErr(biErrf("获取 WireGuard 配置: %w", "fetching the WireGuard config: %w", errors.New("boom")))
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); clearLastErr(); mu.Unlock() })

	resp, err := callCtlFull(ctlReq{Op: opStatus}, 2*time.Second)
	if err != nil || resp.Status == nil {
		t.Fatalf("status: %v", err)
	}
	if got := resp.Status.LastError; got != "获取 WireGuard 配置: boom" {
		t.Errorf("no language asked: lastError = %q", got)
	}
	resp, err = callCtlFull(ctlReq{Op: opStatus, Lang: "en-US"}, 2*time.Second)
	if err != nil || resp.Status == nil {
		t.Fatalf("status in English: %v", err)
	}
	if got := resp.Status.LastError; got != "fetching the WireGuard config: boom" {
		t.Errorf("English asked: lastError = %q", got)
	}

	dir := t.TempDir()
	t.Setenv("TAILCOOP_STATE_DIR", dir)
	if err := saveState(&State{SvcBase: "http://192.0.2.1:1", Token: "g_t", DeviceID: "owrt-t", DeviceName: "owrt-t",
		Exits: []common.ExitEntry{{Region: "mock", Label: "测试出口"}}}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	clearLastErr() // the region error is the answer's own text, not a stored failure
	mu.Unlock()
	_, err = callCtl(ctlReq{Op: opUp, Region: "nope"}, 2*time.Second)
	if err == nil || err.Error() != `区域 "nope" 不在服务端下发的出口列表中` {
		t.Errorf(`up with an unknown region: %v`, err)
	}
	_, err = callCtl(ctlReq{Op: opUp, Region: "nope", Lang: "en"}, 2*time.Second)
	if err == nil || err.Error() != `region "nope" is not in the exit list the service sent` {
		t.Errorf(`up with an unknown region, English asked: %v`, err)
	}
}

// What the daemon lives through is kept in both languages, newest first: the same thing again is
// counted, not listed again - also with other things between, the way a retry round alternates -
// and only the newest eventsKept stay.
func TestEventsAreKeptInBothLanguages(t *testing.T) {
	startCtlServer(t)
	useLanguage(t, "zh-cn")
	fetch := biErrf("获取 WireGuard 配置: %w", "fetching the WireGuard config: %w", errors.New("refused"))
	mu.Lock()
	resetEvents()
	happening("启动失败：%v（%s 后重试）", "Start failed: %v (next attempt in %s)", fetch, 5*time.Minute)
	happening("启动失败：%v（%s 后重试）", "Start failed: %v (next attempt in %s)", fetch, 5*time.Minute)
	happeningTexts("隧道已断开（用户操作）", "Tunnel down (stopped by the user)")
	en, zh := recentEvents(true), recentEvents(false)
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); resetEvents(); mu.Unlock() })

	if len(zh) != 2 || len(en) != 2 {
		t.Fatalf("%d Chinese and %d English events, want 2 each", len(zh), len(en))
	}
	if zh[0].Text != "隧道已断开（用户操作）" || en[0].Text != "Tunnel down (stopped by the user)" || zh[0].Again != 0 {
		t.Errorf("the newest event: zh %+v, en %+v", zh[0], en[0])
	}
	if zh[1].Text != "启动失败：获取 WireGuard 配置: refused（5m0s 后重试）" || zh[1].Again != 1 {
		t.Errorf("the failure before it, listed once for two occurrences: %+v", zh[1])
	}
	if en[1].Text != "Start failed: fetching the WireGuard config: refused (next attempt in 5m0s)" {
		t.Errorf("the same in English: %+v", en[1])
	}

	// Over the socket, in the language of the request.
	resp, err := callCtlFull(ctlReq{Op: opEvents, Lang: "en"}, 2*time.Second)
	if err != nil || len(resp.Events) != 2 {
		t.Fatalf("events in English: %v (%+v)", err, resp)
	}
	if resp.Events[0].Text != en[0].Text || resp.Events[1].Text != en[1].Text {
		t.Errorf("events in English: %+v", resp.Events)
	}
	resp, err = callCtlFull(ctlReq{Op: opEvents}, 2*time.Second)
	if err != nil || len(resp.Events) != 2 || resp.Events[0].Text != zh[0].Text {
		t.Errorf("events without a language: %v (%+v)", err, resp)
	}

	// A retry round alternates two sentences: two lines with their counts, not a pair per round.
	mu.Lock()
	resetEvents()
	for i := 0; i < 6; i++ {
		happeningTexts("隧道应当在线，正在启动（出口 mock）", "The tunnel should be up, starting it (exit mock)")
		happening("启动失败：%v（%s 后重试）", "Start failed: %v (next attempt in %s)", fetch, 20*time.Second)
	}
	en, zh = recentEvents(true), recentEvents(false)
	mu.Unlock()
	if len(zh) != 2 || len(en) != 2 {
		t.Fatalf("six rounds left %d Chinese and %d English lines, want 2 each", len(zh), len(en))
	}
	if zh[0].Text != "启动失败：获取 WireGuard 配置: refused（20s 后重试）" || zh[0].Again != 5 || en[0].Again != 5 {
		t.Errorf("the failure: %+v / %+v", zh[0], en[0])
	}
	if zh[1].Text != "隧道应当在线，正在启动（出口 mock）" || zh[1].Again != 5 || en[1].Text != "The tunnel should be up, starting it (exit mock)" {
		t.Errorf("the start before it: %+v / %+v", zh[1], en[1])
	}
	// Further back than the window, the same sentence is a new event.
	mu.Lock()
	resetEvents()
	for _, t2 := range [][2]string{{"一", "one"}, {"二", "two"}, {"三", "three"}, {"四", "four"}, {"一", "one"}} {
		happeningTexts(t2[0], t2[1])
	}
	n := len(events)
	mu.Unlock()
	if n != 5 {
		t.Errorf("%d events: a sentence from before the window must not be merged", n)
	}

	// Only the newest stay.
	mu.Lock()
	resetEvents()
	for i := 0; i < eventsKept+7; i++ {
		happening("第 %d 件事", "happening no. %d", i)
	}
	n, first := len(events), events[0].zh
	mu.Unlock()
	if n != eventsKept || first != "第 56 件事" {
		t.Errorf("%d events kept, the first is %q: want %d, the newest kept first", n, first, eventsKept)
	}
}

// Through the rpc, as the page calls it: the names of the exits and the events in the language
// of the page, and a daemon that does not answer named in that language too.
func TestRpcAnswersFollowThePageLanguage(t *testing.T) {
	startCtlServer(t)
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	if err := saveState(&State{SvcBase: "http://192.0.2.1:1", Token: "g_t", DeviceID: "owrt-t", DeviceName: "owrt-t", PreferredRegion: "mock",
		Exits: []common.ExitEntry{{Region: "mock", Label: "测试出口", LabelEN: "Test exit"}, {Region: "usw", Label: "美国西部"}, {Region: "zzz", Label: "自定义"}}}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	resetEvents()
	happeningTexts("隧道已建立（出口 mock）", "Tunnel up (exit mock)")
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); resetEvents(); mu.Unlock() })

	for _, tc := range []struct {
		lang           string
		want           []string
		current, event string
	}{
		{"en", []string{"Test exit", "US West", "自定义"}, "Test exit", "Tunnel up (exit mock)"},
		{"zh-cn", []string{"测试出口", "美国西部", "自定义"}, "测试出口", "隧道已建立（出口 mock）"},
	} {
		st, ok := rpcDispatch("status", fmt.Sprintf(`{"lang":%q}`, tc.lang)).(*statusOut)
		if !ok || !st.OK {
			t.Fatalf("%s: status = %#v", tc.lang, st)
		}
		var got []string
		for _, r := range st.Regions {
			got = append(got, r.Label)
		}
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("%s: exit names = %v, want %v", tc.lang, got, tc.want)
		}
		if st.RegionLbl != tc.current {
			t.Errorf("%s: the current exit = %q, want %q", tc.lang, st.RegionLbl, tc.current)
		}
		raw, _ := json.Marshal(rpcDispatch("events", fmt.Sprintf(`{"lang":%q}`, tc.lang)))
		if !strings.Contains(string(raw), `"text":`+fmt.Sprintf("%q", tc.event)) {
			t.Errorf("%s: events = %s, want the event %q", tc.lang, raw, tc.event)
		}
	}

	// A failed command on an English page reads the English the failure carries.
	useLanguage(t, "en")
	out := failOut(fmt.Errorf("登录: %w", &common.APIError{Code: "RATE_LIMITED", Message: "请求过于频繁，请稍后再试", MessageEN: "Too many requests, please try again later"}))
	if out["error"] != "登录: Too many requests, please try again later" {
		t.Errorf("failOut on an English page: %#v", out)
	}

	t.Setenv("TAILCOOP_SOCKET", filepath.Join(t.TempDir(), "nothing.sock"))
	out = rpcDispatch("events", `{"lang":"en"}`).(map[string]any)
	if out["ok"] != false || !strings.Contains(fmt.Sprint(out["error"]), "tunneld unreachable") {
		t.Errorf("events with no daemon, English page: %#v", out)
	}
}
