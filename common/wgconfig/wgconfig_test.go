// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package wgconfig

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common"
)

var pskB64 = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 32))

var rawSample = `{"interface":{"address":"10.104.0.2/32","dns":["1.1.1.1","8.8.8.8"]},
"peer":{"publicKey":"N6JgZ63OEVma2HXiWyaQGwts5/+J7w9MpUM+Ju2UJCY=","endpoint":"203.0.113.10:8443",
"endpoints":["203.0.113.10:8443","203.0.113.10:51820","203.0.113.10:3478"],"allowedIPs":["0.0.0.0/0","::/0"],
"persistentKeepalive":25,"presharedKey":"PSKB64"},
"mtu":1256,"obfs":true,"region":"德国","regionCode":"fra"}`
var sample = strings.Replace(rawSample, "PSKB64", pskB64, 1)

func TestParseObfs(t *testing.T) {
	c, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if c.Interface.Address != "10.104.0.2/32" || len(c.Interface.DNS) != 2 || c.MTU != 1256 || !c.Obfs || c.RegionCode != "fra" {
		t.Fatalf("parsed: %+v", c)
	}
	psk, err := c.ObfsPSK()
	if err != nil || len(psk) != 32 || psk[0] != 0x11 {
		t.Fatalf("psk: %v %v", psk, err)
	}
	if len(c.CandidateEndpoints()) != 3 || c.CandidateEndpoints()[1] != "203.0.113.10:51820" {
		t.Fatalf("candidates: %v", c.CandidateEndpoints())
	}
	kp, err := GenKey()
	if err != nil {
		t.Fatal(err)
	}
	u, err := c.UAPI(kp)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"private_key=" + hex.EncodeToString(kp.PrivateBytes()),
		"public_key=" + hex.EncodeToString(mustB64(c.Peer.PublicKey)),
		"allowed_ip=0.0.0.0/0", "allowed_ip=::/0", "persistent_keepalive_interval=25",
		"preshared_key=" + hex.EncodeToString(psk), // UAPI 的 preshared_key 是小写 hex（不是 base64）
		"endpoint=203.0.113.10:8443",
	} {
		if !strings.Contains(u, want+"\n") {
			t.Errorf("uapi missing %q:\n%s", want, u)
		}
	}
	// 密钥对往返
	kp2, err := FromPrivateBytes(kp.PrivateBytes())
	if err != nil || kp2.Public != kp.Public {
		t.Fatalf("keypair roundtrip: %v", err)
	}
}

func TestParsePlainRollback(t *testing.T) {
	plain := strings.Replace(strings.Replace(sample, `"presharedKey":"PSKB64"`, `"presharedKey":null`, 1), `"obfs":true`, `"obfs":false`, 1)
	c, err := Parse([]byte(plain))
	if err != nil {
		t.Fatal(err)
	}
	if psk, _ := c.ObfsPSK(); psk != nil {
		t.Fatal("plain mode must have no psk")
	}
	kp, _ := GenKey()
	u, _ := c.UAPI(kp)
	if strings.Contains(u, "preshared_key") {
		t.Fatalf("plain mode must not set preshared_key:\n%s", u)
	}
}

func TestParseRejects(t *testing.T) {
	if _, err := Parse([]byte(`{"interface":{"address":"10.0.0.2/32"},"peer":{"publicKey":"x"},"obfs":true}`)); err == nil {
		t.Fatal("obfs=true without psk must be rejected")
	}
	if _, err := Parse([]byte(`{"peer":{"publicKey":"x"}}`)); err == nil {
		t.Fatal("missing address must be rejected")
	}
	bad := strings.Replace(sample, pskB64, "AAAA", 1)
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatal("non-32B psk must be rejected")
	}
}

func mustB64(s string) []byte { b, _ := base64.StdEncoding.DecodeString(s); return b }

