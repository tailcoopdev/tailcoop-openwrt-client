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
//	{"op":"up","region":"us"} | {"op":"down"} | {"op":"status"}
//	→ {"ok":true,"status":{...}} | {"ok":false,"error":"..."}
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

const version = "0.1.0"

// ctl ops (see package comment).
const (
	opUp     = "up"
	opDown   = "down"
	opStatus = "status"
)

type ctlReq struct {
	Op     string `json:"op"`
	Region string `json:"region,omitempty"`
}

type ctlResp struct {
	OK       bool              `json:"ok"`
	Error    string            `json:"error,omitempty"`
	Platform string            `json:"platform,omitempty"` // the daemon's detected router platform
	Status   *tunnelctl.Status `json:"status,omitempty"`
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
	mu      sync.Mutex
	cur     *tunnel
	lastErr string
)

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
	// A crash/reboot while connected may have left the DNS override behind: drop it
	// unless the tunnel is meant to come back up (the retry loop then re-applies it).
	if s, err := loadState(); err != nil || !s.Enabled {
		plat.DNSRestore()
	}
	if err := os.MkdirAll(filepath.Dir(socketPath()), 0o755); err != nil {
		return err
	}
	_ = os.Remove(socketPath())
	ln, err := net.Listen("unix", socketPath())
	if err != nil {
		return fmt.Errorf("listen %s: %w", socketPath(), err)
	}
	_ = os.Chmod(socketPath(), 0o600)
	logf("tunneld %s listening on %s (tun %s)", version, socketPath(), ifaceName)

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
	if s, err := loadState(); err == nil && s.Enabled {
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

var exitCh = make(chan struct{})

// maintainLoop keeps a tunnel that should be up, up: retries every retryInterval while
// enabled and down (boot before WAN, server unreachable), restarts when a tunnel never
// completes a handshake (stale config/endpoint). Exits when disabled and down.
const (
	retryInterval    = 20 * time.Second
	staleAfterSec    = 180 // seconds since last handshake → considered stale
	neverHandshakeIn = 120 * time.Second
)

func maintainLoop() {
	defer maintaining.Store(false)
	for {
		mu.Lock()
		s, err := loadState()
		if err != nil || !s.Enabled {
			if cur == nil {
				mu.Unlock()
				return
			}
			mu.Unlock()
		} else if cur == nil {
			logf("maintain: tunnel should be up, starting (region=%q)", s.PreferredRegion)
			if err := startTunnel(s); err != nil {
				lastErr = err.Error()
				logf("start: %v", err)
			}
			mu.Unlock()
		} else {
			st := statusLocked()
			// Firewall restarts flush iptables, WAN events regenerate dnsmasq's resolver file:
			// keep the platform's integration in effect while connected (no-op on OpenWrt).
			plat.Reassert(cur.cfg.Interface.DNS)
			// Something on the router may take the TUN's address or split routes away while the
			// tunnel itself stays up (netifd taking the device over, a network reload): a
			// "connected" tunnel that forwards nothing is worse than a visible re-apply.
			if !dataPlaneIntact(cur.cfg) {
				logf("%s lost its address or split routes, re-applying", ifaceName)
				if err := configureNetwork(cur.cfg, cur.gw); err != nil {
					logf("re-apply network: %v", err)
				}
			}
			if st.State != "connected" {
				since, _ := time.Parse(time.RFC3339, st.Since)
				if time.Since(since) > neverHandshakeIn {
					hint := ""
					if !clockSane() {
						hint = "（系统时间未同步 " + time.Now().Format("2006-01-02") + "：WireGuard 握手时间戳取自系统时钟，需等 NTP 对时）"
					}
					logf("no handshake %s after start, restarting with fresh config%s", time.Since(since).Round(time.Second), hint)
					if err := startTunnel(s); err != nil {
						lastErr = err.Error()
						logf("restart: %v", err)
					}
				}
			}
			mu.Unlock()
		}
		select {
		case <-exitCh:
			return
		case <-wake:
		case <-time.After(retryInterval):
		}
	}
}

func handleCtl(c net.Conn) {
	defer c.Close()
	var req ctlReq
	if err := json.NewDecoder(bufio.NewReader(c)).Decode(&req); err != nil {
		writeCtl(c, ctlResp{Error: "bad request: " + err.Error()})
		return
	}
	mu.Lock()
	defer mu.Unlock()
	switch req.Op {
	case opUp:
		if err := daemonUpLocked(req.Region); err != nil {
			logf("up: %v", err)
			writeCtl(c, ctlResp{Error: err.Error(), Status: statusLocked()})
			return
		}
		writeCtl(c, ctlResp{OK: true, Status: statusLocked()})
	case opDown:
		if err := daemonDownLocked(); err != nil {
			writeCtl(c, ctlResp{Error: err.Error()})
			return
		}
		writeCtl(c, ctlResp{OK: true, Status: statusLocked()})
	case opStatus:
		writeCtl(c, ctlResp{OK: true, Status: statusLocked()})
	default:
		writeCtl(c, ctlResp{Error: "unknown op"})
	}
}

func writeCtl(c net.Conn, r ctlResp) {
	r.Platform = plat.Name()
	b, _ := json.Marshal(r)
	_, _ = c.Write(append(b, '\n'))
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
		return fmt.Errorf("区域 %q 不在服务端下发的出口列表中", region)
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
	lastErr = ""
	startMaintainLoop()
	wakeMaintain()
	return nil
}

func daemonDownLocked() error {
	stopTunnel("user stop")
	lastErr = ""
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
		waitForResolver(s.SvcBase, resolverWait)
	}
	kp, err := wgconfig.EnsureKey(keyPath())
	if err != nil {
		return fmt.Errorf("wg key: %w", err)
	}
	cfg, _, err := wgconfig.Fetch(s.SvcBase, s.Token, kp.Public, s.DeviceID, s.PreferredRegion, plat.Name())
	if err != nil {
		var se *wgconfig.ErrServer
		if cur != nil && !errors.As(err, &se) {
			// The control plane could not be reached THROUGH the tunnel that is up. Its address
			// routes into the tunnel, so no retry can fetch a config until the tunnel is gone:
			// drop it, and the next attempt goes out over the physical path. An answer from the
			// server (ErrServer) means the tunnel forwards, so that one is kept.
			stopTunnel("control plane unreachable through the tunnel")
		}
		return fmt.Errorf("获取 WireGuard 配置: %w", err)
	}
	// The exit list is refreshed over the path the config itself took, and only while no tunnel
	// is up: with a tunnel up the request would travel through the exit instead, under the
	// daemon's lock.
	exitsChanged := false
	if cur == nil {
		exitsChanged = refreshExits(s)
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
	stopTunnel("restart")
	g := physicalGateway()
	psk, _ := cfg.ObfsPSK()
	tdev, err := tun.CreateTUN(ifaceName, cfg.MTU)
	if err != nil {
		return fmt.Errorf("tun %s: %w（需要 TUN 支持（OpenWrt 安装 kmod-tun）与 root）", ifaceName, err)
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
	if err := configureNetwork(cfg, g); err != nil {
		dev.Close()
		teardownNetwork(t.routeIPs, false)
		return err
	}
	cur = t
	lastErr = ""
	changed := s.ExitRegion != cfg.RegionCode || exitsChanged
	s.ExitRegion = cfg.RegionCode
	if changed {
		_ = saveState(s)
	}
	plat.EnsureFirewall()
	logf("tunnel up: region=%s obfs=%v mtu=%d gw=%s", cfg.RegionCode, cfg.Obfs, cfg.MTU, strings.Join(g.args(), " "))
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
// so it never showed there.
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
		if err == nil || time.Now().After(deadline) {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func stopTunnel(reason string) {
	t := cur
	if t == nil {
		return
	}
	cur = nil
	t.dev.Close() // TUN fd 关闭 → 接口消失
	teardownNetwork(t.routeIPs, reason == "shutdown")
	logf("tunnel down (%s)", reason)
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
			age := int64(time.Since(hs).Seconds())
			st.HandshakeAgeSec = age
			if age < staleAfterSec {
				st.State = "connected"
			}
		}
	}
	st.Region = t.cfg.Region
	return st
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
