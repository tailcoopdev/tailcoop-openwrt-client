// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

// bilingual.go — 公共库自己措辞的失败，带一份英文（2026-12-16，路由器页面双语）。
//
// 公共库被各个平台的客户端共用，它们显示的一直是 Error() 里的中文：这里不改那一个字。
// 英文只在有人来要的时候给——实现了 English() 的失败，路由器英文页面取英文，其余调用方
// 照旧只看 Error()。被包着的原因（%w 的那一层）原样保留，errors.Is / errors.As 不受影响。

// englishText 是一个失败的英文：它自己带着英文的（APIError、wgconfig.ErrServer、这里的
// bilingualError），就是那份；否则就是它本来的文字——网络与系统的错误本来就是英文。
func englishText(err error) string {
	if err == nil {
		return ""
	}
	if b, ok := err.(interface{ English() string }); ok {
		return b.English()
	}
	return err.Error()
}

// bilingualError 是公共库措辞的一个失败：Error() 是一直显示的中文，English() 是同一句话的
// 英文。err 是被包着的原因，没有就是 nil。
type bilingualError struct {
	zh, en string
	err    error
}

func (e *bilingualError) Error() string   { return e.zh }
func (e *bilingualError) English() string { return e.en }
func (e *bilingualError) Unwrap() error   { return e.err }

// bilingualErr 是 fmt.Errorf("%s: %w", zh, err) 的双语版：中文一句、英文一句，包着同一个原因。
func bilingualErr(zh, en string, err error) error {
	return &bilingualError{zh: zh + ": " + err.Error(), en: en + ": " + englishText(err), err: err}
}

// bilingualText 是 errors.New 的双语版：没有原因的一句话，两种语言。
func bilingualText(zh, en string) error {
	return &bilingualError{zh: zh, en: en}
}
