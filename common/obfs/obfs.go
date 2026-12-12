// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

// Package obfs 实现 TailCoop WireGuard 混淆层（docs/plan/wg-obfuscation-design.md §2.2–2.3）。
//
// 目标：让 WireGuard 的 UDP 载荷在被动 DPI 下不可识别——握手包不再有 01 00 00 00 首字节、
// 不再是 148 B 定长。它只负责"看起来像随机字节"，机密性完全由内层 WireGuard 保证。
//
// 线上格式（每包独立）：
//
//	[8 B salt][AES-128-GCM(key = SHA-256(PSK ‖ salt ‖ label)[0:16], nonce 0)(WG 包 ‖ 握手包 0–64 B 随机填充) ‖ 16 B tag]
//
// 每包由 salt 派生独立密钥，AEAD 带完整性标签：不持 PSK 者解封装必然失败（2⁻¹²⁸ 误判），
// 服务端中继据此逐 PSK 试解而不会把垃圾误判为 WireGuard；探测者也无法在不破坏标签的前提下篡改。
// 握手包填充放在 AEAD **内部**（接收方先解密再按消息类型截断到定长），避免为探测填充长度
// 而暴露任何结构。只用标准库（crypto/aes + crypto/cipher + crypto/sha256），两端都不引入新依赖；
// AES-GCM 在 Apple silicon / 现代 x86 上有硬件指令，1280 B 包往返约 2 µs。
//
// 本文件是 server/internal/obfs/obfs.go 的逐字拷贝（package obfs）；三份拷贝由 docs/plan/obfs-test-vectors.json 锁死一致。
// 改动必须同步——见 clients/ios/Vendor/wireguard-apple/Sources/WireGuardKitGo/obfs.go）。
package obfs

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
)

const (
	// SaltLen 前置随机 salt 长度。
	SaltLen = 8
	// TagLen AEAD 标签长度（GCM）。
	TagLen = 16
	// Label 域分隔标签（混入 KDF 输入，避免与其它用途的 PSK 派生重合）。
	Label = "tailcoop-obfs-v1"
	// MaxHandshakePad 握手包（type 1/2/3）尾部随机填充上限。
	MaxHandshakePad = 64
	// Overhead 单包最大额外字节数（salt + tag + 握手填充）。接收缓冲需比 WG 最大包大 Overhead。
	Overhead = SaltLen + TagLen + MaxHandshakePad
	// FixedOverhead 每包固定额外字节（salt + tag）。隧道 MTU 应比出口 wg0 MTU 少 FixedOverhead。
	FixedOverhead = SaltLen + TagLen

	// saltClearBit：salt[0] 的这一位强制为 0。为将来可能的"UDP 443 与 QUIC 共端口"预留：
	// QUIC v1 所有合法包首字节的 fixed bit（0x40）恒为 1，分流规则可据此把两类流量分开。
	// 代价：salt 少 1 bit 熵（63 bit，仍然远超需要）。
	saltClearBit = 0x40
)

// WireGuard 消息类型（wireguard-go device/noise-protocol.go）与各类型定长。
const (
	TypeInitiation = 1
	TypeResponse   = 2
	TypeCookie     = 3
	TypeTransport  = 4

	LenInitiation = 148
	LenResponse   = 92
	LenCookie     = 64
)

var (
	ErrPSKLength = errors.New("obfs: psk must be 32 bytes")
	ErrTooShort  = errors.New("obfs: packet shorter than salt+tag")
	ErrBadType   = errors.New("obfs: not an obfuscated wireguard packet")
)

// Codec 一把 PSK 对应的封装/解封装器。零值不可用，用 New 构造。并发安全。
type Codec struct {
	psk [32]byte
}

// New 以 32 B PSK 构造 Codec。
func New(psk []byte) (*Codec, error) {
	if len(psk) != 32 {
		return nil, ErrPSKLength
	}
	c := &Codec{}
	copy(c.psk[:], psk)
	return c, nil
}

// PSK 返回底层 PSK（wgagent 写 uapi preshared_key 用）。
func (c *Codec) PSK() []byte { return c.psk[:] }