func TestFetchRegions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/vpn/wg/regions" || r.Header.Get("Authorization") == "" {
			t.Errorf("req %v", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"regions":[{"region":"fra","label":"德国","endpoint":"x","default":"false"},{"region":"usw","label":"美国西部","endpoint":"y","default":"true"}],"default":"usw"}`))
	}))
	defer srv.Close()
	rs, err := FetchRegions(srv.URL, "g_t")
	if err != nil || len(rs) != 2 || rs[1].Code != "usw" || !rs[1].Default || rs[0].Default || rs[0].Label != "德国" {
		t.Fatalf("regions: %+v %v", rs, err)
	}
}

// Production hands out 6 WireGuard regions but only 2 entries in the legacy clientConfig.exits
// (2026-12-11). The selector must follow the region list, and keep its old list when that
// cannot be read.
func TestExitCandidatesFollowTheRegionList(t *testing.T) {
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/vpn/wg/regions" || fail {
			w.WriteHeader(http.StatusNotImplemented)
			return
		}
		_, _ = w.Write([]byte(`{"regions":[{"region":"fra","label":"德国·法兰克福","endpoint":"x","default":"false"},{"region":"usw","label":"美国西部","endpoint":"y","default":"true"}],"default":"usw"}`))
	}))
	defer srv.Close()

	legacy := []common.ExitEntry{{Region: "usw", Hostname: "hs-exitnode-1", Label: "美国西部"}, {Region: "us", Hostname: "hs-exitnode-us"}}
	got := ExitCandidates(srv.URL, "g_t", legacy)
	want := []common.ExitEntry{{Region: "fra", Label: "德国·法兰克福"}, {Region: "usw", Label: "美国西部"}}
	if !slices.Equal(got, want) {
		t.Fatalf("ExitCandidates = %+v, want the region list %+v", got, want)
	}

	// Region list unreadable: the caller keeps exactly what it had.
	fail = true
	if back := ExitCandidates(srv.URL, "g_t", legacy); &back[0] != &legacy[0] || len(back) != 2 {
		t.Fatalf("fallback = %+v", back)
	}
}

// 服务端可下发域名 endpoint（2026-12-01 真机：uapi ParseAddr("vpn.axp.org.uk") 失败）：UAPI 必须写解析后的 IP:port。
func TestUAPIResolvesDomainEndpoint(t *testing.T) {
	s := strings.Replace(sample, `"endpoint":"203.0.113.10:8443"`, `"endpoint":"localhost:8443"`, 1)
	s = strings.Replace(s, `"endpoints":["203.0.113.10:8443",`, `"endpoints":["localhost:8443",`, 1)
	c, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	kp, _ := GenKey()
	u, err := c.UAPI(kp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(u, "endpoint=localhost:8443") {
		t.Fatalf("uapi endpoint must be resolved to an IP: %s", u)
	}
	if !strings.Contains(u, "endpoint=127.0.0.1:8443") && !strings.Contains(u, "endpoint=[::1]:8443") {
		t.Fatalf("uapi endpoint must be 127.0.0.1:8443 or [::1]:8443:\n%s", u)
	}
	// 候选列表保留原始域名（wgbind 自己解析/轮换）
	if c.CandidateEndpoints()[0] != "localhost:8443" {
		t.Fatalf("candidates must keep the original host: %v", c.CandidateEndpoints())
	}
}

// endpoint 是域名时必须解析成 IP:port 写进 uapi；解析失败要报错，
// 不能静默省略（省略后 wireguard-go 报 "no known endpoint for peer"，
// 45 秒后只看到「握手超时」，完全看不出根因）。
func TestUAPIWritesResolvedEndpointOrFails(t *testing.T) {
	k := Keypair{priv: make([]byte, 32)}
	pub := base64.StdEncoding.EncodeToString(make([]byte, 32))

	// 用字面 IP：不需要 DNS，必须写出 endpoint
	var c Config
	c.Peer.PublicKey, c.Peer.Endpoint = pub, "203.0.113.9:8443"
	uapi, err := c.UAPI(k)
	if err != nil {
		t.Fatalf("字面 IP 不该失败: %v", err)
	}
	if !strings.Contains(uapi, "endpoint=203.0.113.9:8443") {
		t.Fatalf("uapi 必须包含 endpoint，实际:\n%s", uapi)
	}

	// 无法解析的域名：必须返回错误，而不是写出一个没有 endpoint 的 uapi
	var bad Config
	bad.Peer.PublicKey, bad.Peer.Endpoint = pub, "no-such-host.invalid:8443"
	if _, err := bad.UAPI(k); err == nil {
		t.Fatal("域名解析失败必须返回错误")
	}
}
