// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// Built-in web console for router platforms without a plugin UI (ASUSWrt-Merlin, DD-WRT,
// generic Linux boxes). OpenWrt has LuCI (luci-app-tailcoop), so the console is off there
// unless TAILCOOP_WEB=1 is exported by the init script.
//
// Security model (the console runs as root and can control the tunnel):
//
//	LAN only   both ends of the connection have to be on the LAN side. The peer address has to be
//	           private (RFC1918 / link-local / ULA / loopback), and the address the connection
//	           arrived on must not belong to an interface that carries the default route: the
//	           service listens on 0.0.0.0, and behind a double NAT / CGNAT the WAN address is
//	           private too, so the upstream box would get in on the peer check alone. A box with
//	           a single interface has no WAN side to tell apart and is judged by the peer address
//	           only; where that is not enough, TAILCOOP_WEB_LISTEN / uci tailcoop.web.listen
//	           names the LAN address the console binds to (webAllowed, lanSide).
//	access key the first time, the browser must present the per-install key
//	           (<state>/web_key, shown by `tailcoop status` to root over SSH):
//	           http://<router>:<port>/?key=<key> → session cookie (12h). Nobody on the LAN
//	           can control the tunnel or rebind the router to another account without it.
//	same origin every POST must carry the X-Requested-With: TailCoop header (a cross-site
//	           form cannot set it) and, when an Origin is sent, it must match the host.
//	rpc       /api/rpc runs the same rpcDispatch the LuCI app uses, restricted to the same
//	           command allow-list as the rpcd ACL.

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/template"
	"time"
)

const (
	webDefaultPort   = 7788
	webPortTries     = 12 // a taken default port moves up to this many ports
	webSessionTTL    = 12 * time.Hour
	webCookieName    = "tailcoop_session"
	webHeaderRequest = "TailCoop"
)

type webOut struct {
	Enabled bool   `json:"enabled"`
	Port    int    `json:"port"`
	Error   string `json:"error,omitempty"` // the daemon could not bind: why there is no console
	Key     string `json:"-"`               // never serialized into rpc status; `tailcoop status` prints the URL
}

var webSessions = struct {
	sync.Mutex
	m map[string]time.Time
}{m: map[string]time.Time{}}

// webEnabled: TAILCOOP_WEB=1/0 overrides, then a marker file, then the platform default.
func webEnabled() bool {
	if v := os.Getenv("TAILCOOP_WEB"); v != "" {
		return v == "1" || v == "true" || v == "yes"
	}
	if fileExists(filepath.Join(stateDir(), "web_disabled")) {
		return false
	}
	return plat.WebUIDefault()
}

func webPort() int {
	if v := os.Getenv("TAILCOOP_WEB_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n < 65536 {
			return n
		}
	}
	if b, err := os.ReadFile(filepath.Join(stateDir(), "web_port")); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 0 && n < 65536 {
			return n
		}
	}
	return webDefaultPort
}

// webPortPinned: the port was set explicitly (env or <state>/web_port) and must bind as is.
func webPortPinned() bool {
	if os.Getenv("TAILCOOP_WEB_PORT") != "" {
		return true
	}
	return fileExists(filepath.Join(stateDir(), "web_port"))
}

// The daemon records where the console really listens, so other processes (tailcoop status,
// rpc) report that port instead of the configured one. web_error holds why a bind failed.
func webBoundFile() string { return filepath.Join(stateDir(), "web_bound") }
func webErrorFile() string { return filepath.Join(stateDir(), "web_error") }

func webActivePort() int {
	b, err := os.ReadFile(webBoundFile())
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n <= 0 || n >= 65536 {
		return 0
	}
	return n
}

