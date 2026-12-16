// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

// Package wgconfig 解析服务端 /vpn/wg/config 下发的 WireGuard 配置（Android / Windows / Linux 共用），
// 生成客户端密钥对，并拼出 wireguard-go 的 uapi 文本。对应 Apple 端 Swift 在 PacketTunnelProvider 里做的事。
//
// 服务端字段（server/wg.go ConfigFor）：interface{address,dns[]}、peer{publicKey,endpoint,endpoints[],allowedIPs[],
// persistentKeepalive,presharedKey|null}、mtu、obfs、region、regionCode。obfs=false 时不带 PSK，客户端透传明文。
package wgconfig

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common"
	"github.com/tailcoopdev/tailcoop-openwrt-client/common/wgbind"
)

// Config /vpn/wg/config 响应（只取数据面需要的字段）。
type Config struct {
	Interface struct {
		Address string   `json:"address"`
		DNS     []string `json:"dns"`
	} `json:"interface"`
	Peer struct {
		PublicKey           string   `json:"publicKey"`
		Endpoint            string   `json:"endpoint"`
		Endpoints           []string `json:"endpoints"`
		AllowedIPs          []string `json:"allowedIPs"`
		PersistentKeepalive int      `json:"persistentKeepalive"`
		PresharedKey        string   `json:"presharedKey"`
	} `json:"peer"`
	MTU        int    `json:"mtu"`
	Obfs       bool   `json:"obfs"`
	Region     string `json:"region"`
	RegionCode string `json:"regionCode"`
}

var ErrInvalid = errors.New("wgconfig: invalid config")

// Parse 解析并做最小校验：地址、对端公钥必有；obfs=true 时 PSK 必须是 32 B base64。
func Parse(b []byte) (*Config, error) {
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if c.Interface.Address == "" || c.Peer.PublicKey == "" {
		return nil, fmt.Errorf("%w: missing address/publicKey", ErrInvalid)
	}
	if len(c.Peer.AllowedIPs) == 0 {
		c.Peer.AllowedIPs = []string{"0.0.0.0/0", "::/0"}
	}
	if c.Obfs {
		psk, err := c.ObfsPSK()
		if err != nil {
			return nil, err
		}
		if psk == nil {
			return nil, fmt.Errorf("%w: obfs=true but presharedKey missing", ErrInvalid)
		}
	}
	if c.MTU <= 0 {
		c.MTU = 1280
	}
	return &c, nil
}

// ObfsPSK 返回 32 B 混淆密钥；obfs=false 或缺失返回 nil。
func (c *Config) ObfsPSK() ([]byte, error) {
	if !c.Obfs || c.Peer.PresharedKey == "" {
		return nil, nil
	}
	b, err := base64.StdEncoding.DecodeString(c.Peer.PresharedKey)
	if err != nil || len(b) != 32 {
		return nil, fmt.Errorf("%w: presharedKey must be 32 B base64", ErrInvalid)
	}
	return b, nil
}

// CandidateEndpoints 候选端口列表（服务端顺序）；缺省 [endpoint]。
func (c *Config) CandidateEndpoints() []string {
	if len(c.Peer.Endpoints) > 0 {
		return c.Peer.Endpoints
	}
	if c.Peer.Endpoint != "" {
		return []string{c.Peer.Endpoint}
	}
	return nil
}

// Keypair 客户端 X25519 密钥对（base64，与 wg 工具/服务端 validWGKey 同口径）。
type Keypair struct {
	Private string
	Public  string
	priv    []byte
}

// GenKey 生成密钥对。
func GenKey() (Keypair, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return Keypair{}, err
	}
	return FromPrivateBytes(raw[:])
}

// FromPrivateBytes 从 32 B 私钥恢复密钥对（持久化后重启用）。
func FromPrivateBytes(b []byte) (Keypair, error) {
	if len(b) != 32 {
		return Keypair{}, fmt.Errorf("%w: private key must be 32 B", ErrInvalid)
	}
	priv, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		return Keypair{}, err
	}
	pub := priv.PublicKey().Bytes()
	return Keypair{Private: base64.StdEncoding.EncodeToString(b), Public: base64.StdEncoding.EncodeToString(pub), priv: b}, nil
}

// PrivateBytes 32 B 原始私钥（持久化用）。
func (k Keypair) PrivateBytes() []byte { return k.priv }

