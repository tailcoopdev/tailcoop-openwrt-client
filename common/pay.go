// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Plan 是套餐目录项（P4.0c，服务端 /pay/plans 下发）。
// 2026-11-23：name/nameCn/quotaBytes 由服务端统一下发，各端展示不得再自行按天数硬编码套餐名。
type Plan struct {
	PlanID       string `json:"planId"`
	Name         string `json:"name"`
	NameCN       string `json:"nameCn"`
	PriceCents   int64  `json:"priceCents"`
	Currency     string `json:"currency"`
	DurationDays int    `json:"durationDays"`
	QuotaBytes   int64  `json:"quotaBytes"`
}

// DisplayName 展示名：服务端 nameCn → name → planId（旧服务端兼容回退）。
func (p Plan) DisplayName() string { return p.DisplayNameIn(false) }

// DisplayNameIn 是调用方所用语言下的展示名：英文取服务端 name → nameCn → planId，中文即
// DisplayName。两种名字都由服务端下发（2026-11-23），各端不自行硬编码。
func (p Plan) DisplayNameIn(english bool) string {
	if english && p.Name != "" {
		return p.Name
	}
	if p.NameCN != "" {
		return p.NameCN
	}
	if p.Name != "" {
		return p.Name
	}
	return p.PlanID
}

// FormatPrice 全平台统一价格展示：USD → $x[.xx]，CNY → ¥x[.xx]，其他 → x.xx CUR。
func FormatPrice(cents int64, currency string) string {
	symbol := ""
	switch strings.ToUpper(currency) {
	case "USD":
		symbol = "$"
	case "CNY", "RMB":
		symbol = "¥"
	}
	if cents%100 == 0 {
		if symbol != "" {
			return fmt.Sprintf("%s%d", symbol, cents/100)
		}
		return fmt.Sprintf("%d %s", cents/100, currency)
	}
	if symbol != "" {
		return fmt.Sprintf("%s%.2f", symbol, float64(cents)/100)
	}
	return fmt.Sprintf("%.2f %s", float64(cents)/100, currency)
}

// QuotaLabel 配额人类可读（GB；<1GB 显示 MB；0 = 不限 → 空）。
func (p Plan) QuotaLabel() string {
	b := p.QuotaBytes
	switch {
	case b <= 0:
		return ""
	case b < 1<<30:
		return fmt.Sprintf("%dMB", b>>20)
	default:
		return fmt.Sprintf("%gGB", float64(b)/(1<<30))
	}
}

// QuotaSuffix 配额后缀「（100GB）」，无配额则空。各端列表行统一用它。
func (p Plan) QuotaSuffix() string {
	if q := p.QuotaLabel(); q != "" {
		return "（" + q + "）"
	}
	return ""
}

// Purchasable 过滤掉免费档（PriceCents==0）：免费档激活无需订单，走支付渠道必失败；各端购买列表统一先过此函数。
func Purchasable(plans []Plan) []Plan {
	out := make([]Plan, 0, len(plans))
	for _, p := range plans {
		if p.PriceCents > 0 {
			out = append(out, p)
		}
	}
	return out
}

// FindPlan 目录中按 ID 找套餐。
func FindPlan(plans []Plan, id string) (Plan, bool) {
	for _, p := range plans {
		if p.PlanID == id {
			return p, true
		}
	}
	return Plan{}, false
}

// payRequest 构造带 Bearer 的 GET/POST 请求（FetchPlans / Redeem / FetchPayConfig 共用）。
func payRequest(svcBase, path, token string) (*http.Request, error) {
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(svcBase, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return req, nil
}

func decodePayBody(resp *http.Response, out any) error {
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return err
	}
	return nil
}

// FetchPlans 拉取套餐目录（GET /pay/plans）。
func FetchPlans(svcBase, token string) ([]Plan, error) {
	req, err := payRequest(svcBase, "/pay/plans", token)
	if err != nil {
		return nil, err
	}
	var wrapper struct {
		Plans []Plan `json:"plans"`
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, bilingualErr("套餐拉取失败", "plans could not be read", err)
	}
	if err := decodePayBody(resp, &wrapper); err != nil {
		return nil, err
	}
	return wrapper.Plans, nil
}

