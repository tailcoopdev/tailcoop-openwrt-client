// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// tailcoop tunneld — the privileged tunnel daemon for routers. On OpenWrt it is a procd
// service (/etc/init.d/tailcoop); on ASUSWrt-Merlin / DD-WRT it is started from a /jffs
// script (see `tailcoop install`). It is the single owner of the TUN: it loads device state
// (state.json) + private key (wg.key), fetches /vpn/wg/config itself,
// brings wireguard-go + wgbind up on tailcoop0 and manages routes/DNS/NAT. That way it
// can also reconnect unattended at boot (state.enabled) without a user session.
//
// Control: one JSON line per connection on /var/run/tailcoop/tunneld.sock (root 0600):
//
//	{"op":"up","region":"us"} | {"op":"down"} | {"op":"status"} | {"op":"ping"}
//	→ {"ok":true,"status":{...}} | {"ok":false,"error":"..."}
//
// ping is the liveness probe (`tailcoop cleanup`, procd's stop hook): it is answered before the
// daemon lock, which a connect attempt holds for as long as its fetches take.
//
// Protocol ops differ from clients/common/tunnelctl (the daemon owns the config fetch),
// but the status payload is tunnelctl.Status so every client shows the same fields.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/syslog"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/tailscale/wireguard-go/conn"
	"github.com/tailscale/wireguard-go/device"
	"github.com/tailscale/wireguard-go/tun"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common/tunnelctl"
	"github.com/tailcoopdev/tailcoop-openwrt-client/common/wgbind"
	"github.com/tailcoopdev/tailcoop-openwrt-client/common/wgconfig"
)

const version = "0.1.3"

// ctl ops (see package comment).
const (
	opUp     = "up"
	opDown   = "down"
	opStatus = "status"
	opPing   = "ping" // liveness only: answered without the daemon lock
	// opEvents is the daemon's recent happenings, in the language the request names (bilingual.go).
	opEvents = "events"
)

type ctlReq struct {
	Op     string `json:"op"`
	Region string `json:"region,omitempty"`
	// Lang names the language the caller answers in: "en" asks for English - the texts of an
	// error, of lastError and of the events - anything else, and nothing, keeps Chinese. A rpc
	// process sends the LuCI page's language; the CLI and the built-in web console send none.
	Lang string `json:"lang,omitempty"`
}

type ctlResp struct {
	OK       bool              `json:"ok"`
	Error    string            `json:"error,omitempty"`
	Platform string            `json:"platform,omitempty"` // the daemon's detected router platform
	Status   *tunnelctl.Status `json:"status,omitempty"`
	Events   []eventOut        `json:"events,omitempty"` // op=events
	// RegionCode is the code of the running tunnel's exit, for a caller that words the exit's
	// name itself: the daemon reports the service's Chinese label (tunnelctl.Status.Region).
	RegionCode string `json:"regionCode,omitempty"`
}

// ctlLang is the language a rpc process asks the daemon for: English on an English page,
// nothing (Chinese) otherwise. The CLI and the built-in web console never set English.
func ctlLang() string {
	if uiLangIsEnglish() {
		return "en"
	}
	return ""
}

func logf(format string, a ...any) { log.Printf(format, a...) }

func initLogger() {
	log.SetFlags(log.LstdFlags)
	log.SetPrefix("tailcoop: ")
	var w io.Writer = os.Stderr
	if sw, err := syslog.New(syslog.LOG_INFO|syslog.LOG_DAEMON, "tailcoop"); err == nil {
		w = io.MultiWriter(w, sw)
	}
	// Always keep a file copy too: Merlin/DD-WRT have no logread, and syslogd may be off.
	if fw := openDaemonLogFile(); fw != nil {
		w = io.MultiWriter(w, fw)
	}
	log.SetOutput(w)
}

type tunnel struct {
	dev      *device.Device
	bind     *wgbind.Bind
	cfg      *wgconfig.Config
	routeIPs []string
	gw       gw // physical gateway recorded before the split routes existed (re-apply needs it)
	since    string
}

var (
	mu        sync.Mutex
	cur       *tunnel
	lastErr   string // the failure that keeps the tunnel down, in Chinese: the log's and the CLI's language
	lastErrEn string // the same failure in English, for a control request that asks for it (bilingual.go)
)

