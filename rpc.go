// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// tailcoop rpc <cmd> ['{json}'] — JSON helpers for the LuCI app. rpcd's file plugin
// runs it as root from /usr/share/rpcd/acl.d/luci-app-tailcoop.json; every command prints
// exactly one JSON object on stdout ("ok":true, or "ok":false,"error":"…") and exits 0 so
// the browser side always has a parseable result. Nothing here ever prints the token.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common"
	"github.com/tailcoopdev/tailcoop-openwrt-client/common/tunnelctl"
)

type regionOut struct {
	Code    string `json:"code"`
	Label   string `json:"label"`
	Current bool   `json:"current"`
	Default bool   `json:"default"`
}

type legalLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// statusOut is the single payload LuCI renders the page from.
type statusOut struct {
	OK         bool              `json:"ok"`
	LoggedIn   bool              `json:"loggedIn"`
	DaemonUp   bool              `json:"daemonUp"`
	Version    string            `json:"version"`
	Platform   string            `json:"platform"`
	Web        *webOut           `json:"web,omitempty"`
	Label      string            `json:"label,omitempty"`
	DeviceName string            `json:"deviceName,omitempty"`
	DeviceID   string            `json:"deviceId,omitempty"`
	Enabled    bool              `json:"enabled"`
	RegionCode string            `json:"regionCode,omitempty"`
	RegionLbl  string            `json:"regionLabel,omitempty"`
	PlanID     string            `json:"planId,omitempty"`
	PlanUntil  string            `json:"planUntil,omitempty"`
	Regions    []regionOut       `json:"regions"`
	Tunnel     *tunnelctl.Status `json:"tunnel"`
	Legal      []legalLink       `json:"legal"`
	Error      string            `json:"error,omitempty"`
}

func legalLinks(svc string) []legalLink {
	base := strings.TrimSuffix(svcBase(svc), "/")
	return []legalLink{
		{tr("服务条款", "Terms of Service"), safeURL(base + "/pay/terms")},
		{tr("隐私政策", "Privacy Policy"), safeURL(base + "/pay/privacy")},
		{tr("退款政策", "Refund Policy"), safeURL(base + "/pay/refund")},
	}
}

func regionsOf(s *State) []regionOut {
	out := []regionOut{}
	if s == nil {
		return out
	}
	// The exit's name in the page's language: what the service sent for it (labelEn on an
	// English page), else the built-in name of the code.
	english := uiLangIsEnglish()
	for _, e := range s.Exits {
		out = append(out, regionOut{Code: e.Region, Label: common.RegionLabelIn(e.Region, e.Label, e.LabelEN, english), Current: e.Region == s.PreferredRegion})
	}
	return out
}

// awaitUp polls the daemon after an async `up` for up to budget; returns the status and the
// error that stopped it (empty while still connecting).
func awaitUp(budget time.Duration) (*tunnelctl.Status, string) {
	deadline := time.Now().Add(budget)
	var st *tunnelctl.Status
	for {
		if s, err := callCtl(ctlReq{Op: opStatus, Lang: ctlLang()}, 5*time.Second); err == nil {
			st = s
		}
		if st != nil {
			if st.State == "connected" {
				return st, ""
			}
			if st.State == "stopped" && st.LastError != "" {
				return st, st.LastError
			}
		}
		if time.Now().After(deadline) {
			return st, ""
		}
		time.Sleep(time.Second)
	}
}

// awaitUpSince waits for a connected tunnel other than the one that was up at `prev` (its
// `since`). A region switch replaces the tunnel, and for a moment the old one is still the one
// reporting "connected": plain awaitUp would return it and the caller would report the old exit
// as the result of the switch.
func awaitUpSince(prev string, budget time.Duration) (*tunnelctl.Status, string) {
	deadline := time.Now().Add(budget)
	var st *tunnelctl.Status
	for {
		if s, err := callCtl(ctlReq{Op: opStatus, Lang: ctlLang()}, 5*time.Second); err == nil {
			st = s
		}
		if st != nil {
			if st.State == "connected" && st.Since != prev {
				return st, ""
			}
			if st.State == "stopped" && st.LastError != "" {
				return st, st.LastError
			}
		}
		if time.Now().After(deadline) {
			return st, ""
		}
		time.Sleep(time.Second)
	}
}