func webLastError() string {
	b, err := os.ReadFile(webErrorFile())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// webReportedPort is where the console is (or, before the daemon ran, will be) reachable.
func webReportedPort() int {
	if p := webActivePort(); p > 0 {
		return p
	}
	return webPort()
}

// webStatus is attached to rpc status so the CLI / web page can show where the console is.
func webStatus() *webOut {
	if !webEnabled() {
		return nil
	}
	if e := webLastError(); e != "" && webActivePort() == 0 {
		return &webOut{Enabled: false, Port: webPort(), Error: e}
	}
	return &webOut{Enabled: true, Port: webReportedPort()}
}

// webKey returns the per-install access key, creating it on first use (0600).
func webKey() (string, error) {
	p := filepath.Join(stateDir(), "web_key")
	if b, err := os.ReadFile(p); err == nil {
		if k := strings.TrimSpace(string(b)); len(k) >= 16 {
			return k, nil
		}
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	key := hex.EncodeToString(raw)
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(p, []byte(key+"\n"), 0o600); err != nil {
		return "", err
	}
	return key, nil
}

func webUIHint() string {
	if plat.Name() == "openwrt" && !webEnabled() {
		return "LuCI → 服务 → TailCoop"
	}
	return fmt.Sprintf("http://<路由器 IP>:%d（访问密钥见 tailcoop status）", webReportedPort())
}

// webURL is what `tailcoop status` prints to root: LAN address + port + key. Bound to one
// address explicitly, that address is the one to name.
func webURL() string {
	w := webStatus()
	if w == nil || !w.Enabled {
		return ""
	}
	key, err := webKey()
	if err != nil {
		return ""
	}
	host := consoleHost(lanHosts(), physicalGateway().dev)
	if webListenExplicit() {
		host = webListen()
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]" // an IPv6 literal in a URL
	}
	return fmt.Sprintf("http://%s:%d/?key=%s", host, w.Port, key)
}

// webEntryAfterStart is the console line `tailcoop install` prints right after launching the
// daemon. The daemon may still be binding (on koolshare Merlin it first has to move off the
// default port), so wait up to the budget for the port it really got and name the address with
// its access key: without SSH this line is the only place a user can learn it.
func webEntryAfterStart(wait time.Duration) string {
	for deadline := time.Now().Add(wait); ; {
		if webActivePort() > 0 || webLastError() != "" || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if w := webStatus(); w != nil && w.Error != "" {
		return "启动失败：" + w.Error + "（命令行仍可用）"
	}
	if u := webURL(); u != "" {
		return u
	}
	return webUIHint()
}

type lanHost struct{ iface, ip string }

// consoleHost is the address a LAN browser reaches the console on: a private address that is
// neither loopback nor on the interface behind the default route (the WAN side, where the
// firewall drops new connections). Merlin puts a second loopback address (127.0.1.1) on lo
// and the WAN DHCP lease is private too, so "the first private address" named the wrong
// interface (measured on an RT-AX58U). A single-NIC box has only the default-route
// interface, so that one is the fallback, loopback the last resort.
func consoleHost(hosts []lanHost, wanDev string) string {
	onWan, loopback := "", ""
	for _, h := range hosts {
		ip4 := net.ParseIP(h.ip).To4()
		if ip4 == nil || ip4[0] == 127 {
			if loopback == "" {
				loopback = h.ip
			}
			continue
		}
		if h.iface != wanDev {
			return h.ip
		}
		if onWan == "" {
			onWan = h.ip
		}
	}
	if onWan != "" {
		return onWan
	}
	if loopback != "" {
		return loopback
	}
	return "路由器IP"
}

// lanHosts lists private IPv4 addresses of up interfaces other than the tunnel, with their
// interface names.
func lanHosts() []lanHost {
	var out []lanHost
	ifs, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, ifi := range ifs {
		if ifi.Name == ifaceName || ifi.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if ip4 := ipn.IP.To4(); ip4 != nil && isPrivateIP(ip4) {
				out = append(out, lanHost{iface: ifi.Name, ip: ip4.String()})
			}
		}
	}
	return out
}

func isPrivateIP(ip net.IP) bool {
	if ip.IsLoopback() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		return ip4[0] == 10 || (ip4[0] == 172 && ip4[1]&0xf0 == 16) || (ip4[0] == 192 && ip4[1] == 168) ||
			(ip4[0] == 169 && ip4[1] == 254)
	}
	return ip.IsLinkLocalUnicast() || (len(ip) > 0 && ip[0]&0xfe == 0xfc)
}

// startWebConsole serves the console in the background; failures are logged, never fatal.
func startWebConsole() {
	if !webEnabled() {
		return
	}
	ln, port, err := listenWeb(webPort(), !webPortPinned())
	if err != nil {
		// no console on this router: say so where `tailcoop status` looks, not only in the log
		_ = os.Remove(webBoundFile())
		_ = os.WriteFile(webErrorFile(), []byte(err.Error()+"\n"), 0o644)
		logf("web console: %v (no web UI on this router; use the CLI)", err)
		return
	}
	_ = os.Remove(webErrorFile())
	_ = os.WriteFile(webBoundFile(), []byte(strconv.Itoa(port)+"\n"), 0o644)
	if port != webPort() {
		logf("web console: port %d is taken by another service, listening on %d instead", webPort(), port)
	}
	if _, err := webKey(); err != nil {
		logf("web console: access key: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("/login", webLogin)
	mux.HandleFunc("/logout", webLogout)
	mux.HandleFunc("/api/rpc", webAPI)
	mux.HandleFunc("/", webIndex)
	srv := newWebServer(mux) // timeouts and header limit: hard_web_limit.go
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logf("web console: %v", err)
		}
	}()
	go func() {
		<-exitCh
		_ = os.Remove(webBoundFile())
		_ = srv.Close()
	}()
	logf("web console listening on %s:%d (LAN only, access key required)", webListen(), port)
}