// UAPI 拼出 wireguard-go IpcSet 文本。obfs=false 时不写 preshared_key（服务端没配内层 PSK）。
// endpoint 只写第一个候选（引擎自己的 endpoint）；obfs 开启时实际发送目的由 wgbind 按候选列表决定。
func (c *Config) UAPI(kp Keypair) (string, error) {
	if kp.priv == nil {
		return "", fmt.Errorf("%w: no private key", ErrInvalid)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "private_key=%s\n", hex.EncodeToString(kp.priv))
	fmt.Fprintf(&sb, "listen_port=0\n")
	// 顺序：先 endpoint，再 allowed_ip/keepalive（keepalive 会立刻触发握手，此时 endpoint 必须已知），最后 preshared_key
	if eps := c.CandidateEndpoints(); len(eps) > 0 {
		// uapi 的 endpoint 必须是 IP:port：服务端下发的是域名，这里先解析
		// （此时隧道未起，DNS 走物理网卡）。
		//
		// 解析失败**必须报错**：早先的实现静默跳过 endpoint，注释说「wgbind 的候选列表会在
		// 首个握手包时自行解析」——但那是死路：wireguard-go 没有 endpoint 就连第一个包都
		// 发不出去（日志 "no known endpoint for peer"），45 秒后只看到「握手超时」，
		// 完全看不出是 DNS 没解析出来（2026-12-01 真机踩到）。
		var lastErr error
		for attempt := 0; attempt < 3; attempt++ {
			if ip := wgbind.ResolveHostPort(eps[0]); ip != "" {
				fmt.Fprintf(&sb, "public_key=%s\nendpoint=%s\n", pubHex(c.Peer.PublicKey), ip)
				lastErr = nil
				break
			}
			lastErr = fmt.Errorf("无法解析 endpoint %q", eps[0])
			if attempt < 2 {
				time.Sleep(500 * time.Millisecond) // 瞬时 DNS 抖动不该直接判死
			}
		}
		if lastErr != nil {
			return "", fmt.Errorf("%w: %v（请检查 DNS 或网络）", ErrInvalid, lastErr)
		}
	}
	for _, ip := range c.Peer.AllowedIPs {
		fmt.Fprintf(&sb, "public_key=%s\nallowed_ip=%s\n", pubHex(c.Peer.PublicKey), ip)
	}
	fmt.Fprintf(&sb, "public_key=%s\npersistent_keepalive_interval=%d\n", pubHex(c.Peer.PublicKey), c.Peer.PersistentKeepalive)
	if psk, _ := c.ObfsPSK(); psk != nil {
		// UAPI 的 preshared_key 与 public_key 同为小写 hex（wireguard-go FromHex 内部 hex.DecodeString）
		fmt.Fprintf(&sb, "public_key=%s\npreshared_key=%s\n", pubHex(c.Peer.PublicKey), hex.EncodeToString(psk))
	}
	return sb.String(), nil
}

// pubHex base64 公钥 → uapi 小写 hex（非法则原样返回，由 IpcSet 报错）。
func pubHex(b64 string) string {
	if b, err := base64.StdEncoding.DecodeString(b64); err == nil && len(b) == 32 {
		return hex.EncodeToString(b)
	}
	return b64
}

// ---- 密钥持久化与配置获取（Linux/Windows 共用；Android 在 mobile 包内有同款）----

// EnsureKey 读 path 处的 32 B 私钥（0600），没有则生成并写盘。
func EnsureKey(path string) (Keypair, error) {
	if b, err := os.ReadFile(path); err == nil {
		if kp, err := FromPrivateBytes(b); err == nil {
			return kp, nil
		}
	}
	kp, err := GenKey()
	if err != nil {
		return kp, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return kp, err
	}
	if err := os.WriteFile(path, kp.PrivateBytes(), 0o600); err != nil {
		return kp, err
	}
	return kp, nil
}

// ErrServer 服务端非 200：Error 码（如 DEVICE_LIMIT）+ 用户可读 message（中文）。
// MessageEN 是服务端随 message 给出的英文说明（i18n，2026-12-16；老服务端没有，为空）。
type ErrServer struct{ Code, Message, MessageEN string }

func (e *ErrServer) Error() string {
	if e.Code != "" {
		return e.Code + ": " + e.Message
	}
	return e.Message
}

// English 是这个失败的英文：服务端给了英文说明就用它，没有则与 Error() 相同——英文页面
// 宁可显示服务端的中文原话，也不替它猜一句。
func (e *ErrServer) English() string {
	if e.MessageEN == "" {
		return e.Error()
	}
	if e.Code != "" {
		return e.Code + ": " + e.MessageEN
	}
	return e.MessageEN
}