// planPeriodLabel names the unit a plan's quota is granted per: day passes, monthly, yearly.
func planPeriodLabel(days int) string {
	switch {
	case days >= 300:
		return tr("年", "year")
	case days >= 28:
		return tr("月", "month")
	default:
		return tr("天", "day")
	}
}

// buildStatus never fails: it reports what it could learn (logged in? daemon up?).
func buildStatus() *statusOut {
	out := &statusOut{OK: true, Version: version, Platform: plat.Name(), Regions: []regionOut{}, Legal: legalLinks("")}
	if w := webStatus(); w != nil {
		out.Web = w
	}
	s, err := loadState()
	if err == nil {
		out.LoggedIn = true
		out.Label, out.DeviceName, out.DeviceID, out.Enabled = s.Label, s.DeviceName, s.DeviceID, s.Enabled
		out.RegionCode = s.PreferredRegion
		out.RegionLbl = s.regionLabel()
		out.PlanID, out.PlanUntil = s.PlanID, s.PlanUntil
		out.Regions = regionsOf(s)
		out.Legal = legalLinks(s.SvcBase)
	}
	resp, derr := callCtlFull(ctlReq{Op: opStatus, Lang: ctlLang()}, 5*time.Second)
	st := (*tunnelctl.Status)(nil)
	if resp != nil {
		st = resp.Status
	}
	out.DaemonUp = derr == nil && st != nil
	if resp != nil && resp.Platform != "" {
		out.Platform = resp.Platform // what the running daemon detected, not this CLI process
	}
	if st != nil {
		out.Tunnel = st
		// The daemon reports the running exit under the service's Chinese name: the page gets it
		// in its own language, the same name its selector shows for that exit.
		if resp != nil && resp.RegionCode != "" {
			out.Tunnel.Region = exitName(s, resp.RegionCode, st.Region)
		}
	} else {
		out.Tunnel = &tunnelctl.Status{State: "stopped", HandshakeAgeSec: -1}
	}
	return out
}

// exitName is an exit's name for the page, in the page's language: from the exit list, else
// the built-in name of the code, else what the daemon reported.
func exitName(s *State, code, reported string) string {
	if s != nil {
		for _, e := range s.Exits {
			if e.Region == code {
				return common.RegionLabelIn(code, e.Label, e.LabelEN, uiLangIsEnglish())
			}
		}
	}
	return common.RegionLabelIn(code, reported, "", uiLangIsEnglish())
}

func failOut(err error) map[string]any {
	// On an English page the error reads English when it carries an English text of its own
	// (bilingual.go: the daemon's failures, the service's messageEn); anything else is as it is.
	text := err.Error()
	if uiLangIsEnglish() {
		text = englishOf(err)
	}
	return map[string]any{"ok": false, "error": text}
}

func runRPC(args []string) int {
	initLogger()
	cmd := ""
	var arg string
	if len(args) > 0 {
		cmd = args[0]
	}
	if len(args) > 1 {
		arg = strings.Join(args[1:], " ")
	}
	out := rpcDispatch(cmd, arg)
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(out)
	return 0
}

