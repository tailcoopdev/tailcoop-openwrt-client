// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

// Logf 进度/诊断日志回调（各平台 main 决定输出到控制台、滚动日志或 logcat）。
type Logf func(format string, args ...any)