// setLastErr records why the tunnel is not up, in both languages (the caller holds mu).
func setLastErr(err error) {
	lastErr, lastErrEn = err.Error(), englishOf(err)
}

// clearLastErr forgets the failure: the user asked for a new attempt, or the tunnel is up.
func clearLastErr() {
	lastErr, lastErrEn = "", ""
}

// maintaining guards against more than one maintainLoop (CAS on start, reset on exit);
// wake makes the loop run immediately instead of waiting for the next retry tick.
var maintaining atomic.Bool

var wake = make(chan struct{}, 1)

func wakeMaintain() {
	select {
	case wake <- struct{}{}:
	default:
	}
}

func startMaintainLoop() {
	if maintaining.CompareAndSwap(false, true) {
		go maintainLoop()
		return
	}
	wakeMaintain()
}

func runDaemon() error {
	initLogger()
	ln, err := daemonStart()
	if err != nil {
		return err
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				select {
				case <-exitCh:
					return
				default:
					time.Sleep(200 * time.Millisecond)
				}
				continue
			}
			go handleCtl(c)
		}
	}()
	// The loop has work when the state wants a tunnel — and when the state file cannot be read:
	// that error has to reach lastErr (the UI), and the loop has to still be there when the next
	// sign-in rewrites the file (see maintainLoop).
	if s, err := loadState(); (err == nil && s.Enabled) || (err != nil && !errors.Is(err, errNoState)) {
		startMaintainLoop()
	}
	startWebConsole()

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	<-sigs
	close(exitCh)
	mu.Lock()
	stopTunnel("shutdown")
	mu.Unlock()
	_ = ln.Close()
	_ = os.Remove(socketPath())
	return nil
}

// daemonStart does what must happen before anything else in the daemon: the memory ceiling, the
// single-instance lock, the DNS restore and the control socket. It returns the listener.
func daemonStart() (net.Listener, error) {
	applyMemoryLimits()
	// Before the socket: a second daemon must not unlink the first one's socket and take over.
	if err := acquireInstanceLock(lockPath()); err != nil {
		return nil, err
	}
	// A crash, an OOM kill or a reboot while connected leaves the DNS override behind, and with
	// it the whole box resolves through a tunnel that no longer exists: the API host included,
	// so the retry loop's own lookups failed and nothing ever removed the override (R3P,
	// 2026-12). The tunnel cannot be up at this point, so restore whatever the saved state
	// says; the platform's restore is a no-op when nothing is left, and the loop re-applies the
	// override when the tunnel comes back.
	plat.DNSRestore()
	if err := os.MkdirAll(filepath.Dir(socketPath()), 0o755); err != nil {
		return nil, err
	}
	_ = os.Remove(socketPath())
	ln, err := net.Listen("unix", socketPath())
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", socketPath(), err)
	}
	_ = os.Chmod(socketPath(), 0o600)
	logf("tunneld %s listening on %s (tun %s)", version, socketPath(), ifaceName)
	// Nothing is served yet, so no other goroutine can hold mu: the lock is for the race detector.
	mu.Lock()
	happening("守护进程已启动（版本 %s）", "Daemon started (version %s)", version)
	mu.Unlock()
	return ln, nil
}

var exitCh = make(chan struct{})

// maintainLoop keeps a tunnel that should be up, up: retries while enabled and down (boot
// before WAN, server unreachable), restarts when a tunnel never completes a handshake (stale
// config/endpoint, clock moved backwards). Exits when disabled and down. The retry gap
// stretches while the same failure repeats (retryBackoff); a state file it cannot read only
// slows the loop down, since the next sign-in rewrites the file and the loop has to still be
// there to notice. It used to return for good on a corrupt file, and the box never
// auto-connected again until the daemon was restarted.
const (
	retryInterval    = 20 * time.Second
	staleAfterSec    = 180 // seconds since last handshake → considered stale
	neverHandshakeIn = 120 * time.Second
)