// rpcDispatch executes one rpc command and returns the JSON payload (shared by the rpcd
// file.exec path used by the LuCI app and by the built-in web console's /api handler).
func rpcDispatch(cmd, arg string) any {
	// The texts of the answer follow the language the LuCI page runs in (it sends "lang" with
	// every command); the web console's API shares this function and never sends the field.
	setUILang(rpcArgLang(arg))
	var out any
	switch cmd {
	case "status":
		out = buildStatus()
	case "login-email-request":
		var a struct {
			Email       string `json:"email"`
			AcceptTerms bool   `json:"acceptTerms"`
			Svc         string `json:"svc"` // optional: another control plane (tests, self-hosted); empty = the default
		}
		if err := decodeJSONArg(arg, &a); err != nil {
			out = failOut(err)
			break
		}
		if err := termsOK(a.AcceptTerms); err != nil {
			out = failOut(err)
			break
		}
		if !strings.Contains(a.Email, "@") {
			out = failOut(errors.New(tr("请输入邮箱地址", "Please enter an email address")))
			break
		}
		exp, err := emailRequest(a.Svc, a.Email)
		if err != nil {
			out = failOut(err)
			break
		}
		out = map[string]any{"ok": true, "expiresIn": exp}
	case "login-email-verify":
		var a struct {
			Email       string `json:"email"`
			Code        string `json:"code"`
			AcceptTerms bool   `json:"acceptTerms"`
		}
		if err := decodeJSONArg(arg, &a); err != nil {
			out = failOut(err)
			break
		}
		if err := termsOK(a.AcceptTerms); err != nil {
			out = failOut(err)
			break
		}
		a.Code = strings.TrimSpace(a.Code)
		if len(a.Code) < 4 {
			out = failOut(errors.New(tr("请输入邮件中的验证码", "Please enter the code from the email")))
			break
		}
		s, _ := loadState()
		if s == nil {
			s = &State{}
		}
		s.ensureDevice()
		token, uid, err := emailVerify("", a.Email, a.Code, s.DeviceID)
		if err != nil {
			out = failOut(err)
			break
		}
		if _, err := activateAndSave("", token, a.Email, "", true, s.DeviceID); err != nil {
			out = failOut(err)
			break
		}
		_ = uid
		out = buildStatus()
	case "login-device-start":
		var a struct {
			AcceptTerms bool `json:"acceptTerms"`
		}
		if err := decodeJSONArg(arg, &a); err != nil {
			out = failOut(err)
			break
		}
		if err := termsOK(a.AcceptTerms); err != nil {
			out = failOut(err)
			break
		}
		st, err := deviceLoginStart("")
		if err != nil {
			out = failOut(err)
			break
		}
		// safeURL: the service's link is rendered as an href by two admin pages (LuCI, the console);
		// a scheme other than http(s) would run script in the admin's session when clicked.
		out = map[string]any{"ok": true, "deviceCode": st.DeviceCode, "userCode": st.UserCode,
			"verificationUrl": safeURL(st.VerificationURL), "expiresIn": st.ExpiresIn, "interval": st.Interval}
	case "login-device-poll":
		var a struct {
			DeviceCode  string `json:"deviceCode"`
			AcceptTerms bool   `json:"acceptTerms"`
		}
		if err := decodeJSONArg(arg, &a); err != nil {
			out = failOut(err)
			break
		}
		token, uid, pending, err := deviceLoginPoll("", a.DeviceCode)
		if err != nil {
			out = failOut(err)
			break
		}
		if pending {
			out = map[string]any{"ok": true, "pending": true}
			break
		}
		label := uid
		if s, _ := loadState(); s != nil && s.Label != "" && strings.Contains(s.Label, "@") {
			label = s.Label
		}
		if _, err := activateAndSave("", token, label, "", true, ""); err != nil {
			out = failOut(err)
			break
		}
		out = buildStatus()
	case "login-activate":
		var a struct {
			Token       string `json:"token"`
			Order       string `json:"order"`
			AcceptTerms bool   `json:"acceptTerms"`
		}
		if err := decodeJSONArg(arg, &a); err != nil {
			out = failOut(err)
			break
		}
		if strings.TrimSpace(a.Token) == "" {
			out = failOut(errors.New(tr("缺少令牌", "Token missing")))
			break
		}
		if _, err := activateAndSave("", strings.TrimSpace(a.Token), "token", a.Order, a.AcceptTerms, ""); err != nil {
			out = failOut(err)
			break
		}
		out = buildStatus()
	case "logout":
		_, _ = callCtl(ctlReq{Op: opDown, Lang: ctlLang()}, 10*time.Second)
		if err := clearState(); err != nil {
			out = failOut(err)
			break
		}
		out = buildStatus()
	case "regions":
		s, err := loadState()
		if err != nil {
			out = failOut(err)
			break
		}
		// Always re-read: a device that logged in on an older build still holds the legacy exit
		// list (see refreshExits).
		if refreshExits(s) {
			_ = saveState(s)
		}
		out = map[string]any{"ok": true, "regions": regionsOf(s)}
	case "region":
		var a struct {
			Code string `json:"code"`
		}
		if err := decodeJSONArg(arg, &a); err != nil {
			out = failOut(err)
			break
		}
		s, err := loadState()
		if err != nil {
			out = failOut(err)
			break
		}
		if !s.regionAllowed(a.Code) {
			out = failOut(fmt.Errorf("%s %q %s", tr("区域", "Region"), a.Code, tr("不在服务端下发的出口列表中", "is not in the exit list the service delivered")))
			break
		}
		switched := false
		prev := ""
		if st := buildStatus(); st.Tunnel != nil {
			prev = st.Tunnel.Since
		}
		if s.PreferredRegion == a.Code {
			_ = saveState(s)
		} else {
			s.PreferredRegion = a.Code
			if err := saveState(s); err != nil {
				out = failOut(err)
				break
			}
			if buildStatus().Tunnel.State != "stopped" {
				if _, err := callCtl(ctlReq{Op: opUp, Region: a.Code, Lang: ctlLang()}, 15*time.Second); err != nil {
					out = failOut(err)
					break
				}
				switched = true
			}
		}
		st := buildStatus()
		if switched {
			// The switch replaces the tunnel: wait for the new one as `up` does, so the page
			// gets the new exit instead of the old one or a momentary "未连接" (it keeps polling
			// if this runs out).
			if t, _ := awaitUpSince(prev, 12*time.Second); t != nil {
				st.Tunnel = t
			}
		}
		out = st
	case "up":
		var a struct {
			Region string `json:"region"`
		}
		if err := decodeJSONArg(arg, &a); err != nil {
			out = failOut(err)
			break
		}
		if _, err := callCtl(ctlReq{Op: opUp, Region: a.Region, Lang: ctlLang()}, 15*time.Second); err != nil {
			st := buildStatus()
			st.OK, st.Error = false, err.Error()
			out = st
			break
		}
		st := buildStatus()
		if st.Tunnel.State != "connected" {
			t, msg := awaitUp(12 * time.Second)
			if t != nil {
				st.Tunnel = t
			}
			if msg != "" && t != nil && t.State == "stopped" {
				st.OK, st.Error = false, msg
			}
		}
		out = st
	case "down":
		if _, err := callCtl(ctlReq{Op: opDown, Lang: ctlLang()}, 15*time.Second); err != nil {
			st := buildStatus()
			st.OK, st.Error = false, err.Error()
			out = st
			break
		}
		out = buildStatus()
	case "usage":
		var a struct {
			Days int `json:"days"`
		}
		if err := decodeJSONArg(arg, &a); err != nil {
			out = failOut(err)
			break
		}
		out = rpcUsage(a.Days)
	case "redeem":
		var a struct {
			Code string `json:"code"`
		}
		if err := decodeJSONArg(arg, &a); err != nil {
			out = failOut(err)
			break
		}
		s, err := loadState()
		if err != nil {
			out = failOut(err)
			break
		}
		res, e := redeemAndActivate(s, a.Code)
		if e != nil {
			out = failOut(e)
			break
		}
		out = res
	case "pay":
		s, err := loadState()
		if err != nil {
			out = failOut(err)
			break
		}
		cfg, err := common.FetchPayConfig(s.SvcBase, s.Token)
		if err != nil {
			out = failOut(err)
			break
		}
		m := map[string]any{"ok": true, "redeemEnabled": cfg.RedeemEnabled, "billingMode": cfg.BillingMode,
			"telegram": cfg.Telegram, "guide": common.BuyGuide(cfg), "buyUrl": safeURL(common.BuyURL(cfg))}
		// The catalogue is what the bot sells. When it cannot be read the purchase entry
		// (buy link + redeem box) has to stay usable all the same.
		if plans, perr := common.FetchPlans(s.SvcBase, s.Token); perr == nil {
			list := make([]map[string]any, 0, len(plans))
			for _, p := range common.Purchasable(plans) {
				list = append(list, map[string]any{"planId": p.PlanID, "name": p.DisplayNameIn(uiLangIsEnglish()),
					"price": common.FormatPrice(p.PriceCents, p.Currency), "quota": p.QuotaLabel(),
					"durationDays": p.DurationDays, "period": planPeriodLabel(p.DurationDays)})
			}
			m["plans"] = list
		} else {
			m["plansError"] = perr.Error()
		}
		out = m
	case "logs":
		var a struct {
			Lines int `json:"lines"`
		}
		if err := decodeJSONArg(arg, &a); err != nil {
			out = failOut(err)
			break
		}
		out = map[string]any{"ok": true, "lines": rpcLogs(a.Lines)}
	case "events":
		// The daemon's recent happenings in the page's language: what the page shows where it
		// used to show the raw log (kept for the CLI and for support, see rpcLogs).
		out = eventsOut()
	case "doctor":
		out = map[string]any{"ok": true, "checks": doctorChecks()}
	case "version":
		out = map[string]any{"ok": true, "version": version}
	default:
		out = failOut(fmt.Errorf("unknown rpc command %q", cmd))
	}
	return out
}

