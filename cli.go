// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// Human CLI over SSH (root shell): thin formatting over the same functions the rpc uses.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common"
)

// cliUsage is built at run time: the login entry point and the daemon start command depend on
// the detected router platform.
func cliUsage() string {
	return `TailCoop 路由器客户端 ` + version + `（` + plat.Name() + `）

  tailcoop                       状态（同 status）
  tailcoop status                隧道状态 + 账号 + 开机自连
  tailcoop up [区域码]           连接（可选切出口区域；同时开启开机自连）
  tailcoop down                  断开（同时关闭开机自连）
  tailcoop exit [--region 码]    列出出口区域 / 切换偏好区域
  tailcoop login --email 邮箱 --code 验证码   邮箱验证码登录（也可在 Web 界面登录）
  tailcoop login --token 令牌 [--order 订单]  用账号令牌激活（备用）
  tailcoop logout                退出登录并清除设备凭据
  tailcoop usage [--days N]      流量统计
  tailcoop redeem <激活码>        兑换 Telegram 渠道购买的激活码
  tailcoop doctor                环境自检
  tailcoop logs [N]              最近 N 条日志（默认 50）
  tailcoop install [--uninstall] 安装 / 卸载开机自启（Merlin / DD-WRT：写入 /jffs）
  tailcoop version

Web 界面：` + webUIHint() + `
守护进程：` + plat.DaemonStartHint() + `
`
}