func maintainLoop() {
	defer maintaining.Store(false)
	var (
		backoff  retryBackoff
		stateErr string // the last state-file error, logged once per distinct message
	)
	for {
		wait := backoff.next(time.Now())
		mu.Lock()
		s, err := loadState()
		switch {
		case errors.Is(err, errNoState):
			// Logged out: nothing to keep up.
			if cur == nil {
				mu.Unlock()
				return
			}
			mu.Unlock()
		case err != nil:
			// Corrupt (and no usable copy): show it, do not give up.
			if stateErr != err.Error() {
				logf("maintain: %v（%s）", err, tr("稍后重试；重新登录即可修复，无需重启守护进程", "retrying later; sign in again to repair, no daemon restart needed"))
				happening("保存的登录信息读不出来（%v），稍后重试；重新登录即可修复，无需重启守护进程", "The saved sign-in cannot be read (%v); retrying later - sign in again to repair, no daemon restart needed", err)
				stateErr = err.Error()
			}
			setLastErr(err)
			wait = stateRetryInterval
			mu.Unlock()
		case !s.Enabled:
			if cur == nil {
				mu.Unlock()
				return
			}
			mu.Unlock()
		case cur == nil:
			if backoff.due(time.Now()) {
				if backoff.failures == 0 {
					logf("maintain: tunnel should be up, starting (region=%q)", s.PreferredRegion)
					if s.PreferredRegion == "" {
						happeningTexts("隧道应当在线，正在启动（默认出口）", "The tunnel should be up, starting it (the default exit)")
					} else {
						happening("隧道应当在线，正在启动（出口 %s）", "The tunnel should be up, starting it (exit %s)", s.PreferredRegion)
					}
				}
				if err := startTunnel(s); err != nil {
					if exiting() {
						mu.Unlock()
						return
					}
					setLastErr(err)
					wait = backoff.failed(err, time.Now())
					logf("start: %v（%s %s）", err, tr("下次重试", "next attempt in"), wait)
					happening("启动失败：%v（%s 后重试）", "Start failed: %v (next attempt in %s)", err, wait)
				} else {
					backoff.reset()
				}
			}
			mu.Unlock()
		default:
			st := statusLocked()
			// Firewall restarts flush iptables, WAN events regenerate dnsmasq's resolver file:
			// keep the platform's integration in effect while connected (on OpenWrt the DNS include
			// is re-applied only when it was dropped: one file read per tick).
			plat.Reassert(cur.cfg.Interface.DNS)
			// Something on the router may take the TUN's address or split routes away while the
			// tunnel itself stays up (netifd taking the device over, a network reload): a
			// "connected" tunnel that forwards nothing is worse than a visible re-apply.
			if !dataPlaneIntact(cur.cfg) {
				logf("%s lost its address or split routes, re-applying", ifaceName)
				happening("%s 的地址或分流路由被拿走了，重新应用", "%s lost its address or the split routes; applying them again", ifaceName)
				if err := configureNetwork(cur.cfg, cur.gw); err != nil {
					logf("re-apply network: %v", err)
					happening("重新应用网络设置失败：%v", "Applying the network settings again failed: %v", err)
				}
			}
			if st.State == "connected" {
				backoff.reset()
			} else {
				// since is the tunnel's start; a since in the future (clock moved backwards) is
				// overdue too, see handshakeOverdue.
				since, _ := time.Parse(time.RFC3339, st.Since)
				if elapsed, overdue := handshakeOverdue(since, time.Now(), neverHandshakeIn); overdue && backoff.due(time.Now()) {
					zhHint, enHint := handshakeHint(elapsed, time.Now())
					logf("no handshake %s after start, restarting with fresh config%s", elapsed.Round(time.Second), noHandshakeHint(elapsed, time.Now()))
					happening("启动 %s 后仍未握手，用新配置重启%s", "No handshake %s after the start, restarting with a fresh config%s", elapsed.Round(time.Second), sided{zh: zhHint, en: enHint})
					if err := startTunnel(s); err != nil {
						if exiting() {
							mu.Unlock()
							return
						}
						setLastErr(err)
						wait = backoff.failed(err, time.Now())
						logf("restart: %v（%s %s）", err, tr("下次重试", "next attempt in"), wait)
						happening("重启失败：%v（%s 后重试）", "Restart failed: %v (next attempt in %s)", err, wait)
					} else {
						backoff.reset()
					}
				}
			}
			mu.Unlock()
		}
		select {
		case <-exitCh:
			return
		case <-wake:
			backoff.reset() // the user did something: back to the normal rhythm at once
		case <-time.After(wait):
		}
	}
}