// listenWeb binds the console port. A default port that is already taken moves to the next
// free one: koolshare's Merlin build runs its own cfg_server on 7788 (measured on an RT-AX58U
// after a real restart), which used to leave the console silently dead - the platform's only
// UI. A pinned port (TAILCOOP_WEB_PORT / <state>/web_port) binds as is or fails. The address
// is webListen (0.0.0.0 unless set: hard_web_net.go).
func listenWeb(want int, mayMove bool) (net.Listener, int, error) {
	tries := 1
	if mayMove {
		tries = webPortTries
	}
	for i := 0; i < tries; i++ {
		ln, err := net.Listen("tcp", listenHostPort(want+i))
		if err == nil {
			port := want + i
			if ta, ok := ln.Addr().(*net.TCPAddr); ok && ta.Port != 0 {
				port = ta.Port // the port really bound (want may be 0 in a test)
			}
			return ln, port, nil
		}
		if !mayMove || !errors.Is(err, syscall.EADDRINUSE) {
			return nil, 0, err
		}
	}
	return nil, 0, fmt.Errorf("listen %s:%d-%d: all ports in use", webListen(), want, want+tries-1)
}

func webAuthed(r *http.Request) bool {
	c, err := r.Cookie(webCookieName)
	if err != nil || c.Value == "" {
		return false
	}
	webSessions.Lock()
	defer webSessions.Unlock()
	exp, ok := webSessions.m[c.Value]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(webSessions.m, c.Value)
		return false
	}
	return true
}

func webCheckOrigin(r *http.Request) bool {
	if o := r.Header.Get("Origin"); o != "" {
		u, err := urlParse(o)
		if err != nil || !strings.EqualFold(u, r.Host) {
			return false
		}
	}
	return true
}

// urlParse returns the host:port of an Origin header value.
func urlParse(o string) (string, error) {
	rest, ok := strings.CutPrefix(o, "http://")
	if !ok {
		if rest, ok = strings.CutPrefix(o, "https://"); !ok {
			return "", errors.New("unsupported origin")
		}
	}
	host, _, _ := strings.Cut(rest, "/")
	return host, nil
}

func webSessionStart(w http.ResponseWriter) {
	raw := make([]byte, 24)
	_, _ = rand.Read(raw)
	id := hex.EncodeToString(raw)
	webSessions.Lock()
	now := time.Now()
	for k, exp := range webSessions.m {
		if now.After(exp) {
			delete(webSessions.m, k)
		}
	}
	webSessions.m[id] = now.Add(webSessionTTL)
	webSessions.Unlock()
	http.SetCookie(w, &http.Cookie{Name: webCookieName, Value: id, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: int(webSessionTTL / time.Second)})
}

func webKeyOK(key string) bool {
	want, err := webKey()
	if err != nil {
		return false
	}
	h1, h2 := sha256.Sum256([]byte(strings.TrimSpace(key))), sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(h1[:], h2[:]) == 1
}

// webSameOriginPost enforces the POST guards: custom header (not sendable by a cross-site
// form) and matching Origin when the browser sends one.
func webSameOriginPost(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	if r.Header.Get("X-Requested-With") != webHeaderRequest || !webCheckOrigin(r) {
		http.Error(w, "cross-origin request refused", http.StatusForbidden)
		return false
	}
	return true
}