// Fetch POST {apiBase}/vpn/wg/config（Bearer g_ 会话）。platform 取 android/ios/macos/windows/linux。
// 非 200 时返回 *ErrServer（保留服务端 error/message，409 DEVICE_LIMIT 等由调用方展示）。
func Fetch(apiBase, token, pubB64, deviceID, region, platform string) (*Config, json.RawMessage, error) {
	if apiBase == "" || token == "" {
		return nil, nil, fmt.Errorf("%w: apiBase/token missing", ErrInvalid)
	}
	body, _ := json.Marshal(map[string]string{"publicKey": pubB64, "deviceId": deviceID, "platform": platform, "region": region})
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(apiBase, "/")+"/vpn/wg/config", bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		return nil, nil, fmt.Errorf("wg config: dial: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		// 服务端有两种错误体：统一信封 {"error":{"code","message","details"}}（大多数端点）
		// 与扁平 {"error":"CODE","message":"..."}。只认后者会把真实原因吞成「HTTP 403」，
		// 排查时完全看不出是 DEVICE_REVOKED 还是别的原因（2026-12-01 真机踩到）。
		var flat struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &flat)
		code, msg, msgEn := flat.Error, flat.Message, ""
		if code == "" || msg == "" {
			var env struct {
				Error struct {
					Code      string `json:"code"`
					Message   string `json:"message"`
					MessageEN string `json:"messageEn"`
				} `json:"error"`
			}
			if json.Unmarshal(raw, &env) == nil {
				msgEn = env.Error.MessageEN
				if env.Error.Code != "" {
					code = env.Error.Code
				}
				if env.Error.Message != "" {
					msg = msgOr(msg, env.Error.Message)
				}
			}
		}
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return nil, nil, &ErrServer{Code: code, Message: msg, MessageEN: msgEn}
	}
	cfg, err := Parse(raw)
	if err != nil {
		return nil, nil, err
	}
	return cfg, raw, nil
}

// Region /vpn/wg/regions 的一个出口区域。
type Region struct {
	Code    string `json:"region"`
	Label   string `json:"label"`
	LabelEN string `json:"labelEn,omitempty"` // 英文展示名（i18n，2026-12-16；服务端没给则为空）
	Default bool   `json:"-"`                 // 是否服务端默认
}

// FetchRegions GET {apiBase}/vpn/wg/regions（Bearer g_ 会话）→ 按服务端顺序。
func FetchRegions(apiBase, token string) ([]Region, error) {
	if apiBase == "" || token == "" {
		return nil, fmt.Errorf("%w: apiBase/token missing", ErrInvalid)
	}
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(apiBase, "/")+"/vpn/wg/regions", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("wg regions: dial: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct{ Message string } `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return nil, &ErrServer{Code: "HTTP", Message: fmt.Sprintf("%d %s", resp.StatusCode, e.Error.Message)}
	}
	var out struct {
		Regions []struct {
			Region  string `json:"region"`
			Label   string `json:"label"`
			LabelEN string `json:"labelEn"`
			Default string `json:"default"` // 服务端 boolStr → "true"/"false"
		} `json:"regions"`
		Default string `json:"default"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	rs := make([]Region, 0, len(out.Regions))
	for _, r := range out.Regions {
		rs = append(rs, Region{Code: r.Region, Label: r.Label, LabelEN: r.LabelEN, Default: r.Default == "true" || r.Region == out.Default})
	}
	return rs, nil
}

// ExitCandidates is the exit list a WireGuard-data-plane client offers in its region selector:
// the live /vpn/wg/regions list, i.e. the same source /vpn/wg/config takes a region code from.
//
// clientConfig.exits (the legacy argument) is what is left of the headscale-era exit mapping and
// can be shorter than the WireGuard deployment: on production the router was handed 2 exits for 6
// regions (2026-12-11), and once stored that short list also gated region switching down to those
// 2. It is returned unchanged only while the region list cannot be read, so a client keeps the
// list it had when the control plane is unreachable.
func ExitCandidates(apiBase, token string, legacy []common.ExitEntry) []common.ExitEntry {
	rs, err := FetchRegions(apiBase, token)
	if err != nil || len(rs) == 0 {
		return legacy
	}
	out := make([]common.ExitEntry, 0, len(rs))
	for _, r := range rs {
		out = append(out, common.ExitEntry{Region: r.Code, Label: r.Label, LabelEN: r.LabelEN})
	}
	return out
}

// msgOr 优先保留非空的自定义文案。
func msgOr(cur, next string) string {
	if cur != "" {
		return cur
	}
	return next
}