func handleCtl(c net.Conn) {
	defer c.Close()
	var req ctlReq
	if err := json.NewDecoder(bufio.NewReader(c)).Decode(&req); err != nil {
		writeCtl(c, ctlResp{Error: "bad request: " + err.Error()}, false, "")
		return
	}
	// Liveness is answered before the daemon lock, on purpose: a connect attempt holds that
	// lock for as long as its fetches take (20 s each), and `tailcoop cleanup` waiting for a
	// `status` behind it took a live daemon for a dead one and tore down the tunnel it was
	// building. Anything else needs the lock: it reads or changes the tunnel.
	if req.Op == opPing {
		writeCtl(c, ctlResp{OK: true}, false, "")
		return
	}
	mu.Lock()
	defer mu.Unlock()
	// The texts of this answer follow the language the request named (ctlReq.Lang).
	en := isEnglishLang(req.Lang)
	reply := func(r ctlResp) {
		r.RegionCode = regionCodeLocked()
		writeCtl(c, r, en, lastErrEn)
	}
	switch req.Op {
	case opUp:
		if err := daemonUpLocked(req.Region); err != nil {
			logf("up: %v", err)
			happening("连接失败：%v", "Connect failed: %v", err)
			reply(ctlResp{Error: errText(err, en), Status: statusLocked()})
			return
		}
		reply(ctlResp{OK: true, Status: statusLocked()})
	case opDown:
		if err := daemonDownLocked(); err != nil {
			reply(ctlResp{Error: errText(err, en)})
			return
		}
		reply(ctlResp{OK: true, Status: statusLocked()})
	case opStatus:
		reply(ctlResp{OK: true, Status: statusLocked()})
	case opEvents:
		reply(ctlResp{OK: true, Events: recentEvents(en)})
	default:
		reply(ctlResp{Error: "unknown op"})
	}
}

// writeCtl sends one answer. To a request that asks for English it carries the English texts:
// lastError in the status on top of what the caller worded that way (bilingual.go). The caller
// holds mu, as everything that reads the tunnel does.
func writeCtl(c net.Conn, r ctlResp, english bool, lastErrEn string) {
	r.Platform = plat.Name()
	if english && r.Status != nil && lastErrEn != "" {
		r.Status.LastError = lastErrEn
	}
	b, _ := json.Marshal(r)
	_, _ = c.Write(append(b, '\n'))
}

// regionCodeLocked is the code of the running tunnel's exit, "" when there is none (the
// caller holds mu).
func regionCodeLocked() string {
	if cur != nil {
		return cur.cfg.RegionCode
	}
	return ""
}

// errText is a failure's text for a control answer: the English one when the request asks for it.
func errText(err error, english bool) string {
	if english {
		return englishOf(err)
	}
	return err.Error()
}

// upPlan is what an `up` request means for the tunnel that is running.
type upPlan struct {
	idle      bool // same region (or none asked for) and connected: nothing to do
	switching bool // a tunnel is up on another region: drop it so the loop rebuilds
}

// planUp compares the requested region with the tunnel that is RUNNING, never with the saved
// preference: both callers (cliExit, rpc region) record the new preference before asking the
// daemon, so on a real switch the state already holds the new region. Compared with the state,
// every switch looked like "same region, connected" and returned without touching the tunnel
// (real device against production, 2026-12-11: "已切换到 fra 并重连", traffic still on usw).
func planUp(haveTunnel, enabled, connected bool, running, region string) upPlan {
	if haveTunnel && (region == "" || region == running) && enabled && connected {
		return upPlan{idle: true}
	}
	return upPlan{switching: haveTunnel && region != "" && region != running}
}

// preferredRegionAfterUp: an `up` without a region keeps the region the user picked. Connect and
// disconnect in the page send none, and used to drop the preference back to the default.
func preferredRegionAfterUp(current, region string) string {
	if region != "" {
		return region
	}
	return current
}