func runCLI(args []string) int {
	initLogger()
	cmd := args[0]
	rest := args[1:]
	var err error
	switch cmd {
	case "status":
		printStatusHuman()
	case "up":
		region := ""
		if len(rest) > 0 {
			region = rest[0]
		}
		st, err := callCtl(ctlReq{Op: opUp, Region: region}, 15*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, "连接失败：", err)
			if st != nil {
				fmt.Printf("状态：%s %s\n", st.State, st.LastError)
			}
			return 1
		}
		st, msg := awaitUp(45 * time.Second)
		if msg != "" || st == nil || st.State != "connected" {
			fmt.Printf("未连上：%s（开机自连已开启，会持续重试；tailcoop status 查看）\n", msg)
			return 1
		}
		fmt.Printf("已连接 · 出口 %s · 端口 %s（开机自连已开启）\n", st.Region, st.Candidate)
	case "down":
		if _, err := callCtl(ctlReq{Op: opDown}, 15*time.Second); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("已断开（开机自连已关闭）")
	case "exit":
		err = cliExit(rest, os.Stdout)
	case "login":
		err = cliLogin(rest)
	case "logout":
		_, _ = callCtl(ctlReq{Op: opDown}, 10*time.Second)
		_ = clearState()
		fmt.Println("已退出登录")
	case "usage":
		fs := flag.NewFlagSet("usage", flag.ContinueOnError)
		days := fs.Int("days", 7, "历史范围（天）")
		_ = fs.Parse(rest)
		printMap(rpcUsage(*days))
	case "redeem":
		if len(rest) == 0 {
			fmt.Fprintln(os.Stderr, "用法：tailcoop redeem <激活码>")
			return 2
		}
		s, e := loadState()
		if e != nil {
			err = e
			break
		}
		res, e := redeemAndActivate(s, rest[0])
		if e != nil {
			err = e
			break
		}
		fmt.Printf("兑换成功：%v（订单 %v，%v 天）\n", res["planId"], res["orderId"], res["durationDays"])
		if w, ok := res["warn"].(string); ok {
			fmt.Println("提示：" + w)
		}
	case "doctor":
		for _, c := range doctorChecks() {
			mark := "OK  "
			if !c.OK {
				mark = "FAIL"
			}
			fmt.Printf("%s %-18s %s\n", mark, c.Name, c.Detail)
		}
	case "logs":
		n := 50
		if len(rest) > 0 {
			fmt.Sscanf(rest[0], "%d", &n)
		}
		for _, l := range rpcLogs(n) {
			fmt.Println(l)
		}
	case "version":
		fmt.Println(version)
	case "-h", "--help", "help":
		fmt.Print(cliUsage())
	default:
		fmt.Fprintf(os.Stderr, "未知命令 %q\n\n%s", cmd, cliUsage())
		return 2
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func printStatusHuman() {
	s := buildStatus()
	if !s.LoggedIn {
		fmt.Println(plat.LoginHint())
	} else {
		fmt.Printf("账号：%s · 设备：%s · 开机自连：%s\n", s.Label, s.DeviceName, onOff(s.Enabled))
	}
	if !s.DaemonUp {
		fmt.Println("守护进程：不可达（" + plat.DaemonStartHint() + "）")
	} else if s.Tunnel != nil {
		t := s.Tunnel
		switch t.State {
		case "connected":
			fmt.Printf("隧道：已连接 · 出口 %s · 端口 %s · 握手 %ds 前 · ↓%s ↑%s · 混淆 %s\n",
				t.Region, t.Candidate, t.HandshakeAgeSec, common.FormatBytes(t.RXBytes), common.FormatBytes(t.TXBytes), onOff(t.Obfs))
		case "connecting":
			fmt.Printf("隧道：连接中 · 出口 %s · 候选 %s · 自 %s\n", t.Region, t.Candidate, t.Since)
		default:
			fmt.Println("隧道：未连接")
		}
		if t.LastError != "" {
			fmt.Println("最近错误：", t.LastError)
		}
	}
	if u := webURL(); u != "" {
		fmt.Println("Web 界面：", u, "（仅局域网可访问；请勿外泄）")
	} else if w := webStatus(); w != nil && w.Error != "" {
		fmt.Println("Web 界面：不可用：", w.Error)
	}
}

func onOff(b bool) string {
	if b {
		return "开"
	}
	return "关"
}

func cliExit(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("exit", flag.ContinueOnError)
	region := fs.String("region", "", "偏好区域码（缺省列出全部）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s, err := loadState()
	if err != nil {
		return err
	}
	if refreshExits(s) {
		_ = saveState(s)
	}
	if *region == "" {
		if len(s.Exits) == 0 {
			fmt.Fprintln(w, "服务端未下发多地域出口（单节点模式）")
			return nil
		}
		fmt.Fprintln(w, "可用出口：")
		for _, r := range regionsOf(s) {
			mark := "  "
			if r.Current {
				mark = "* "
			}
			fmt.Fprintf(w, "%s%s — %s\n", mark, r.Code, r.Label)
		}
		fmt.Fprintln(w, "切换：tailcoop exit --region <区域码>（运行中会立即重连）")
		return nil
	}
	if !s.regionAllowed(*region) {
		return fmt.Errorf("区域 %q 不在服务端下发的出口列表中", *region)
	}
	s.PreferredRegion = *region
	if err := saveState(s); err != nil {
		return err
	}
	prev := ""
	if t := buildStatus().Tunnel; t != nil && t.State != "stopped" {
		prev = t.Since
		if _, err := callCtl(ctlReq{Op: opUp, Region: *region}, 15*time.Second); err != nil {
			return err
		}
		st, msg := awaitUpSince(prev, 45*time.Second)
		if st == nil || st.State != "connected" {
			return fmt.Errorf("已记录偏好区域 %s，但还没有连上：%s（守护进程会持续重试，tailcoop status 查看）", *region, msg)
		}
		fmt.Fprintf(w, "已切换到 %s 并重连（出口 %s）\n", *region, st.Region)
		return nil
	}
	fmt.Fprintf(w, "已记录偏好区域 %s（下次 tailcoop up 生效）\n", *region)
	return nil
}

func cliLogin(args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	svc := fs.String("svc", "", "业务后端地址（默认 "+common.DefaultControlURL+"）")
	email := fs.String("email", "", "邮箱")
	code := fs.String("code", "", "邮件验证码")
	token := fs.String("token", "", "账号令牌（备用）")
	order := fs.String("order", "", "订单号（留空 = 账号当前套餐，没有则为免费档）")
	accept := fs.Bool("accept-terms", false, "已阅读并同意服务条款 / 隐私政策 / 退款政策")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *token != "" {
		if _, err := activateAndSave(*svc, *token, "token", *order, *accept, ""); err != nil {
			return err
		}
		fmt.Println("已激活，tailcoop up 连接")
		return nil
	}
	if *email == "" || *code == "" {
		return errors.New("需要 --email 与 --code（先请求验证码：tailcoop rpc login-email-request '{\"email\":\"…\",\"acceptTerms\":true}'）")
	}
	s, _ := loadState()
	if s == nil {
		s = &State{}
	}
	s.ensureDevice()
	tok, _, err := emailVerify(*svc, *email, *code, s.DeviceID)
	if err != nil {
		return err
	}
	if _, err := activateAndSave(*svc, tok, *email, *order, *accept, s.DeviceID); err != nil {
		return err
	}
	fmt.Println("登录成功，tailcoop up 连接")
	return nil
}

// printMap renders an rpc result as key: value lines (nested arrays shown as JSON).
func printMap(v any) {
	m, ok := v.(map[string]any)
	if !ok {
		fmt.Println(v)
		return
	}
	if ok, _ := m["ok"].(bool); !ok {
		fmt.Println("失败：", m["error"])
		return
	}
	keys := []string{"line", "planId", "usedBytes", "quotaBytes", "cycleStart", "cycleEnd", "devices", "history"}
	for _, k := range keys {
		if val, ok := m[k]; ok {
			switch x := val.(type) {
			case float64:
				if k == "usedBytes" || k == "quotaBytes" {
					fmt.Printf("%-10s %s\n", k, common.FormatBytes(int64(x)))
				} else {
					fmt.Printf("%-10s %v\n", k, x)
				}
			default:
				if s := strings.TrimSpace(fmt.Sprint(x)); s != "" && s != "[]" {
					fmt.Printf("%-10s %s\n", k, s)
				}
			}
		}
	}
}