// ---- Telegram 销售闭环（2026-11-27）：升级页配置 + 激活码兑换 ----

// PayConfig 来自 GET /pay/config：客户端升级页据此展示「加入 Telegram 群组」与「输入激活码」。
type PayConfig struct {
	RedeemEnabled bool   `json:"redeemEnabled"`
	BillingMode   string `json:"billingMode"`
	Telegram      struct {
		Enabled      bool     `json:"enabled"`
		GroupURL     string   `json:"groupUrl"`
		BotUsername  string   `json:"botUsername"`
		PaymentNote  string   `json:"paymentNote"`
		Methods      []string `json:"methods"`
		OrderTtlMins int      `json:"orderTtlMins"`
	} `json:"telegram"`
}

// FetchPayConfig 拉取销售配置（Bearer）。老服务端无此端点时返回错误，调用方可回退到内置文案。
func FetchPayConfig(svcBase, token string) (*PayConfig, error) {
	req, err := payRequest(svcBase, "/pay/config", token)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return nil, bilingualErr("购买配置拉取失败", "purchase settings could not be read", err)
	}
	var cfg PayConfig
	if err := decodePayBody(resp, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// RedeemResult 兑换成功：orderId 用于随后的 activate。
type RedeemResult struct {
	OrderID      string    `json:"orderId"`
	PlanID       string    `json:"planId"`
	DurationDays int       `json:"durationDays"`
	StartAt      time.Time `json:"startAt"`
}

// Redeem 兑换激活码（POST /pay/redeem {code}）。失败时错误信息取服务端 message（无效/已使用/限速）。
func Redeem(svcBase, token, code string) (*RedeemResult, error) {
	payload, _ := json.Marshal(map[string]string{"code": strings.TrimSpace(code)})
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(svcBase, "/")+"/pay/redeem", strings.NewReader(string(payload)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return nil, bilingualErr("激活请求失败", "activation request failed", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		if e.Error.Message != "" {
			return nil, fmt.Errorf("%s", e.Error.Message)
		}
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var out RedeemResult
	if err := json.Unmarshal(body, &out); err != nil || out.OrderID == "" {
		return nil, bilingualText("服务端未返回订单号", "the service returned no order number")
	}
	return &out, nil
}

// BuyURL is where a client sends the user to buy: straight into the order flow in the
// bot's private chat (the link the group's own button opens), or the group when no bot
// username is configured. Empty = nothing configured.
func BuyURL(cfg *PayConfig) string {
	if cfg == nil {
		return ""
	}
	if cfg.Telegram.BotUsername != "" {
		return "https://t.me/" + cfg.Telegram.BotUsername + "?start=buy"
	}
	return cfg.Telegram.GroupURL
}

// BuyGuide 桌面端 buy 命令的购买指引（Telegram 群组 → @机器人 下单 → 扫码转账 → 激活码）。cfg 为 nil 时给通用提示。
func BuyGuide(cfg *PayConfig) string {
	var sb strings.Builder
	sb.WriteString("购买步骤：\n  1. 加入 Telegram 群组（下方链接）\n  2. 群内发送 /buy 或 @机器人 开始下单，选择套餐与支付方式\n  3. 按二维码转账（支付宝 / 微信 / PayPal / USDT）\n  4. 管理员确认后，激活码会通过 Telegram 私聊发给你\n  5. 回到这里输入激活码即可开通\n")
	if cfg != nil {
		if cfg.Telegram.GroupURL != "" {
			sb.WriteString("\n群组链接：" + cfg.Telegram.GroupURL + "\n")
		}
		if cfg.Telegram.BotUsername != "" {
			sb.WriteString("机器人：@" + cfg.Telegram.BotUsername + "\n")
		}
		if len(cfg.Telegram.Methods) > 0 {
			sb.WriteString("支付方式：" + strings.Join(cfg.Telegram.Methods, " / ") + "\n")
		}
		if cfg.Telegram.GroupURL == "" {
			sb.WriteString("购买链接暂未配置，请联系客服。\n")
		}
	}
	return sb.String()
}