// daemonUpLocked records the intent (enabled + region) and hands the actual start to
// maintainLoop (woken immediately), so the control call returns fast — LuCI's ubus
// calls time out after 20s and a fetch against an unreachable server must not block them.
func daemonUpLocked(region string) error {
	s, err := loadState()
	if err != nil {
		return err
	}
	running := ""
	if cur != nil {
		running = cur.cfg.RegionCode
	}
	plan := planUp(cur != nil, s.Enabled, statusLocked().State == "connected", running, region)
	if plan.idle {
		return nil
	}
	if region != "" && !s.regionAllowed(region) {
		return biErrf("区域 %q 不在服务端下发的出口列表中", "region %q is not in the exit list the service sent", region)
	}
	if plan.switching {
		// The tunnel has to go before the new config is fetched; it cannot be the other way
		// round. Handling the request, the server removes this device's peer from the OLD exit
		// (server/wg.go ConfigFor), which is the path the response would take: asking for fra
		// through the tunnel on us hung until the 20 s timeout while the server was done in 1 s
		// (real device against production, 2026-12-11). startTunnel then waits for the resolver
		// that this teardown restarts.
		stopTunnel("region switch")
	}
	s.PreferredRegion = preferredRegionAfterUp(s.PreferredRegion, region)
	s.Enabled = true
	if err := saveState(s); err != nil {
		return err
	}
	clearLastErr()
	startMaintainLoop()
	wakeMaintain()
	return nil
}

func daemonDownLocked() error {
	stopTunnel("user stop")
	clearLastErr()
	if s, err := loadState(); err == nil {
		s.Enabled = false
		if err := saveState(s); err != nil {
			return err
		}
	}
	return nil
}

func startTunnel(s *State) error {
	// With no tunnel up the config is fetched over the physical path, and that starts with a
	// lookup on the router's own resolver: after a teardown it is still restarting (see
	// waitForResolver). With a tunnel up it answers through the tunnel at once.
	if cur == nil {
		// First make sure that resolver is the router's own. A daemon that was killed (OOM,
		// SIGKILL) leaves the DNS override behind: every lookup then goes into a tunnel that no
		// longer exists, the API host included, so each retry failed before fetching and the
		// include was never removed (R3P, 2026-12). The restore is a no-op when nothing is left.
		plat.DNSRestore()
		waitForResolver(s.SvcBase, resolverWait)
		if exiting() {
			return errExiting
		}
	}
	kp, err := wgconfig.EnsureKey(keyPath())
	if err != nil {
		return fmt.Errorf("wg key: %w", err)
	}
	// The fetches have their own timeouts (20 s / 15 s); shutdown must not sit them out under
	// the daemon lock (procd SIGKILLs 15 s after SIGTERM), see runUnlessExiting.
	var (
		cfg      *wgconfig.Config
		fetchErr error
	)
	if !runUnlessExiting(func() {
		cfg, _, fetchErr = wgconfig.Fetch(s.SvcBase, s.Token, kp.Public, s.DeviceID, s.PreferredRegion, plat.Name())
	}) {
		return errExiting
	}
	if fetchErr != nil {
		err := fetchErr
		var se *wgconfig.ErrServer
		if cur != nil && !errors.As(err, &se) {
			// The control plane could not be reached THROUGH the tunnel that is up. Its address
			// routes into the tunnel, so no retry can fetch a config until the tunnel is gone:
			// drop it, and the next attempt goes out over the physical path. An answer from the
			// server (ErrServer) means the tunnel forwards, so that one is kept.
			stopTunnel("control plane unreachable through the tunnel")
		}
		return biErrf("获取 WireGuard 配置: %w", "fetching the WireGuard config: %w", err)
	}
	// The exit list is refreshed over the path the config itself took, and only while no tunnel
	// is up: with a tunnel up the request would travel through the exit instead, under the
	// daemon's lock.
	exitsChanged := false
	if cur == nil {
		if !runUnlessExiting(func() { exitsChanged = refreshExits(s) }) {
			return errExiting
		}
	}
	uapi, err := cfg.UAPI(kp)
	if err != nil {
		return err
	}
	// A fresh vendor router may not have TUN yet (module shipped unloaded): make it usable
	// before tearing down a running tunnel, so a failure leaves the old one up.
	if err := plat.EnsureTUN(); err != nil {
		return fmt.Errorf("tun %s: %w", ifaceName, err)
	}
	if exiting() {
		return errExiting // shutdown tears the tunnel down itself; do not start a new one
	}
	stopTunnel("restart")
	g := physicalGateway()
	psk, _ := cfg.ObfsPSK()
	tdev, err := tun.CreateTUN(ifaceName, cfg.MTU)
	if err != nil {
		return biErrf("tun %s: %w（需要 TUN 支持（OpenWrt 安装 kmod-tun）与 root）", "tun %s: %w (needs TUN support - on OpenWrt install kmod-tun - and root)", ifaceName, err)
	}
	bind := wgbind.Wrap(conn.NewStdNetBind(), psk, cfg.CandidateEndpoints())
	logger := &device.Logger{
		Verbosef: func(string, ...any) {},
		Errorf:   func(f string, a ...any) { logf("wg: "+f, a...) },
	}
	dev := device.NewDevice(tdev, bind, logger)
	if err := dev.IpcSet(uapi); err != nil {
		dev.Close()
		return fmt.Errorf("ipc: %w", err)
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		return fmt.Errorf("up: %w", err)
	}
	t := &tunnel{dev: dev, bind: bind, cfg: cfg, gw: g, since: time.Now().UTC().Format(time.RFC3339)}
	t.routeIPs = append(endpointRouteIPs(cfg.CandidateEndpoints()), dnsRouteIPs(cfg.Interface.DNS)...)
	// Address, split routes, endpoint pins and the DNS override: everything that makes the tunnel
	// carry traffic. Without it the tunnel showed "connected" for a whole maintain interval with
	// no address, no routes and the WAN resolver still in charge (caught by the Merlin e2e).
	if err := configureNetworkFn(cfg, g); err != nil {
		dev.Close()
		teardownNetworkFn(t.routeIPs, false)
		return err
	}
	cur = t
	clearLastErr()
	changed := s.ExitRegion != cfg.RegionCode || exitsChanged
	s.ExitRegion = cfg.RegionCode
	if changed {
		_ = saveState(s)
	}
	plat.EnsureFirewall()
	logf("tunnel up: region=%s obfs=%v mtu=%d gw=%s", cfg.RegionCode, cfg.Obfs, cfg.MTU, strings.Join(g.args(), " "))
	happening("隧道已建立（出口 %s）", "Tunnel up (exit %s)", cfg.RegionCode)
	return nil
}