type usageDev struct {
	Name    string `json:"name"`
	RxBytes int64  `json:"rxBytes"`
	TxBytes int64  `json:"txBytes"`
}

type histRow struct {
	Label   string `json:"label"`
	RxBytes int64  `json:"rxBytes"`
	TxBytes int64  `json:"txBytes"`
	Total   int64  `json:"totalBytes"`
	Current bool   `json:"current"`
}

func rpcUsage(days int) any {
	if days <= 0 {
		days = 7
	}
	s, err := loadState()
	if err != nil {
		return failOut(err)
	}
	u, err := common.FetchUsage(s.SvcBase, s.Token)
	if err != nil {
		return failOut(err)
	}
	type usageOut struct {
		OK         bool       `json:"ok"`
		PlanID     string     `json:"planId"`
		QuotaBytes int64      `json:"quotaBytes"`
		UsedBytes  int64      `json:"usedBytes"`
		CycleStart string     `json:"cycleStart"`
		CycleEnd   string     `json:"cycleEnd"`
		Line       string     `json:"line"`
		Devices    []usageDev `json:"devices"`
		History    []histRow  `json:"history"`
	}
	out := usageOut{OK: true, PlanID: u.PlanID, QuotaBytes: u.QuotaBytes, UsedBytes: u.UsedBytes,
		CycleStart: u.CycleStart, CycleEnd: u.CycleEnd, Line: u.UsageLine(0), Devices: []usageDev{}, History: []histRow{}}
	for _, d := range u.Usage {
		out.Devices = append(out.Devices, usageDev{Name: d.Name, RxBytes: d.RxBytes, TxBytes: d.TxBytes})
	}
	if rows, _, err := common.FetchUsageHistory(s.SvcBase, s.Token, days); err == nil {
		for _, r := range rows {
			out.History = append(out.History, histRow{Label: r.Label, RxBytes: r.RxBytes, TxBytes: r.TxBytes, Total: r.Total, Current: r.Current})
		}
	}
	return out
}

