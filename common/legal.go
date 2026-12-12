// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import "strings"

// LegalConsentText 首启同意对话框正文（桌面 GUI 用）：三条法务链接 + 一句话口径。svc 为业务后端地址。
func LegalConsentText(svc string) string {
	svc = strings.TrimSuffix(svc, "/")
	return "使用 TailCoop 前，请阅读并同意以下条款（数字商品不支持退款；我们只收集提供服务所必需的最少信息）：\n\n" +
		"服务条款：" + svc + "/pay/terms\n" +
		"隐私政策：" + svc + "/pay/privacy\n" +
		"退款政策：" + svc + "/pay/refund\n\n点击「是」表示你已阅读并同意；点击「否」退出程序。"
}