// fastTeardowner is implemented by platforms whose resolver restore must not be waited for on
// shutdown: procd SIGKILLs an instance term_timeout seconds after SIGTERM.
type fastTeardowner interface{ DNSRestoreDetached() }

// resolverWait is how long startTunnel waits for the router's resolver to answer again.
const resolverWait = 12 * time.Second

// waitForResolver waits, within budget, until the control plane's host resolves. The teardown
// that precedes a reconnect restores DNS and restarts dnsmasq detached (so that stopping stays
// within procd's timeout); for a few seconds it answers nothing, and a config fetch in that
// window fails its lookup. Seen on the real device against production (2026-12-11): the switch
// dropped the tunnel, the fetch that followed got "connection refused" from [::1]:53, and the
// tunnel only came back on the next maintain tick 20 s later. The bench mock is reached by IP,
// so it never showed there. Returns early when shutdown is signalled.
func waitForResolver(apiBase string, budget time.Duration) {
	u, err := url.Parse(apiBase)
	if err != nil {
		return
	}
	host := u.Hostname()
	if host == "" || net.ParseIP(host) != nil {
		return
	}
	deadline := time.Now().Add(budget)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		cancel()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			return
		}
		if !sleepUnlessExiting(300 * time.Millisecond) {
			return
		}
	}
}

// teardownNetworkFn is the daemon's network teardown (split routes, resolver). A variable so the
// daemon's tests can keep it off the machine they run on: on a developer's Mac `ip` is a sudo
// wrapper whose password prompt stops the whole test binary (SIGTTIN: neither -timeout nor
// SIGQUIT get through), and a Linux box running the tests as root would lose real routes.
var teardownNetworkFn = teardownNetwork

// configureNetworkFn is the daemon's network setup for a new tunnel (see configureNetwork); a
// variable for the same reason as teardownNetworkFn.
var configureNetworkFn = configureNetwork