func rpcLogs(n int) []string {
	if n <= 0 {
		n = 50
	}
	lines := []string{}
	if plat.Name() == "openwrt" {
		if _, err := exec.LookPath("logread"); err == nil {
			if b, err := exec.Command("logread", "-e", "tailcoop").Output(); err == nil {
				lines = splitLines(string(b))
			}
		}
	} else {
		if b, err := os.ReadFile(daemonLogFile()); err == nil {
			lines = splitLines(string(b))
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	// Addresses in the log (written before the masking of the label, or by a caller that
	// formats it itself) are masked before they leave the box.
	return redactLines(lines)
}

// eventsOut is the daemon's recent happenings in the page's language (bilingual.go), newest
// first, with the addresses masked as the raw log's are (rpcLogs). A daemon that does not
// answer is the answer: the page shows why, in the text a failed connect gives too.
func eventsOut() map[string]any {
	resp, err := callCtlFull(ctlReq{Op: opEvents, Lang: ctlLang()}, 5*time.Second)
	if err != nil {
		return failOut(err)
	}
	out := make([]map[string]any, 0, len(resp.Events))
	for _, e := range resp.Events {
		item := map[string]any{"at": e.At, "text": redactEmails(e.Text)}
		if e.Again > 1 {
			item["again"] = e.Again
		}
		out = append(out, item)
	}
	return map[string]any{"ok": true, "events": out}
}

func splitLines(s string) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

type check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// minSaneYear: a router without a battery-backed clock comes up at its firmware epoch after a
// restart (RT-AX58U on Merlin 388: 2024-01-01). Everything this client does to the outside
// world needs a later date: TLS certificate checks, and WireGuard handshakes, whose TAI64N
// timestamps are the wall clock and must be newer than the last one the exit accepted.
const minSaneYear = 2026

func clockSane() bool { return time.Now().Year() >= minSaneYear }

func doctorChecks() []check {
	var cs []check
	add := func(name string, ok bool, detail string) { cs = append(cs, check{name, ok, detail}) }
	// TUN device: ready, or loadable by the platform at connect time (vendor firmwares ship
	// the tun module unloaded until a VPN feature needs it).
	tunOK, tunDetail := tunReady(), tr("可用", "Available")
	if !tunOK && tunProvisionable() {
		tunOK, tunDetail = true, tr("暂未加载：连接时自动加载 tun 模块", "Not loaded yet: the tun module is loaded when connecting")
	} else if !tunOK {
		tunDetail = tr("缺失：需要 TUN 支持（OpenWrt 安装 kmod-tun）", "Missing: TUN support is required (install kmod-tun on OpenWrt)")
	}
	add(tunDevicePath(), tunOK, tunDetail)
	// System clock: unsynced after a restart until NTP catches up (no RTC on routers).
	clockOK, now := clockSane(), time.Now()
	add(tr("系统时间", "System clock"), clockOK, map[bool]string{
		true:  now.Format("2006-01-02 15:04 MST"),
		false: fmt.Sprintf("%s%s%s", tr("未同步（", "Not synchronised ("), now.Format("2006-01-02"), tr("）：重启后需等 NTP 对时，期间握手与证书校验都会失败", "): after a restart NTP needs time, and handshakes and certificate checks fail until then")),
	}[clockOK])
	// Routing tools: iproute2 on Linux, ifconfig + route on FreeBSD (OPNsense).
	tools, toolName := []string{"ip"}, tr("ip 命令", "ip command")
	if isFreeBSD() {
		tools, toolName = []string{"ifconfig", "route"}, tr("ifconfig/route 命令", "ifconfig/route command")
	}
	haveTools := true
	for _, t := range tools {
		if _, err := exec.LookPath(t); err != nil {
			haveTools = false
		}
	}
	add(toolName, haveTools, map[bool]string{
		true:  tr("可用", "Available"),
		false: fmt.Sprintf("%s%s%s", tr("缺失：需要 ", "Missing: the "), strings.Join(tools, " + "), tr(" 命令", " command is required")),
	}[haveTools])
	fw, dnsC := plat.FirewallCheck(), plat.DNSCheck()
	add(fw.Name, fw.OK, fw.Detail)
	add(dnsC.Name, dnsC.OK, dnsC.Detail)
	// The CA bundle locations of every supported system. Go reads /etc/ssl/cert.pem on FreeBSD;
	// OPNsense ships its bundle under /usr/local instead (detectPlatform points SSL_CERT_FILE there).
	caOK := fileExists("/etc/ssl/certs/ca-certificates.crt") || fileExists("/etc/ssl/certs/ca-bundle.crt") ||
		fileExists("/etc/ssl/cert.pem") || os.Getenv("SSL_CERT_FILE") != ""
	add(tr("CA 根证书", "CA root certificates"), caOK, map[bool]string{true: tr("可用", "Available"), false: tr("缺失：需要 ca-bundle", "Missing: ca-bundle is required")}[caOK])
	_, derr := callCtl(ctlReq{Op: opStatus, Lang: ctlLang()}, 3*time.Second)
	add(tr("tunneld 守护进程", "tunneld daemon"), derr == nil, map[bool]string{true: tr("运行中", "Running"), false: tr("不可达：", "Unreachable: ") + plat.DaemonStartHint()}[derr == nil])
	logged := loggedIn()
	add(tr("登录态", "Sign-in"), logged, map[bool]string{true: tr("已登录", "Signed in"), false: tr("未登录", "Not signed in")}[logged])
	// Platform checks beyond the base image's contract (flow offloading, left-over config).
	cs = append(cs, ExtraDoctorChecks()...)
	return cs
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
