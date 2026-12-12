// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

// Package wgbind 把 TailCoop 的混淆层 + 端口 fallback 包在 conn.Bind 外面（Android / Windows / Linux 共用）。
//
// 与 Apple 端 WireGuardKitGo/obfs_bind.go 同源逻辑，但适配 tailscale wireguard-go fork 的**批量** Bind API
// （ReceiveFunc(slab, packets) / Send(bufs, ep, offset)）：
//   - 发送：每个 WG 包用 obfs.Codec.Seal 封装（握手包内含随机填充），以 offset 0 交给内层；目的地址取候选列表。
//   - 接收：用一块比调用方 slab 大 Overhead×N 的私有 slab 读入封装包，逐包 Open 解封、截断握手填充，
//     紧凑写回调用方 slab（明文 ≤ 密文，必然放得下），重填 ReceivedPacket 偏移。
//   - fallback：引擎每 5s 重发握手 initiation；若期间没收到任何包，下一次 initiation 换下一个候选；收到合法包即锁定。
//     候选 host 可为域名（连接前解析，此时 DNS 走物理网卡）。
//
// 无 PSK（服务端 obfs=false）→ 透传。
package wgbind

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/tailscale/wireguard-go/conn"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common/obfs"
)

const candidateRotateAge = 4 * time.Second // 略小于 REKEY_TIMEOUT(5s)：保证每轮 initiation 换一个候选

type Bind struct {
	inner conn.Bind
	codec *obfs.Codec
	cands []conn.Endpoint // 已解析成 IP 的候选；空 = 用引擎给的 endpoint

	mu       sync.Mutex
	active   int
	lastInit time.Time
	inflight bool
	rotated  int
}

// Wrap 用混淆层包住 inner。psk 非 32 B → 透传。endpoints 为 "host:port" 列表（host 可为域名）；
// 任一候选解析失败 → 整体放弃 fallback（引擎 endpoint 仍可用），而不是部分可用。
func Wrap(inner conn.Bind, psk []byte, endpoints []string) *Bind {
	b := &Bind{inner: inner}
	if len(psk) == 32 {
		if c, err := obfs.New(psk); err == nil {
			b.codec = c
		}
	}
	b.cands = parseCandidates(inner, endpoints)
	return b
}

func parseCandidates(inner conn.Bind, endpoints []string) []conn.Endpoint {
	if len(endpoints) == 0 {
		return nil
	}
	out := make([]conn.Endpoint, 0, len(endpoints))
	for _, s := range endpoints {
		ip := ResolveHostPort(s)
		if ip == "" {
			return nil
		}
		ep, err := inner.ParseEndpoint(ip)
		if err != nil {
			return nil
		}
		out = append(out, ep)
	}
	return out
}

// ResolveHostPort 把 host:port 解析成 ip:port（IP 字面量直接返回；域名取第一个 A/AAAA，优先 IPv4）。
func ResolveHostPort(s string) string {
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil {
		return net.JoinHostPort(host, port)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(addrs) == 0 {
		return ""
	}
	for _, a := range addrs {
		if a.IP.To4() != nil {
			return net.JoinHostPort(a.IP.String(), port)
		}
	}
	return net.JoinHostPort(addrs[0].IP.String(), port)
}

func (b *Bind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	fns, actual, err := b.inner.Open(port)
	if err != nil {
		return nil, 0, err
	}
	if b.codec == nil {
		return fns, actual, nil
	}
	out := make([]conn.ReceiveFunc, len(fns))
	for i, fn := range fns {
		out[i] = b.wrapReceive(fn)
	}
	return out, actual, nil
}

func (b *Bind) Close() error              { return b.inner.Close() }
func (b *Bind) SetMark(mark uint32) error { return b.inner.SetMark(mark) }
func (b *Bind) ParseEndpoint(s string) (conn.Endpoint, error) {
	return b.inner.ParseEndpoint(s)
}
func (b *Bind) BatchSize() int { return b.inner.BatchSize() }

// wrapReceive 每个内层 ReceiveFunc 跑在自己的 goroutine，缓冲区挂在闭包里，无共享。
func (b *Bind) wrapReceive(fn conn.ReceiveFunc) conn.ReceiveFunc {
	var (
		slab    []byte
		packets []conn.ReceivedPacket
	)
	return func(dstSlab []byte, dstPackets []conn.ReceivedPacket) (int, error) {
		// 私有 slab：每个包最多比明文多 obfs.Overhead（salt+tag+握手填充）
		need := len(dstSlab) + obfs.Overhead*len(dstPackets)
		if cap(slab) < need {
			slab = make([]byte, need)
		}
		slab = slab[:need]
		if cap(packets) < len(dstPackets) {
			packets = make([]conn.ReceivedPacket, len(dstPackets))
		}
		packets = packets[:len(dstPackets)]
		n, err := fn(slab, packets)
		if err != nil || n == 0 {
			return n, err
		}
		out, w := 0, 0
		for _, p := range packets[:n] {
			plain, oerr := b.codec.Open(slab[p.Offset : p.Offset+p.Size])
			if oerr != nil {
				continue // 非封装包（噪声/旧明文回包）：丢弃
			}
			if w+len(plain) > len(dstSlab) {
				break // 理论上不会发生（明文 ≤ 密文总长）
			}
			copy(dstSlab[w:], plain)
			dstPackets[out] = conn.ReceivedPacket{Offset: w, Size: len(plain), Endpoint: p.Endpoint}
			out++
			w += len(plain)
			b.noteRx(p.Endpoint)
		}
		return out, nil
	}
}

func (b *Bind) Send(bufs [][]byte, endpoint conn.Endpoint, offset int) error {
	if b.codec == nil {
		return b.inner.Send(bufs, endpoint, offset)
	}
	var first []byte
	if len(bufs) > 0 && len(bufs[0]) > offset {
		first = bufs[0][offset:]
	}
	dst := b.pickDst(first, endpoint)
	sealed := make([][]byte, len(bufs))
	for i, buf := range bufs {
		s, err := b.codec.Seal(buf[offset:])
		if err != nil {
			return nil // 空包/异常：吞掉，引擎会重发
		}
		sealed[i] = s
	}
	return b.inner.Send(sealed, dst, 0)
}

func (b *Bind) pickDst(buff []byte, endpoint conn.Endpoint) conn.Endpoint {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.cands) == 0 {
		return endpoint
	}
	if len(buff) > 0 && buff[0] == obfs.TypeInitiation {
		now := time.Now()
		if b.inflight && now.Sub(b.lastInit) >= candidateRotateAge {
			b.active = (b.active + 1) % len(b.cands)
			b.rotated++
		}
		b.lastInit = now
		b.inflight = true
	}
	return b.cands[b.active]
}

func (b *Bind) noteRx(ep conn.Endpoint) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.inflight = false
	ap, ok := ep.(*conn.StdNetEndpoint)
	if !ok || ap == nil {
		return
	}
	addr := ap.AddrPort
	for i, c := range b.cands {
		if cp, ok := c.(*conn.StdNetEndpoint); ok && cp != nil && cp.AddrPort == addr {
			b.active = i
			return
		}
	}
}

// Status 当前候选（调试/状态栏）。
type Status struct {
	Endpoint string
	Index    int
	Rotated  int
	Obfs     bool
}

func (b *Bind) Status() Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := Status{Obfs: b.codec != nil, Rotated: b.rotated}
	if len(b.cands) > 0 {
		s.Endpoint = b.cands[b.active].DstToString()
		s.Index = b.active
	}
	return s
}

var _ conn.Bind = (*Bind)(nil)