func stopTunnel(reason string) {
	t := cur
	if t == nil {
		// Nothing to tear down, but a killed daemon may have left the split routes and the
		// resolver override pointing into a tunnel that is gone: "down" and shutdown must still
		// undo them (a manual down used to return here and leave the box's DNS broken).
		teardownNetworkFn(nil, reason == "shutdown")
		return
	}
	cur = nil
	t.dev.Close() // TUN fd 关闭 → 接口消失
	teardownNetworkFn(t.routeIPs, reason == "shutdown")
	logf("tunnel down (%s)", reason)
	zh, en := downEvent(reason)
	happeningTexts(zh, en)
}

// downEvent words why the tunnel was taken down, in both languages. The reasons are the
// daemon's own short tags (the callers of stopTunnel); the log keeps the tag as it is.
func downEvent(reason string) (zh, en string) {
	switch reason {
	case "user stop":
		return "隧道已断开（用户操作）", "Tunnel down (stopped by the user)"
	case "region switch":
		return "隧道已断开（切换出口）", "Tunnel down (region switch)"
	case "shutdown":
		return "隧道已断开（守护进程停止）", "Tunnel down (daemon stopping)"
	case "control plane unreachable through the tunnel":
		return "经隧道连不上控制面，已拆除隧道，下次走物理线路重连", "The control plane was unreachable through the tunnel; it was taken down to reconnect over the physical line"
	}
	return "隧道已断开（重启）", "Tunnel down (restart)"
}

func statusLocked() *tunnelctl.Status {
	st := &tunnelctl.Status{State: "stopped", HandshakeAgeSec: -1, LastError: lastErr}
	t := cur
	if t == nil {
		return st
	}
	st.State, st.Since, st.Obfs = "connecting", t.since, t.bind.Status().Obfs
	st.Candidate, st.Rotated = t.bind.Status().Endpoint, t.bind.Status().Rotated
	var sb strings.Builder
	if err := t.dev.IpcGetOperation(&sb); err == nil {
		hs, rx, tx := parseStats(sb.String())
		st.RXBytes, st.TXBytes = rx, tx
		if !hs.IsZero() {
			// A negative age (clock moved backwards) is stale, see handshakeAge.
			age, fresh := handshakeAge(hs, time.Now())
			st.HandshakeAgeSec = age
			if fresh {
				st.State = "connected"
			}
		}
	}
	st.Region = t.cfg.Region
	return st
}

// daemonAlive is the liveness check for `tailcoop cleanup`: ping is answered without the daemon
// lock, so a daemon that is busy connecting still counts as alive. False when nothing answers.
func daemonAlive() bool {
	_, err := callCtl(ctlReq{Op: opPing}, 3*time.Second)
	return err == nil
}

// callCtl is the client side of the daemon socket (used by rpc/cli).
func callCtl(req ctlReq, timeout time.Duration) (*tunnelctl.Status, error) {
	resp, err := callCtlFull(req, timeout)
	if err != nil {
		return nil, err
	}
	return resp.Status, nil
}

// callCtlFull is callCtl returning the whole response (platform tag included).
func callCtlFull(req ctlReq, timeout time.Duration) (*ctlResp, error) {
	c, err := net.DialTimeout("unix", socketPath(), 2*time.Second)
	if err != nil {
		return nil, fmt.Errorf("%s：%v（%s）", tr("tunneld 不可达", "tunneld unreachable"), err, plat.DaemonStartHint())
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return nil, err
	}
	var resp ctlResp
	if err := json.NewDecoder(bufio.NewReader(c)).Decode(&resp); err != nil {
		return nil, fmt.Errorf("%s: %w", tr("tunneld 响应异常", "Unexpected answer from tunneld"), err)
	}
	if !resp.OK {
		if resp.Status != nil && resp.Status.LastError != "" {
			return &resp, fmt.Errorf("%s", resp.Status.LastError)
		}
		return &resp, fmt.Errorf("%s", resp.Error)
	}
	return &resp, nil
}

func parseStats(s string) (time.Time, int64, int64) {
	var hs int64
	var rx, tx int64
	for _, line := range strings.Split(s, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		var n int64
		if _, err := fmt.Sscanf(v, "%d", &n); err != nil {
			continue
		}
		switch k {
		case "last_handshake_time_sec":
			if n > hs {
				hs = n
			}
		case "rx_bytes":
			rx += n
		case "tx_bytes":
			tx += n
		}
	}
	var t time.Time
	if hs > 0 {
		t = time.Unix(hs, 0)
	}
	return t, rx, tx
}