func (c *Codec) aead(salt []byte) (cipher.AEAD, error) {
	h := sha256.New()
	_, _ = h.Write(c.psk[:])
	_, _ = h.Write(salt)
	_, _ = h.Write([]byte(Label))
	block, err := aes.NewCipher(h.Sum(nil)[:16])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

var zeroNonce [12]byte

// Seal 封装一个 WireGuard 包：握手类（type 1/2/3）在 AEAD 内部追加 0–64 B 随机填充；传输包不加
// （WG 引擎把整个载荷交给自己的 AEAD 校验，外层不能改长度——见设计 §2.2）。返回新分配的切片；不修改 plain。
func (c *Codec) Seal(plain []byte) ([]byte, error) {
	var salt [SaltLen]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return nil, err
	}
	salt[0] &^= saltClearBit
	pad := 0
	if IsHandshake(plain) {
		var b [1]byte
		_, _ = rand.Read(b[:])
		pad = int(b[0]) % (MaxHandshakePad + 1) // 0..64（256 对 65 取模有轻微不均匀，填充长度无需均匀分布）
	}
	return c.SealDeterministic(plain, salt, pad)
}

// SealDeterministic 以指定 salt 与填充长度封装（测试钩子：三份 codec 拷贝的黄金向量靠它锁死一致性）。
// pad 只对握手包生效；传输包忽略。调用方需自己保证 salt[0] 不带预留位（此处不清零，向量才可复现）。
func (c *Codec) SealDeterministic(plain []byte, salt [SaltLen]byte, pad int) ([]byte, error) {
	if len(plain) == 0 {
		return nil, ErrTooShort
	}
	if !IsHandshake(plain) || pad < 0 || pad > MaxHandshakePad {
		pad = 0
	}
	msg := plain
	if pad > 0 {
		msg = make([]byte, len(plain)+pad)
		copy(msg, plain)
		for i := len(plain); i < len(msg); i++ { // 确定性填充：位置字节（仅测试钩子用）
			msg[i] = byte(i)
		}
	}
	out := make([]byte, SaltLen+len(msg)+TagLen)
	copy(out[:SaltLen], salt[:])
	a, err := c.aead(out[:SaltLen])
	if err != nil {
		return nil, err
	}
	a.Seal(out[SaltLen:SaltLen], zeroNonce[:], msg, nil)
	return out, nil
}

// SealedLen 返回 plain 封装后的固定长度（握手包另有 0–64 随机填充，调用方不可预知）。
func SealedLen(plainLen int) int { return SaltLen + plainLen + TagLen }

// Open 解封装、校验标签；握手包截断到该类型定长（去掉填充）。返回新分配的切片；不修改 buf。
func (c *Codec) Open(buf []byte) ([]byte, error) {
	if len(buf) < SaltLen+TagLen+1 {
		return nil, ErrTooShort
	}
	a, err := c.aead(buf[:SaltLen])
	if err != nil {
		return nil, err
	}
	plain, err := a.Open(nil, zeroNonce[:], buf[SaltLen:], nil)
	if err != nil {
		return nil, ErrBadType
	}
	if err := validate(plain); err != nil {
		return nil, err
	}
	switch plain[0] {
	case TypeInitiation:
		plain = plain[:LenInitiation]
	case TypeResponse:
		plain = plain[:LenResponse]
	case TypeCookie:
		plain = plain[:LenCookie]
	}
	return plain, nil
}

func validate(p []byte) error {
	if len(p) < 4 || p[1]|p[2]|p[3] != 0 {
		return ErrBadType
	}
	min := 0
	switch p[0] {
	case TypeInitiation:
		min = LenInitiation
	case TypeResponse:
		min = LenResponse
	case TypeCookie:
		min = LenCookie
	case TypeTransport:
		min = 32
	default:
		return ErrBadType
	}
	if len(p) < min {
		return ErrBadType
	}
	return nil
}

// IsHandshake 报告该明文 WG 包是否握手类（type 1/2/3）。
func IsHandshake(p []byte) bool {
	if len(p) == 0 {
		return false
	}
	return p[0] == TypeInitiation || p[0] == TypeResponse || p[0] == TypeCookie
}

// LooksLikeWG 报告裸字节是否长得像一个 WireGuard 包（未封装）。仅供中继的紧急明文回滚模式使用：
// 该模式下只有格式合规的明文 WG 才会被转发，随机 UDP 仍然丢弃。
func LooksLikeWG(p []byte) bool { return validate(p) == nil }

// 明文 WG 包长度上限（wireguard-go conn.MaxMessageSize；传输包 = 16 + 载荷 ≤ 65535）。
const MaxPlainLen = 65535

// MaxSealedLen 封装后最大长度。
const MaxSealedLen = MaxPlainLen + Overhead
