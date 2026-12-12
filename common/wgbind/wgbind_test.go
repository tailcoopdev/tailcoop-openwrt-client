// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package wgbind

import (
	"bytes"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/tailscale/wireguard-go/conn"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common/obfs"
)

type rxPkt struct {
	data []byte
	from netip.AddrPort
}

// fakeBind：批量 API（与 tailscale fork 一致）。Send 记录每个包的目的地址与载荷（已去 offset）。
type fakeBind struct {
	sent [][]byte
	dst  []conn.Endpoint
	rx   chan rxPkt
}

func (f *fakeBind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	f.rx = make(chan rxPkt, 64)
	return []conn.ReceiveFunc{func(slab []byte, packets []conn.ReceivedPacket) (int, error) {
		p, ok := <-f.rx
		if !ok {
			return 0, net.ErrClosed
		}
		copy(slab, p.data)
		packets[0] = conn.ReceivedPacket{Offset: 0, Size: len(p.data), Endpoint: &conn.StdNetEndpoint{AddrPort: p.from}}
		return 1, nil
	}}, port, nil
}
func (f *fakeBind) Close() error         { close(f.rx); return nil }
func (f *fakeBind) SetMark(uint32) error { return nil }
func (f *fakeBind) BatchSize() int       { return 1 }
func (f *fakeBind) Send(bufs [][]byte, ep conn.Endpoint, offset int) error {
	for _, b := range bufs {
		f.sent = append(f.sent, bytes.Clone(b[offset:]))
		f.dst = append(f.dst, ep)
	}
	return nil
}
func (f *fakeBind) ParseEndpoint(s string) (conn.Endpoint, error) {
	ap, err := netip.ParseAddrPort(s)
	if err != nil {
		return nil, err
	}
	return &conn.StdNetEndpoint{AddrPort: ap}, nil
}

func ep(s string) conn.Endpoint {
	return &conn.StdNetEndpoint{AddrPort: netip.MustParseAddrPort(s)}
}
func psk32() []byte { return bytes.Repeat([]byte{0x11}, 32) }
func initiationPkt() []byte {
	p := make([]byte, obfs.LenInitiation)
	p[0] = obfs.TypeInitiation
	return p
}

func TestPassthroughWithoutPSK(t *testing.T) {
	inner := &fakeBind{}
	b := Wrap(inner, nil, []string{"9.9.9.9:8443"})
	engineEp := ep("1.2.3.4:51820")
	// offset 语义：调用方在包前留 4 B 头；透传时必须原样交给内层（含 offset）
	pkt := append(make([]byte, 4), initiationPkt()...)
	if err := b.Send([][]byte{pkt}, engineEp, 4); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(inner.sent[0], initiationPkt()) || inner.dst[0] != engineEp {
		t.Fatal("passthrough must leave packet and destination untouched")
	}
	if b.Status().Obfs {
		t.Fatal("status must report obfs=false without psk")
	}
}

func TestSealsAndUsesFirstCandidate(t *testing.T) {
	inner := &fakeBind{}
	b := Wrap(inner, psk32(), []string{"9.9.9.9:8443", "9.9.9.9:3478", "9.9.9.9:51820"})
	pkt := append(make([]byte, 4), initiationPkt()...)
	if err := b.Send([][]byte{pkt}, ep("1.2.3.4:51820"), 4); err != nil {
		t.Fatal(err)
	}
	onWire := inner.sent[0]
	if len(onWire) < obfs.LenInitiation+obfs.SaltLen+obfs.TagLen || onWire[0] == 1 {
		t.Fatalf("packet not sealed: len=%d first=%#x", len(onWire), onWire[0])
	}
	if inner.dst[0].DstToString() != "9.9.9.9:8443" {
		t.Fatalf("first candidate must be used, got %v", inner.dst[0].DstToString())
	}
	c, _ := obfs.New(psk32())
	if got, err := c.Open(onWire); err != nil || !bytes.Equal(got, initiationPkt()) {
		t.Fatalf("server-side open failed: %v", err)
	}
	if s := b.Status(); !s.Obfs || s.Index != 0 || s.Endpoint != "9.9.9.9:8443" {
		t.Fatalf("status: %+v", s)
	}
}

