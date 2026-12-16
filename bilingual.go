// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// bilingual.go — 守护进程的文字，两种语言各一份。
//
// 一次 rpc 命令是一个短命进程，按 LuCI 页面随命令带来的语言作答（uilang.go）。隧道守护进程
// 不是：它常驻，失败在发生的那一刻就被写成文字——进日志、进 lastError、进对 `up` 的回答——
// 之后由一个可能是另一种语言的 rpc 进程转给页面。所以守护进程自己措辞的失败同时带着两种
// 语言，控制请求用 ctlReq.Lang 指明要哪一种（uilang.go 的 isEnglishLang）。
//
// biError 的 Error() 跟随所在进程的语言：rpc 进程里是页面的语言，守护进程里是中文（命令行
// 与日志的语言）。它因此可以直接替换 fmt.Errorf("…%s…", tr(中文, en)) 的写法。englishOf
// 取任何一个失败的英文。

// biError 是同一个失败的两种措辞；里面的 %w 两侧包的是同一个错误值。
type biError struct{ zh, en error }

// biErrf 用同一组参数把一个失败写成两种语言。参数里若是 *biError（或另一个带英文的失败），
// 英文那句里换成它的英文：包了一层的 "%w" 两种语言都对。
func biErrf(zh, en string, a ...any) *biError {
	return &biError{zh: fmt.Errorf(zh, a...), en: fmt.Errorf(en, englishArgs(a)...)}
}

func (e *biError) Error() string {
	if uiLangIsEnglish() {
		return e.en.Error()
	}
	return e.zh.Error()
}

// Unwrap 沿中文那一句往下走：两侧包的是同一个错误值，errors.Is / errors.As 与原来一致。
func (e *biError) Unwrap() error { return errors.Unwrap(e.zh) }

// English 是这个失败的英文，给指明要英文的控制请求。
func (e *biError) English() string { return e.en.Error() }

// englishText 把一段已经是英文的文字当作 error 交回给 fmt 的 %w / %v。
type englishText string

func (e englishText) Error() string { return string(e) }

// englishArgs 是英文那句的参数：其中的失败换成读起来是英文的版本。
func englishArgs(a []any) []any {
	out := make([]any, len(a))
	for i, v := range a {
		out[i] = v
		switch x := v.(type) {
		case sided:
			out[i] = englishText(x.en)
		case *biError:
			out[i] = englishText(x.English())
		default:
			err, ok := v.(error)
			if !ok || err == nil {
				continue
			}
			if en := englishOf(err); en != err.Error() {
				out[i] = englishText(en)
			}
		}
	}
	return out
}

// sided 是一个在两种语言里措辞不同的参数（一句提示、一个原因），用在 %s 的位置。
type sided struct{ zh, en string }

func (s sided) Error() string {
	if uiLangIsEnglish() {
		return s.en
	}
	return s.zh
}

// englishOf 是一个失败的英文：它自己带着英文的（biError、服务端错误的 messageEn），就是那份
// 英文；被别人用 %w 包了一层的（"wg key: …"），是那句包装文字套着里面的英文。其余的原样
// 返回——网络与系统的错误本来就是英文。
func englishOf(err error) string {
	if err == nil {
		return ""
	}
	if en, own := englishSelf(err); own {
		return en
	}
	msg := err.Error()
	for inner := errors.Unwrap(err); inner != nil; inner = errors.Unwrap(inner) {
		if en, ok := englishSelf(inner); ok {
			if zh := inner.Error(); strings.Contains(msg, zh) {
				return strings.Replace(msg, zh, en, 1)
			}
			break
		}
	}
	return msg
}

// englishSelf 是 err 自带的英文：守护进程措辞的失败、公共库措辞的失败（common 的
// bilingualError）、服务端错误的两种类型——凡是带 English() 的。
func englishSelf(err error) (string, bool) {
	if x, ok := err.(interface{ English() string }); ok {
		return x.English(), true
	}
	return "", false
}

// failure 是一个失败在两种语言里的文字：守护进程记下它（lastErr），按请求的语言交出去。
type failure struct{ zh, en string }

func failOf(err error) failure { return failure{zh: err.Error(), en: englishOf(err)} }

// text 是这个失败在请求所指语言里的文字；没有英文本时两种语言都是中文那一句。
func (f failure) text(english bool) string {
	if english && f.en != "" {
		return f.en
	}
	return f.zh
}

// ---- 最近事件 ------------------------------------------------------------------------
//
// 页面原来的「最近日志」原样显示守护进程的系统日志：那是给命令行和支持人员看的记录，中文
// 开头夹着英文的技术信息，在英文页面上就是一整块混排。守护进程因此把自己那些对用户有意义
// 的经历按两种语言各记一句（日志那一行不变，见 logf）；页面按它的语言显示这些「最近事件」。
// 只在内存里：守护进程重启后从「已启动」重新开始，完整的历史仍在日志里。

// eventsKept 是保留的事件数：足够覆盖一次排障要看的时段，也不会让每次状态请求变大。
const eventsKept = 50

// againWindow 是往回找「同一句话」的范围（条数）。只认紧挨着的那一条是不够的：重试时两句话
// 交替出现——「正在启动」「启动失败」——一张表很快就被这一对刷满。
const againWindow = 3

var events []event // 新的在前，由 mu 保护

type event struct {
	at     time.Time // 最近一次发生的时间
	zh, en string
	again  int // 同一件事又发生的次数
}

// happening 记一件事（调用方持有 mu），两种语言各一句，参数的用法同 biErrf。最近几条里有过
// 同一句话的，不另起一条：次数加一、时间换成最新的，并回到最上面——每几分钟重试一次的同一种
// 失败，在表里始终是最上面的一行和它的次数。
func happening(zh, en string, a ...any) {
	e := event{at: time.Now(), zh: fmt.Sprintf(zh, a...), en: fmt.Sprintf(en, englishArgs(a)...)}
	for i := 0; i < len(events) && i < againWindow; i++ {
		if events[i].zh == e.zh && events[i].en == e.en {
			e.again = events[i].again + 1
			copy(events[1:i+1], events[:i]) // 比它新的那几条各往下挪一格，它自己的位置让出来
			events[0] = e
			return
		}
	}
	events = append(events, event{})
	copy(events[1:], events)
	events[0] = e
	if len(events) > eventsKept {
		events = events[:eventsKept]
	}
}

// eventOut 是交给 rpc 的一条事件：时间、请求所指语言的那一句、连着的次数。
type eventOut struct {
	At    int64  `json:"at"` // Unix 秒
	Text  string `json:"text"`
	Again int    `json:"again,omitempty"`
}

// recentEvents 是最近的事件，新的在前，按请求的语言（调用方持有 mu）。
func recentEvents(english bool) []eventOut {
	out := make([]eventOut, 0, len(events))
	for _, e := range events {
		out = append(out, eventOut{At: e.at.Unix(), Text: e.text(english), Again: e.again})
	}
	return out
}

func (e event) text(english bool) string {
	if english {
		return e.en
	}
	return e.zh
}

// happeningTexts 记一件两种措辞都已写好的事（调用方持有 mu）。
func happeningTexts(zh, en string) { happening("%s", "%s", sided{zh: zh, en: en}) }

// resetEvents 是测试用的：清空记录。
func resetEvents() { events = nil }