func webIndex(w http.ResponseWriter, r *http.Request) {
	if !webAllowed(r) {
		http.Error(w, "LAN only", http.StatusForbidden)
		return
	}
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if k := r.URL.Query().Get("key"); k != "" {
		// The same rate limit as /login: this is the other place a key is checked.
		if !webLoginAllowed(r) {
			http.Error(w, "too many attempts", http.StatusTooManyRequests)
			return
		}
		if webKeyOK(k) {
			webSessionStart(w)
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'")
	if !webAuthed(r) {
		_, _ = w.Write([]byte(webLoginHTML))
		return
	}
	_, _ = w.Write([]byte(webConsoleHTML))
}

func webLogin(w http.ResponseWriter, r *http.Request) {
	if !webAllowed(r) || !webSameOriginPost(w, r) {
		return
	}
	// Per address and overall (token buckets, hard_web_limit.go) before the body is read and
	// the key compared: a flood of guesses must not cost the router a key check each.
	if !webLoginAllowed(r) {
		tooManyAttempts(w)
		return
	}
	var a struct {
		Key string `json:"key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&a); err != nil {
		webJSON(w, failOut(errors.New("请求格式错误")))
		return
	}
	if !webKeyOK(a.Key) {
		time.Sleep(500 * time.Millisecond) // throttle key guessing
		webJSON(w, failOut(errors.New("访问密钥不正确（SSH 登录路由器执行 tailcoop status 查看）")))
		return
	}
	webSessionStart(w)
	webJSON(w, map[string]any{"ok": true})
}

func webLogout(w http.ResponseWriter, r *http.Request) {
	if !webAllowed(r) || !webSameOriginPost(w, r) {
		return
	}
	if c, err := r.Cookie(webCookieName); err == nil {
		webSessions.Lock()
		delete(webSessions.m, c.Value)
		webSessions.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: webCookieName, Value: "", Path: "/", MaxAge: -1})
	webJSON(w, map[string]any{"ok": true})
}

// webAllow is the rpc command set the console may run (mirrors the rpcd ACL of the LuCI app).
var webAllow = map[string]bool{
	"status": true, "usage": true, "pay": true, "logs": true, "doctor": true, "regions": true, "version": true,
	"up": true, "down": true, "region": true,
	"login-email-request": true, "login-email-verify": true, "login-device-start": true, "login-device-poll": true,
	"login-activate": true, "logout": true, "redeem": true,
}

func webAPI(w http.ResponseWriter, r *http.Request) {
	if !webAllowed(r) || !webSameOriginPost(w, r) {
		return
	}
	if !webAuthed(r) {
		webJSON(w, map[string]any{"ok": false, "error": "unauthorized", "unauthorized": true})
		return
	}
	var req struct {
		Cmd  string          `json:"cmd"`
		Args json.RawMessage `json:"args"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		webJSON(w, failOut(errors.New("请求格式错误")))
		return
	}
	if !webAllow[req.Cmd] {
		webJSON(w, failOut(fmt.Errorf("rpc command %q not allowed", req.Cmd)))
		return
	}
	arg := ""
	if len(req.Args) > 0 && string(req.Args) != "null" {
		arg = string(req.Args)
	}
	webJSON(w, rpcDispatch(req.Cmd, arg))
}

func webJSON(w http.ResponseWriter, v any) {
	webJSONStatus(w, http.StatusOK, v)
}

// The pages are static strings built by us (all dynamic data is inserted by the page's own
// JS through textContent / esc()), so plain text/template is the right tool: html/template
// would escape the inline scripts.
var webPageShell = template.Must(template.New("shell").Parse(`<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>TailCoop · {{.Title}}</title>
<style>
:root{color-scheme:dark}
*{box-sizing:border-box}
body{margin:0;font:15px/1.5 -apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif;background:#111417;color:#e6e9ec}
header{display:flex;align-items:center;gap:12px;padding:12px 20px;border-bottom:1px solid #232a31;background:#161a1f}
header h1{font-size:17px;margin:0;flex:1}
.badge{padding:3px 10px;border-radius:12px;font-size:13px;background:#2a313a;color:#aab4c0}
.badge.on{background:#1d6f42;color:#eafff3}.badge.warn{background:#6b4a12;color:#fff1d6}
main{max-width:860px;margin:0 auto;padding:16px 20px 60px}
section{background:#171b20;border:1px solid #232a31;border-radius:10px;padding:14px 16px;margin:14px 0}
h2{font-size:15px;margin:0 0 10px;color:#c9d1d9}
.row{display:flex;flex-wrap:wrap;gap:8px;align-items:center;margin:6px 0}
.muted{color:#8b96a3;font-size:13px}
.mono{font-family:ui-monospace,Menlo,Consolas,monospace;font-size:13px}
button,select,input[type=text],input[type=password]{font:inherit;padding:7px 12px;border-radius:8px;border:1px solid #2b343d;background:#1d232a;color:#e6e9ec}
button{cursor:pointer}button:hover{border-color:#4a5764}button:disabled{opacity:.5;cursor:default}
button.primary{background:#1f6feb;border-color:#1f6feb}button.danger{background:#b62324;border-color:#b62324;color:#fff}
a.btn{display:inline-block;padding:7px 12px;border-radius:8px;background:#1f6feb;border:1px solid #1f6feb;color:#fff;text-decoration:none}
input[type=text],input[type=password]{width:100%;max-width:420px}
.notice{background:#3a2a0a;border:1px solid #6b4a12;color:#ffe7b3;padding:8px 12px;border-radius:8px;margin:8px 0}
.error{background:#3a1215;border:1px solid #7a2a2f;color:#ffd3d6;padding:8px 12px;border-radius:8px;margin:8px 0}
.ok{background:#0f2f1c;border:1px solid #1d6f42;color:#c9f7d9;padding:8px 12px;border-radius:8px;margin:8px 0}
.tabs{display:flex;gap:6px;margin:6px 0 10px}.tabs button{background:transparent;border-color:transparent;color:#8b96a3}
.tabs button.active{color:#e6e9ec;border-color:#2b343d;background:#1d232a}
table{width:100%;border-collapse:collapse;font-size:14px}td{padding:5px 6px;border-bottom:1px solid #212830;vertical-align:top}
td:first-child{color:#8b96a3;white-space:nowrap}
pre{background:#0d1013;border:1px solid #212830;border-radius:8px;padding:10px;max-height:300px;overflow:auto;font-size:12px;white-space:pre-wrap}
label.chk{display:flex;gap:8px;align-items:flex-start;font-size:13px;color:#aab4c0;margin:8px 0}
label.chk input{margin-top:3px}
.spin{display:inline-block;width:14px;height:14px;border:2px solid #4a5764;border-top-color:transparent;border-radius:50%;animation:sp 1s linear infinite;vertical-align:-2px;margin-right:6px}
@keyframes sp{to{transform:rotate(360deg)}}
hr{border:0;border-top:1px solid #232a31;margin:10px 0}
</style>
</head>
<body>
<header><h1>TailCoop VPN</h1><span id="hdr" class="badge">{{.Badge}}</span></header>
<script>
'use strict';
function esc(s){return String(s==null?'':s).replace(/[&<>"']/g,function(c){return{'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c];});}
// safeURL: a link is opened only for an http(s) URL (or a protocol-relative one) the service sent;
// anything else - javascript:, data:, a value with control characters or whitespace, one with a
// user:password@ host - is shown as text. rpc.go's safeURL strips such values before they leave
// the daemon; this is the same rule on the page, so a stale page or another source cannot undo it.
function safeURL(u){if(typeof u!=='string'||!u||/[\x00-\x20\x7f]/.test(u))return '';if(!/^(https?:\/\/|\/\/)[^\s\/?#]+/i.test(u))return '';if(/^(?:https?:)?\/\/[^\/?#]*@/i.test(u))return '';return u;}
function link(u,text,cls){var s=safeURL(u);return s?'<a'+(cls?' class="'+cls+'"':'')+' href="'+esc(s)+'" target="_blank" rel="noopener noreferrer">'+esc(text||s)+'</a>':esc(text||u);}
function fmtBytes(n){n=Number(n)||0;var u=['B','KB','MB','GB','TB'];var i=0;while(n>=1024&&i<u.length-1){n/=1024;i++;}return(n>=100||i===0?Math.round(n):n.toFixed(1))+' '+u[i];}
function fmtAgo(s){if(s==null||s<0)return'—';if(s<60)return s+' 秒前';if(s<3600)return Math.floor(s/60)+' 分钟前';return Math.floor(s/3600)+' 小时前';}
async function api(cmd,args){
	var r=await fetch('/api/rpc',{method:'POST',headers:{'Content-Type':'application/json','X-Requested-With':'TailCoop'},body:JSON.stringify({cmd:cmd,args:args||{}})});
	var j=await r.json();
	if(j&&j.unauthorized){location.reload();throw new Error('未授权');}
	if(!j||j.ok===false)throw new Error((j&&j.error)||'请求失败');
	return j;
}
function el(id){return document.getElementById(id);}
function msg(box,cls,text){var d=document.createElement('div');d.className=cls;d.textContent=text;box.appendChild(d);
	// feedback for something the user just clicked must not land outside the viewport (the page is
	// longer than a phone / laptop screen: plan box in the middle, messages at the top)
	try{var r=d.getBoundingClientRect();if(r.top>=window.innerHeight||r.bottom<=0)d.scrollIntoView({block:'nearest'});}catch(e){}
	setTimeout(function(){d.remove();},cls==='ok'?6000:12000);}
function busy(btn,fn){return function(ev){var old=btn.textContent;btn.disabled=true;btn.textContent='处理中…';fn(ev).catch(function(e){msg(el('msgs')||el('main'),'error',e.message||String(e));}).finally(function(){btn.disabled=false;btn.textContent=old;});};}
</script>
{{.Body}}
</body>
</html>
`))

var webLoginHTML, webConsoleHTML string

func init() {
	webLoginHTML = renderWebPage("访问密钥", "路由器", `
<main>
<section>
<h2>需要访问密钥</h2>
<p class="muted">这个页面以路由器 root 权限控制 TailCoop 隧道。请输入本机的访问密钥：<br>
SSH 登录路由器，执行 <span class="mono">tailcoop status</span>，复制 Web 界面地址里的 <span class="mono">key=…</span> 部分。</p>
<div class="row"><input type="password" id="key" placeholder="访问密钥" autocomplete="off"></div>
<div class="row"><button class="primary" id="go">进入</button></div>
<div id="msgs"></div>
</section>
</main>
<script>
el('go').onclick=busy(el('go'),async function(){
	var j=await fetch('/login',{method:'POST',headers:{'Content-Type':'application/json','X-Requested-With':'TailCoop'},body:JSON.stringify({key:el('key').value.trim()})});
	var d=await j.json();if(!d.ok)throw new Error(d.error);location.href='/';
});
el('key').addEventListener('keydown',function(e){if(e.key==='Enter')el('go').click();});
el('key').focus();
</script>`)

	webConsoleHTML = renderWebPage("路由器控制台", "…", `
<main id="main">
<div id="msgs"></div>
<div id="content">加载中…</div>
</main>
<script>
var S=null,timer=null,shape='',auxAt=0,devCode='';
var T={state:{connected:['on','已连接'],connecting:['warn','连接中'],stopped:['','未连接']}};
// poll(0) stops: nothing is left to wait for (not logged in, or logged in and idle). It used to
// mean "refresh again at once", which rebuilt the page in a tight loop - inputs were replaced
// between keystrokes, clicks never landed on one element, and every round also refetched usage
// and diagnostics (measured: ~140 status requests in one second).
function poll(ms){clearTimeout(timer);timer=ms?setTimeout(refresh,ms):null;}
// shape is everything in the status that decides which page has to be on screen. The live
// numbers (handshake age, counters, endpoint) are not part of it: they are written into the
// page that is already there, so a refresh never replaces a form the user is typing in.
function shapeOf(){return JSON.stringify([!!S.loggedIn,S.enabled,S.daemonUp,S.label,S.deviceId,S.deviceName,S.regions,S.legal]);}
async function refresh(){try{S=await api('status');}catch(e){el('content').textContent='状态读取失败：'+e.message;shape='';poll(5000);return;}
	el('hdr').textContent=S.loggedIn?(S.tunnel&&S.tunnel.state==='connected'?'已连接':'已登录 · 未连接'):'未登录';
	// The login card only changes through its own buttons. A refresh that finds it already on
	// screen (coming back to this tab after following the device-code link, say) leaves it alone,
	// with its tab, the typed input and the device code as they are.
	if(!S.loggedIn){if(shapeOf()===shape&&el('send'))return;shape=shapeOf();renderLogin();return;}
	var t=S.tunnel||{};
	if(shapeOf()===shape&&el('up')){el('st').innerHTML=badge(t);drawDetail(t);drawPlan();}
	else{shape=shapeOf();renderHome();auxAt=0;}
	// usage and diagnostics follow the tunnel at a slower rate than the status line
	if(Date.now()-auxAt>30000){auxAt=Date.now();loadUsage();diagnose();}
	poll(t.state==='connecting'?3000:(S.enabled?10000:0));}
function badge(t){var m=T.state[t.state]||['','未知'];return '<span class="badge '+m[0]+'">'+esc(m[1])+(t.regionLabel||t.region?' · '+esc(t.regionLabel||t.region):'')+'</span>';}
function renderLogin(){
	// The panel wrappers carry the tab names (email / device / token); the inputs inside must not
	// reuse them: getElementById returns the wrapper first and the form would read no value.
	el('content').innerHTML=
	'<section><h2>登录 TailCoop 账号</h2>'+
	'<div class="tabs"><button data-t="email" class="active">邮箱验证码</button><button data-t="device">账号设备码</button><button data-t="token">令牌激活</button></div>'+
	'<div id="email"><div class="row"><input type="text" id="email_in" placeholder="邮箱地址"></div><div class="row"><input type="text" id="code" placeholder="邮件中的验证码" style="max-width:200px"> <button class="primary" id="send">发送验证码</button> <button id="verify" disabled>登录</button></div></div>'+
	'<div id="device" style="display:none"><p class="muted">在已登录 TailCoop 的设备上打开下面的链接并确认本设备：</p><div class="row"><button class="primary" id="dstart">获取设备码</button></div><div id="dinfo"></div></div>'+
	'<div id="token" style="display:none"><div class="row"><input type="text" id="tok" placeholder="账号令牌（g_…）"></div><div class="row"><input type="text" id="order" placeholder="订单号（可选）"></div><div class="row"><button class="primary" id="act">激活</button></div></div>'+
	'<label class="chk"><input type="checkbox" id="terms"> 我已阅读并同意 '+
	(S.legal||[]).map(function(l){return link(l.url,l.label);}).join('、')+
	'</label><p class="muted">已有激活码？先登录，再在「套餐」里兑换。</p></section>';
	el('content').querySelectorAll('.tabs button').forEach(function(b){b.onclick=function(){el('content').querySelectorAll('.tabs button').forEach(function(x){x.classList.remove('active');});b.classList.add('active');
		['email','device','token'].forEach(function(id){el(id).style.display=id===b.dataset.t?'':'none';});};});
	function terms(){return el('terms').checked;}
	var sentTo='';
	el('send').onclick=busy(el('send'),async function(){if(!terms())throw new Error('请先勾选同意服务条款');var r=await api('login-email-request',{email:el('email_in').value.trim(),acceptTerms:true});sentTo=el('email_in').value.trim();el('verify').disabled=false;msg(el('msgs'),'ok','验证码已发送，'+r.expiresIn+' 秒内有效');});
	el('verify').onclick=busy(el('verify'),async function(){if(!terms())throw new Error('请先勾选同意服务条款');await api('login-email-verify',{email:sentTo||el('email_in').value.trim(),code:el('code').value.trim(),acceptTerms:true});refresh();});
	el('dstart').onclick=busy(el('dstart'),async function(){if(!terms())throw new Error('请先勾选同意服务条款');var r=await api('login-device-start',{acceptTerms:true});devCode=r.deviceCode;
		el('dinfo').innerHTML='<div class="row">'+link(r.verificationUrl,'','mono')+'</div><div class="row">用户码：<b class="mono">'+esc(r.userCode)+'</b> <span id="dstate" class="muted">等待确认…</span></div>';
		var deadline=Date.now()+r.expiresIn*1000;
		// why the wait ended, said next to the user code; only for the code still on screen
		function dstate(text){if(devCode!==r.deviceCode||!el('dstate'))return;el('dstate').className='badge warn';el('dstate').textContent=text;}
		(async function loop(){while(Date.now()<deadline){await new Promise(function(res){setTimeout(res,(r.interval||5)*1000);});if(devCode!==r.deviceCode||!el('dstart'))return;var p;try{p=await api('login-device-poll',{deviceCode:r.deviceCode,acceptTerms:true});}catch(e){dstate((e&&e.message)||'设备码登录已中断，请重新获取');return;}if(!p.pending){refresh();return;}}
		dstate('设备码已过期，请重新获取');})();});
	el('act').onclick=busy(el('act'),async function(){if(!terms())throw new Error('请先勾选同意服务条款');await api('login-activate',{token:el('tok').value.trim(),order:el('order').value.trim(),acceptTerms:true});refresh();});
}
function renderHome(){
	var t=S.tunnel||{},daemon=S.daemonUp;
	var html='<section><h2>连接</h2><div class="row" id="st">'+badge(t)+'</div>'+
	'<div id="detail" class="muted"></div>'+
	'<div class="row"><select id="region"></select><button id="switch">切换出口</button><button id="up" class="primary">连接</button><button id="down" class="danger">断开</button></div>'+
	'<div class="muted">开机自连：'+(S.enabled?'开':'关')+' · 守护进程：'+(daemon?'运行中':'<span class="mono">'+esc(S.platform)+'</span> 不可达')+'</div></section>'+
	'<section><h2>流量</h2><div class="row"><button id="usage">刷新</button></div><div id="ubody" class="muted">—</div></section>'+
	'<section><h2>套餐</h2><div class="row" id="plannow"></div><div id="plans" class="muted">正在读取套餐…</div><div class="row" id="buyrow"></div>'+
	'<div class="row"><input type="text" id="rcode" placeholder="激活码（Telegram 购买后收到）"> <button id="redeem">兑换</button> <button id="pay">购买步骤</button></div>'+
	'<div id="pguide" class="muted"></div></section>'+
	'<section><h2>账号</h2><table><tr><td>账号</td><td>'+esc(S.label||S.deviceId||'—')+'</td></tr><tr><td>设备</td><td>'+esc(S.deviceName||'')+' <span class="muted mono">'+esc(S.deviceId||'')+'</span></td></tr></table><div class="row"><button id="logout" class="danger">退出登录</button></div></section>'+
	'<section><h2>诊断</h2><div class="row"><button id="doctor">重新检查</button></div><div id="dtable"></div><h2 style="margin-top:14px">最近日志</h2><pre id="logs">—</pre></section>';
	el('content').innerHTML=html;
	drawDetail(t);
	(function(){var sel=el('region');(S.regions||[]).forEach(function(r){var o=document.createElement('option');o.value=r.code;o.textContent=r.label+' ('+r.code+')'+(r.current?' · 当前':'');if(r.current)o.selected=true;sel.appendChild(o);});
	sel.onchange=function(){};el('switch').onclick=busy(el('switch'),async function(){await api('region',{code:sel.value});S=await api('status');refresh();});})();
	el('up').onclick=busy(el('up'),async function(){await api('up',{});poll(500);});
	el('down').onclick=busy(el('down'),async function(){await api('down',{});poll(500);});
	el('usage').onclick=busy(el('usage'),loadUsage);
	drawPlan();loadPlans();
	el('redeem').onclick=busy(el('redeem'),async function(){var r=await api('redeem',{code:el('rcode').value.trim()});msg(el('msgs'),'ok','兑换成功：'+planName(r.planId)+'（'+r.durationDays+' 天）'+(r.warn?'。'+r.warn:''));el('rcode').value='';refresh();});
	el('pay').onclick=busy(el('pay'),async function(){var p=await api('pay',{});el('pguide').innerHTML=(p.guide||'').split('\n').map(esc).join('<br>');});
	el('logout').onclick=busy(el('logout'),async function(){await api('logout',{});refresh();});
	el('doctor').onclick=busy(el('doctor'),diagnose);
}
function drawDetail(t){
	if(!t||!t.state||t.state==='stopped'){el('detail').textContent=t&&t.lastError?'最近错误：'+t.lastError:'';return;}
	el('detail').innerHTML='握手 '+fmtAgo(t.handshakeAgeSec)+' · ↓'+fmtBytes(t.rxBytes)+' ↑'+fmtBytes(t.txBytes)+(t.candidate?' · 端点 <span class="mono">'+esc(t.candidate)+'</span>':'')+' · 混淆：'+(t.obfs?'开':'关')+(t.since?' · 自 '+esc(t.since):'')+(t.lastError?'<div class="muted">最近错误：'+esc(t.lastError)+'</div>':'');
}
// ---- plan / purchase portal ----
// PLAN maps planId to its display name once the catalogue has been read.
var PLAN={};
function planName(id){return PLAN[id]||(id==='free'?'免费档':id||'—');}
	function drawPlan(){
	if(!el('plannow'))return;
	// No plan on record (state written before this version) is the free tier in practice.
	var id=S.planId||'free',until=(S.planUntil||'').slice(0,10),free=id==='free';
	el('plannow').innerHTML='当前套餐：<b>'+esc(planName(id))+'</b>'+(free?' <span class="muted">流量额度较小，购买或兑换激活码后升级</span>':(until?' <span class="muted">· 有效至 '+esc(until)+'</span>':''));
	}
function payMethods(t){var n={alipay:'支付宝',wechat:'微信支付',paypal:'PayPal',usdt:'USDT-TRC20',usdt_eth:'USDT-ERC20'};
	var l=((t&&t.methods)||[]).map(function(m){return n[m]||m;});return l.length?'<span class="muted">支付方式：'+esc(l.join(' / '))+'</span>':'';}
// The catalogue and the purchase link come from the account backend. When they cannot be
// read the redeem box keeps working and the list says why it is missing.
async function loadPlans(){
	try{var p=await api('pay',{});var h='';
		(p.plans||[]).forEach(function(pl){PLAN[pl.planId]=pl.name;h+='<div class="row"><span style="flex:1"><b>'+esc(pl.name)+'</b> <span class="muted">'+esc(pl.quota)+' / '+esc(pl.period)+'</span></span><b>'+esc(pl.price)+'</b></div>';});
		if(!el('plans'))return;
		el('plans').innerHTML=h||'<div class="muted">'+esc(p.plansError||'暂无可购买的套餐')+'</div>';
		var buy=safeURL(p.buyUrl);
		el('buyrow').innerHTML=buy?link(buy,'去 Telegram 购买','btn')+' '+payMethods(p.telegram):'<span class="muted">购买入口暂未开放，请使用激活码。</span>';
		drawPlan();
	}catch(e){if(el('plans'))el('plans').innerHTML='<span class="muted">套餐读取失败：'+esc(e.message)+'</span>';}
}
async function loadUsage(){try{var u=await api('usage',{days:7});
	var h='<div>'+esc(u.line||'')+'</div>'+(u.devices&&u.devices.length?'<table style="max-width:520px">'+u.devices.map(function(d){return '<tr><td>'+esc(d.name)+'</td><td>↓'+fmtBytes(d.rxBytes)+' ↑'+fmtBytes(d.txBytes)+'</td></tr>';}).join('')+'</table>':'');
	el('ubody').innerHTML=h;}catch(e){el('ubody').innerHTML='<span class="muted">用量拉取失败：'+esc(e.message)+'</span>';}}
async function diagnose(){var d=await api('doctor',{}).catch(function(e){return {checks:[{name:'自检',ok:false,detail:e.message}]};});
	el('dtable').innerHTML='<table>'+(d.checks||[]).map(function(c){return '<tr><td>'+(c.ok?'<span class="badge on">正常</span>':'<span class="badge warn">异常</span>')+'</td><td>'+esc(c.name)+'</td><td>'+esc(c.detail)+'</td></tr>';}).join('')+'</table>';
	var l=await api('logs',{lines:50}).catch(function(){return {lines:[]};});
	el('logs').textContent=(l.lines||[]).join('\n')||'（暂无日志）';}
// A page that has stopped polling catches up when the user comes back to it (logged in from the
// plugin page or the CLI in another window, tunnel started elsewhere).
document.addEventListener('visibilitychange',function(){if(!document.hidden&&!timer)refresh();});
refresh();
</script>`)
}

func renderWebPage(title, badge, body string) string {
	var sb strings.Builder
	if err := webPageShell.Execute(&sb, map[string]string{"Title": title, "Badge": badge, "Body": body}); err != nil {
		return "<!DOCTYPE html><title>TailCoop</title><p>template error</p>"
	}
	return sb.String()
}