func TestFallbackRotatesAndLocks(t *testing.T) {
	inner := &fakeBind{}
	b := Wrap(inner, psk32(), []string{"9.9.9.9:8443", "9.9.9.9:3478", "9.9.9.9:51820"})
	fns, _, err := b.Open(0)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := obfs.New(psk32())
	engineEp := ep("1.2.3.4:51820")
	sendInit := func() { _ = b.Send([][]byte{initiationPkt()}, engineEp, 0) }
	sendInit()
	sendInit() // 未满 4s：不切
	if inner.dst[1].DstToString() != "9.9.9.9:8443" {
		t.Fatalf("must not rotate before candidateRotateAge: %v", inner.dst[1].DstToString())
	}
	age := func() { b.mu.Lock(); b.lastInit = time.Now().Add(-candidateRotateAge - time.Second); b.mu.Unlock() }
	age()
	sendInit() // → 候选 1
	if inner.dst[2].DstToString() != "9.9.9.9:3478" {
		t.Fatalf("expected rotate to candidate 1, got %v", inner.dst[2].DstToString())
	}
	age()
	sendInit() // → 候选 2
	if inner.dst[3].DstToString() != "9.9.9.9:51820" {
		t.Fatalf("expected rotate to candidate 2, got %v", inner.dst[3].DstToString())
	}
	// 服务端从候选 2 回封装的 response → 锁定候选 2（同时验证接收路径：截断填充到 92 B）
	resp := make([]byte, obfs.LenResponse)
	resp[0] = obfs.TypeResponse
	sealed, _ := c.Seal(resp)
	slab := make([]byte, 4096)
	packets := make([]conn.ReceivedPacket, 2)
	inner.rx <- rxPkt{data: sealed, from: netip.MustParseAddrPort("9.9.9.9:51820")}
	n, err := fns[0](slab, packets)
	if err != nil || n != 1 || packets[0].Size != obfs.LenResponse {
		t.Fatalf("receive: n=%d err=%v size=%d", n, err, packets[0].Size)
	}
	if !bytes.Equal(slab[packets[0].Offset:packets[0].Offset+packets[0].Size], resp) {
		t.Fatal("engine must receive the exact plaintext response")
	}
	b.mu.Lock()
	b.lastInit = time.Now().Add(-time.Second)
	b.mu.Unlock()
	sendInit() // 锁定后不超时的 initiation 仍走候选 2
	if last := inner.dst[len(inner.dst)-1].DstToString(); last != "9.9.9.9:51820" {
		t.Fatalf("after lock, fresh initiation must use locked candidate 2, got %v", last)
	}
	if b.Status().Rotated != 2 {
		t.Fatalf("rotated count = %d, want 2", b.Status().Rotated)
	}
}

func TestDropsNonObfsOnReceive(t *testing.T) {
	inner := &fakeBind{}
	b := Wrap(inner, psk32(), []string{"9.9.9.9:8443"})
	fns, _, _ := b.Open(0)
	inner.rx <- rxPkt{data: initiationPkt(), from: netip.MustParseAddrPort("9.9.9.9:8443")} // 明文 WG → 丢
	n, err := fns[0](make([]byte, 2048), make([]conn.ReceivedPacket, 1))
	if err != nil || n != 0 {
		t.Fatalf("non-obfs packet must be dropped, got n=%d err=%v", n, err)
	}
}

func TestResolveHostPort(t *testing.T) {
	if got := ResolveHostPort("1.2.3.4:8443"); got != "1.2.3.4:8443" {
		t.Fatalf("ip literal must pass through, got %q", got)
	}
	if got := ResolveHostPort("localhost:53"); net.ParseIP(got[:len(got)-len(":53")]) == nil {
		t.Fatalf("localhost must resolve to an ip, got %q", got)
	}
	if got := ResolveHostPort("no-such-host.invalid:2"); got != "" {
		t.Fatalf("unresolvable must return empty, got %q", got)
	}
	if got := ResolveHostPort("garbage"); got != "" {
		t.Fatalf("garbage must return empty, got %q", got)
	}
}

func TestBadCandidateDisablesFallback(t *testing.T) {
	inner := &fakeBind{}
	b := Wrap(inner, psk32(), []string{"127.0.0.1:1", "no-such-host.invalid:2"})
	engineEp := ep("1.2.3.4:51820")
	_ = b.Send([][]byte{initiationPkt()}, engineEp, 0)
	if inner.dst[0] != engineEp {
		t.Fatalf("bad candidate list must fall back to engine endpoint, got %v", inner.dst[0].DstToString())
	}
	if b.Status().Endpoint != "" {
		t.Fatal("no candidates → empty status endpoint")
	}
}
