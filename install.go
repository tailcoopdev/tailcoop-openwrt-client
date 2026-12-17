// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

// `tailcoop install` — self-install on router firmwares without a package manager:
//
//	ASUSWrt-Merlin  binary + launcher in /jffs/tailcoop, boot hook /jffs/scripts/nat-start
//	               (needs "JFFS custom scripts" enabled in Administration → System).
//	DD-WRT          binary + launcher in /jffs/tailcoop, boot hook
//	               /jffs/etc/config/tailcoop.startup (needs JFFS support enabled).
//	Padavan (老毛子) binary + launcher in /etc/storage/tailcoop, boot hook
//	               /etc/storage/started_script.sh (run by the firmware once the system is up).
//	linux           prints how to run the daemon (systemd is the admin's choice).
//
// Everything is idempotent and reversible with `tailcoop install --uninstall` (state is kept).

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	beginMarker   = "# >>> tailcoop >>>"
	endMarker     = "# <<< tailcoop <<<"
	daemonLogName = "daemon.log"
)

// pidFile is where the launcher notes the daemon's pid (/var/run is a RAM disk: it starts
// empty after a reboot). A variable only so that tests can point it somewhere else.
var pidFile = "/var/run/tailcoop/tunneld.pid"

// bootHook is where a firmware runs user startup scripts.
type bootHook struct {
	path, dir, hook string
	// nvram names an nvram variable holding a startup script (DD-WRT's rc_startup =
	// Administration → Commands → Startup). The real DD-WRT x86 r59346 image (QEMU e2e)
	// never ran /jffs/etc/config/*.startup, but always ran rc_startup — so the file hook is
	// kept as a best effort and the nvram hook is what actually boots the daemon.
	nvram string
}

// firmwareLayout describes the self-install targets of a firmware flavour.
type firmwareLayout struct {
	// persistent root that survives reboot (JFFS / /etc/storage / Entware /opt)
	root string
	// install hint when the root is missing
	rootHint string
	// boot hook (empty: no hook mechanism, Linux boxes manage their own service)
	hook bootHook
	// extra hints printed after a successful install
	postHint string
	// standaloneHook: the hook file is OURS alone (an Entware-style init script), so install
	// writes it whole and uninstall deletes it — instead of a marked block in a shared file.
	standaloneHook bool
	// rcVar: the hook is a FreeBSD rc.d script enabled through this rc.conf variable
	// (sysrc in rcConfLocal); empty = no service registration.
	rcVar string
	// syncAfter: the hook lives on a filesystem that loses unsynced writes on reset (VyOS
	// /config overlay) — run sync(1) after touching it.
	syncAfter bool
}

func layoutFor(flavor string) firmwareLayout {
	switch flavor {
	case "merlin":
		return firmwareLayout{
			root:     "/jffs",
			rootHint: "请在 系统管理 → 系统设置 中启用 JFFS 自定义脚本与配置（Enable JFFS custom scripts and configs）",
			hook:     bootHook{"/jffs/scripts/nat-start", "/jffs/scripts", "", ""},
			postHint: "若开机未自动启动：确认「Enable JFFS custom scripts and configs」已开启。",
		}
	case "ddwrt":
		return firmwareLayout{
			root:     "/jffs",
			rootHint: "请在 管理 → 管理 中启用 JFFS2 支持",
			hook:     bootHook{"/jffs/etc/config/tailcoop.startup", "/jffs/etc/config", "", "rc_startup"},
			postHint: "开机自启写在 nvram rc_startup（管理 → 命令 → 启动）；若开机未自动启动，请确认启动命令里的 tailcoop 行还在。",
		}
	case "padavan":
		return firmwareLayout{
			root:     "/etc/storage",
			rootHint: "未找到 /etc/storage：请确认是 Padavan（老毛子）固件",
			hook:     bootHook{"/etc/storage/started_script.sh", "/etc/storage", "", ""},
			postHint: "固件升级时 /etc/storage 会被保留；若被重置，请重新执行 tailcoop install。",
		}
	case "tomato": // FreshTomato (Tomato by Shibby lineage), incl. the x86_64 Tomato64 build
		return firmwareLayout{
			root:     "/jffs",
			rootHint: "FreshTomato：请先在 系统管理 → 系统设置 启用 JFFS 分区（Enable JFFS / Format JFFS at next boot）",
			hook:     bootHook{"/jffs/scripts/wan-start", "/jffs/scripts", "", "script_init"},
			postHint: "开机自启写在 nvram script_init（系统管理 → 脚本 → 初始化；Tomato64 固件只跑这个，/jffs/scripts 不会被调用）；若开机未自动启动，请确认「初始化」脚本里的 tailcoop 块还在。",
		}
	case "keenetic": // Keenetic OS with the OPKG (Entware) component
		return firmwareLayout{
			root:           "/opt",
			rootHint:       "未找到 /opt：请先在 Keenetic 上安装 OPKG（Entware）组件并插入 USB 存储（/opt 在 USB 上）",
			hook:           bootHook{"/opt/etc/init.d/S99tailcoop", "/opt/etc/init.d", "", ""},
			postHint:       "Keenetic：路由器 DNS 不会自动切到隧道，请在 Web 界面把上游 DNS 指向隧道 DNS（见 docs/router-platforms.md）。",
			standaloneHook: true,
		}
	case "vyos": // VyOS 1.5 / rolling: post-config boot script on the persistent /config overlay
		return firmwareLayout{
			root:      "/config",
			rootHint:  "未找到 /config：请确认是 VyOS 系统（安装到盘上，不是 live ISO）",
			hook:      bootHook{"/config/scripts/vyos-postconfig-bootup.script", "/config/scripts", "", ""},
			postHint:  "开机自启写在 /config/scripts/vyos-postconfig-bootup.script（系统就绪后以 root 执行）；固件升级会保留 /config。写入后请勿立即断电（install 已执行 sync）。",
			syncAfter: true,
		}
	case "opnsense": // OPNsense: rc.d service, enabled in /etc/rc.conf.local
		return firmwareLayout{
			root:           "/usr/local",
			rootHint:       "未找到 /usr/local：请确认是 OPNsense 系统",
			hook:           bootHook{opnRCD, "/usr/local/etc/rc.d", "", ""},
			postHint:       "开机自启：rc.d tailcoop（/etc/rc.conf.local 里 tailcoop_enable=YES）。OPNsense 升级固件后请重新执行 tailcoop install（/usr/local 可能被替换）。",
			standaloneHook: true,
			rcVar:          "tailcoop_enable",
		}
	}
	return firmwareLayout{root: "/etc", rootHint: "", hook: bootHook{}}
}

var (
	installDir  string
	startScript string
)

func init() {
	// plat is detected in platform.go (package-level var, initialised before this init runs
	// because Go initialises package-level variables in dependency order: plat is a dependency).
	l := layoutFor(plat.Name())
	installDir = filepath.Join(l.root, "tailcoop")
	startScript = filepath.Join(installDir, "start.sh")
}

// daemonLogFile is where the daemon keeps a plain-file log copy (Merlin/DD-WRT/Padavan have
// no logread); on OpenWrt syslogd/logread already covers it, so the copy is skipped there.
func daemonLogFile() string {
	if plat.Name() == "openwrt" {
		return filepath.Join(os.TempDir(), "tailcoop-daemon.log") // rpcLogs reads logread there; only a fallback
	}
	return filepath.Join(stateDir(), daemonLogName)
}

// openDaemonLogFile returns a writer for the file log copy, or nil when unavailable.
func openDaemonLogFile() *os.File {
	p := daemonLogFile()
	if plat.Name() == "openwrt" {
		return nil // syslog (logread) is the log source; avoid a second copy in RAM
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil
	}
	// keep the file bounded: restart it past ~1 MB (simple rotation, no rename games on jffs)
	if st, err := f.Stat(); err == nil && st.Size() > 1<<20 {
		_ = f.Close()
		_ = os.Remove(p)
		f, err = os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return nil
		}
	}
	return f
}

func runInstall(args []string) int {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	uninstall := fs.Bool("uninstall", false, "remove the installed files and boot hook")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if plat.Name() == "openwrt" {
		if !*uninstall {
			fmt.Println("OpenWrt：请安装 ipk（/etc/init.d/tailcoop 已随包提供），无需 tailcoop install")
			return 1
		}
		// opkg/apk own the files; this undoes what the daemon set up on the box (the package's
		// prerm goes the same way through the service stop) and removes the runtime leftovers.
		if err := openwrtUninstall(); err != nil {
			fmt.Fprintln(os.Stderr, "卸载未完全完成：", err)
			return 1
		}
		fmt.Printf("已停止守护进程并拆除路由 / DNS / 防火墙区，开机自启已移除；登录态与 %s 保留（重装可恢复）。软件包文件请用 opkg remove tailcoop（apk 版：apk del tailcoop）卸载\n", stateDir())
		return 0
	}
	l := layoutFor(plat.Name())
	if *uninstall {
		if err := uninstallSelf(l); err != nil {
			fmt.Fprintln(os.Stderr, "卸载未完全完成：", err)
			return 1
		}
		fmt.Printf("已卸载开机自启与程序文件（登录态与 %s 保留）\n", filepath.Join(stateDir(), stateFile))
		return 0
	}
	if st, err := os.Stat(l.root); err != nil || !st.IsDir() {
		fmt.Fprintf(os.Stderr, "%s：未找到 %s（%s）\n", plat.Name(), l.root, l.rootHint)
		return 1
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "创建目录失败：", err)
		return 1
	}
	dst := filepath.Join(installDir, "tailcoop")
	if err := installBinary(self, dst); err != nil {
		fmt.Fprintln(os.Stderr, "复制程序失败：", err)
		return 1
	}
	if _, err := os.Stat(dst); err != nil {
		fmt.Fprintln(os.Stderr, "复制程序失败：", err)
		return 1
	}
	_ = os.WriteFile(startScript, []byte(startScriptContent()), 0o755)
	hook, err := installBootHook(l)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// start now (idempotent: a running daemon keeps running)
	_ = exec.Command("/bin/sh", startScript).Run()
	fmt.Printf("已安装：%s\n开机自启：%s\n", dst, hook)
	if l.postHint != "" {
		fmt.Println("提示：" + l.postHint)
	}
	fmt.Printf("Web 界面：%s\n", webEntryAfterStart(3*time.Second))
	return 0
}

// installBinary copies the running executable to dst, unless the same program is already installed
// there as an executable. Rewriting it would be a 10 MB write to the router's flash on every
// reinstall (a same-version reinstall included) and would leave a running daemon pointing at a
// replaced file (/proc/<pid>/exe shows "deleted"), which then looks like a daemon left over from
// an older version.
func installBinary(self, dst string) error {
	src, err := os.ReadFile(self)
	if err != nil {
		return err
	}
	if st, err := os.Stat(dst); err == nil && st.Mode()&0o111 != 0 {
		if old, err := os.ReadFile(dst); err == nil && bytes.Equal(old, src) {
			return nil
		}
	}
	if err := os.WriteFile(dst+".new", src, 0o755); err != nil {
		return err
	}
	return os.Rename(dst+".new", dst)
}

// startScriptContent is the launcher. Without an argument (or `start`) it starts the daemon
// unless the installed program already runs - a daemon still running a program that was
// replaced since is stopped first; `stop` stops it (SIGTERM → routes/DNS/NAT torn down);
// `restart` does both. Keenetic/Entware's init system calls it with start|stop.
func startScriptContent() string {
	return `#!/bin/sh
# TailCoop tunnel daemon launcher (created by ` + "`tailcoop install`" + `).
BIN=` + installDir + `/tailcoop
[ -x $BIN ] || exit 0
PIDF=` + pidFile + `

# daemon_pids names the running daemon. The pid file names one when it is right; every tailcoop
# process whose command line says tunneld is one too. The pid file alone missed a daemon started
# before the file existed (a router that has not been rebooted since an older launcher started
# it), and it can name one that is gone: a launcher that wrote the pid of a daemon which died at
# once. A pid whose command line can be read and says something else is not the daemon (a stale
# pid file after pid wraparound); without /proc (FreeBSD) the pid file is taken at its word.
# A pid may be named twice; callers do not mind.
daemon_pids() {
	for p in $(cat $PIDF 2>/dev/null); do
		if [ -r /proc/$p/cmdline ]; then
			grep -q tunneld /proc/$p/cmdline 2>/dev/null && echo $p
		else
			echo $p
		fi
	done
	for p in $(pidof tailcoop 2>/dev/null); do
		grep -q tunneld /proc/$p/cmdline 2>/dev/null && echo $p
	done
}

# stop_daemon sends SIGTERM to the running daemon and waits until it is really gone: its own
# teardown takes routes, DNS and NAT down, which takes a moment on a slow router. Without the
# wait a restart saw the old daemon still answering, called it running and was left with none
# once it had exited; and a new daemon's DNS override could land before the old one's restore.
stop_daemon() {
	pids=$(daemon_pids)
	rm -f $PIDF
	for p in $pids; do kill "$p" 2>/dev/null; done
	n=0
	while [ $n -lt 40 ]; do
		alive=0
		for p in $pids; do
			kill -0 "$p" 2>/dev/null && ! grep -q ") Z " /proc/$p/stat 2>/dev/null && alive=1
		done
		[ "$alive" = 0 ] && break
		usleep 250000 2>/dev/null || sleep 1
		n=$((n + 1))
	done
}
case "$1" in
stop)
	stop_daemon
	exit 0 ;;
restart)
	stop_daemon ;;
esac
# Already running: a daemon whose program is the installed one, told by the process and not by
# asking the daemon. The check used to be a tailcoop rpc version call: a second program next to
# the daemon and the installer, and on a router with little memory that third one died without
# a word - taken for "not running", a second daemon was started, died the same way, and its pid
# stayed in the pid file. A daemon that runs a program replaced since (an upgrade renames the
# new binary over the old one, so the link to the running one says "deleted") is from before
# the upgrade: it is stopped and the installed one started. The pid file is set right along the
# way when it is not (a daemon that runs without one, or behind a stale one).
bin=$(readlink -f $BIN 2>/dev/null)
[ -n "$bin" ] || bin=$BIN
running=0
for p in $(daemon_pids); do
	if [ "$(readlink /proc/$p/exe 2>/dev/null)" = "$bin" ]; then
		running=1
		echo $p > $PIDF
	fi
done
[ "$running" = 1 ] && exit 0
stop_daemon
mkdir -p /var/run/tailcoop
(` + installDir + `/tailcoop tunneld >/dev/null 2>&1 & echo $! > $PIDF) # busybox: no nohup/setsid needed, the subshell returns at once
# A daemon that dies at once (no memory left for a second program on a small router) must not
# stay in the pid file as if it were running.
pid=$(cat $PIDF 2>/dev/null)
# one second: five times 200 ms where there is usleep (BusyBox), a single sleep elsewhere
n=0
usleep 1 2>/dev/null || n=4
while [ -n "$pid" ] && [ $n -lt 5 ] && kill -0 "$pid" 2>/dev/null && ! grep -q ") Z " /proc/$pid/stat 2>/dev/null; do
	usleep 200000 2>/dev/null || sleep 1
	n=$((n + 1))
done
if [ -z "$pid" ] || ! kill -0 "$pid" 2>/dev/null || grep -q ") Z " /proc/$pid/stat 2>/dev/null; then
	rm -f $PIDF
	echo "tailcoop: the daemon exited at once (out of memory?) / 守护进程启动后立即退出（内存不足？）" >&2
	exit 1
fi
`
}

// entwareInitContent is a standalone SysV-style init script (Entware runs /opt/etc/init.d/S*
// with start|stop at boot and on package removal). Deliberately tiny: all logic is in start.sh.
func entwareInitContent() string {
	return `#!/bin/sh
` + beginMarker + ` # managed by tailcoop install --uninstall removes this file
# TailCoop VPN daemon (Entware/Keenetic init script)
case "$1" in
start) sh ` + startScript + ` start ;;
stop) sh ` + startScript + ` stop ;;
restart) sh ` + startScript + ` restart ;;
*) echo "Usage: $0 start|stop|restart"; exit 1 ;;
esac
` + endMarker + `
`
}

// installBootHook installs the firmware's boot hook and returns a description: a marked block
// appended to a shared script (Merlin/Padavan/Tomato), a standalone init file (Entware/Keenetic)
// or an nvram startup script (DD-WRT rc_startup, plus the best-effort file hook).
func installBootHook(l firmwareLayout) (string, error) {
	h := l.hook
	if h.path == "" {
		return "（通用 Linux：请自行把 `" + installDir + "/tailcoop tunneld` 加入 systemd 或 rc.local）", nil
	}
	if err := os.MkdirAll(h.dir, 0o755); err != nil {
		return "", err
	}
	if l.standaloneHook {
		content := entwareInitContent()
		if l.rcVar != "" {
			content = rcdInitContent(h.path)
		}
		if err := os.WriteFile(h.path, []byte(content), 0o755); err != nil {
			return "", err
		}
		if l.rcVar != "" {
			if out, err := exec.Command("sysrc", "-f", opnRCLocal, l.rcVar+"=YES").CombinedOutput(); err != nil {
				fmt.Fprintf(os.Stderr, "警告：sysrc %s: %v: %s\n", l.rcVar, err, strings.TrimSpace(string(out)))
			}
		}
		if l.syncAfter {
			_ = exec.Command("sync").Run()
		}
		return h.path, nil
	}
	if h.nvram != "" {
		if err := installNvramHook(h, "sh "+startScript+" # start TailCoop VPN"); err != nil {
			// The file hook is still written; on a real DD-WRT nvram always exists, this
			// only bites when the flavour is forced on a box without nvram (tests).
			fmt.Fprintln(os.Stderr, "警告：", err, "——开机自启可能不会生效")
		}
	}
	hook := "sh " + startScript + " # start TailCoop VPN"
	b, err := os.ReadFile(h.path)
	if err == nil {
		if strings.Contains(string(b), beginMarker) {
			return hookDesc(h), nil // already hooked
		}
		if err := os.WriteFile(h.path, append(b, []byte("\n"+hookBlock(hook))...), 0o755); err != nil {
			return "", err
		}
		syncHook(l)
		return hookDesc(h), nil
	}
	if err := os.WriteFile(h.path, []byte("#!/bin/sh\n"+hookBlock(hook)), 0o755); err != nil {
		return "", err
	}
	syncHook(l)
	return hookDesc(h), nil
}

// syncHook flushes a hook file that sits on a filesystem losing unsynced writes on reset.
func syncHook(l firmwareLayout) {
	if l.syncAfter {
		_ = exec.Command("sync").Run()
	}
}

// rcdInitContent is a FreeBSD rc.d(8) script for the daemon (OPNsense): enabled through the
// rc.conf variable named by the layout, start/stop delegated to start.sh.
func rcdInitContent(path string) string {
	return `#!/bin/sh
` + beginMarker + ` # managed by tailcoop install --uninstall removes this file
# TailCoop VPN daemon (FreeBSD rc.d script)
# PROVIDE: tailcoop
# REQUIRE: DAEMON
. /etc/rc.subr
name=tailcoop
rcvar=tailcoop_enable
start_cmd="sh ` + startScript + ` start"
stop_cmd="sh ` + startScript + ` stop"
load_rc_config $name
run_rc_command "$1"
` + endMarker + `
`
}

// hookDesc names the boot hook(s) for the install output.
func hookDesc(h bootHook) string {
	if h.nvram != "" {
		return h.path + " + nvram " + h.nvram
	}
	return h.path
}

// nvramSet stores an nvram variable and commits it (ASUS / DD-WRT / Tomato firmwares).
func nvramSet(key, value string) error {
	if _, err := exec.LookPath("nvram"); err != nil {
		return fmt.Errorf("nvram 不可用，无法写入 %s", key)
	}
	if out, err := nvramCall(true, "set", key+"="+value); err != nil {
		return fmt.Errorf("nvram set %s: %v: %s", key, err, out)
	}
	if out, err := nvramCall(true, "commit"); err != nil {
		return fmt.Errorf("nvram commit: %v: %s", err, out)
	}
	return nil
}

func hookBlock(hook string) string {
	return beginMarker + "\n" + hook + "\n" + endMarker + "\n"
}

// installNvramHook appends the marked block to an nvram-held startup script and commits.
func installNvramHook(h bootHook, hook string) error {
	cur := nvramGet(h.nvram)
	if strings.Contains(cur, beginMarker) {
		return nil // already hooked
	}
	val := cur
	if val != "" && !strings.HasSuffix(val, "\n") {
		val += "\n"
	}
	return nvramSet(h.nvram, val+hookBlock(hook))
}

// uninstallSelf removes everything tailcoop added to the box, in the order that keeps the
// network working: the daemon is stopped and the tunnel, routes and the DNS override are gone
// before the firewall rules are taken away, and the files go last. User state (login, device
// key) is kept.
func uninstallSelf(l firmwareLayout) error {
	stopDaemonAndTeardown()
	var first error
	if r, ok := plat.(interface{ FirewallRemove() error }); ok {
		if err := r.FirewallRemove(); err != nil {
			first = err
			fmt.Fprintln(os.Stderr, "警告：防火墙规则未清理：", err)
		}
	} else if r, ok := plat.(interface{ FirewallRemove() }); ok {
		r.FirewallRemove()
	}
	if l.standaloneHook {
		// our own init file: remove it whole
		if err := os.Remove(l.hook.path); err != nil && !os.IsNotExist(err) {
			first = err
		}
		if l.rcVar != "" {
			_ = exec.Command("sysrc", "-f", opnRCLocal, "-x", l.rcVar).Run()
		}
	} else if l.hook.path != "" {
		b, err := os.ReadFile(l.hook.path)
		if err == nil {
			if s := stripHook(string(b)); s != string(b) {
				if err := os.WriteFile(l.hook.path, []byte(s), 0o755); err != nil {
					first = err
				}
				syncHook(l)
			}
		}
		if l.hook.nvram != "" {
			if cur := nvramGet(l.hook.nvram); strings.Contains(cur, beginMarker) {
				if err := nvramSet(l.hook.nvram, strings.TrimRight(stripHook(cur), "\n")); err != nil && first == nil {
					first = err
				}
			}
		}
	}
	for _, p := range []string{startScript, filepath.Join(installDir, "tailcoop"), webBoundFile(), webErrorFile()} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) && first == nil {
			first = err
		}
	}
	return first
}

// stripHook removes the marked tailcoop block (and the line break before it) from a boot
// script; other content is left byte-for-byte intact.
func stripHook(s string) string {
	i, j := strings.Index(s, beginMarker), strings.Index(s, endMarker)
	if i < 0 || j < 0 || j < i {
		return s
	}
	j += len(endMarker)
	if j < len(s) && s[j] == '\n' {
		j++
	}
	if i > 0 && s[i-1] == '\n' {
		i--
	}
	return s[:i] + s[j:]
}

// unionPids puts the pids of the lists behind each other without duplicates, in order.
func unionPids(lists ...[]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, l := range lists {
		for _, p := range l {
			if p != "" && !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// stopDaemonByPid stops the daemon wherever it is found: the pid file names it, and so does a
// search by name - a daemon started before the pid file existed, or one the pid file no longer
// names. The 0.1.3 client looked by name only when the pid file was empty, so with a stale one
// (the launcher had written the pid of a daemon that died at once) its uninstall removed the
// program with the daemon still running. The daemon tears down routes/DNS/NAT on SIGTERM.
func stopDaemonByPid() {
	var filed []string
	if b, err := os.ReadFile(pidFile); err == nil {
		filed = strings.Fields(string(b))
	}
	_ = os.Remove(pidFile)
	fromFile := map[string]bool{}
	for _, p := range filed {
		fromFile[p] = true
	}
	self := strconv.Itoa(os.Getpid())
	var stopped []string
	for _, p := range unionPids(filed, pidsOf("tailcoop")) {
		// Never SIGTERM the CLI itself or a non-daemon tailcoop process. A pid found by name has
		// to prove by its command line that it is the daemon; one from the pid file is believed
		// when its command line cannot be read (no /proc, or the process is gone and kill fails).
		if p == self || !(isDaemonByCmdline(p) || fromFile[p] && isDaemonPid(p)) {
			continue
		}
		_ = exec.Command("kill", p).Run()
		stopped = append(stopped, p)
	}
	if len(stopped) > 0 {
		// Wait until they are really gone (bounded): what follows - a reinstall, the removal of
		// the package files, the teardown of what a dead daemon left - must not run beside a
		// daemon that is still taking its routes and resolver down.
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) && anyProcessAlive(stopped, self) {
			time.Sleep(200 * time.Millisecond)
		}
	}
}

// anyProcessAlive reports whether any of the pids (other than self) still exists.
func anyProcessAlive(pids []string, self string) bool {
	for _, p := range pids {
		if p == self {
			continue
		}
		pid, err := strconv.Atoi(p)
		if err != nil {
			continue
		}
		if proc, err := os.FindProcess(pid); err == nil && proc.Signal(syscall.Signal(0)) == nil {
			if state, ok := procState(pid); ok && state == "Z" {
				continue // exited, only waiting to be reaped
			}
			return true
		}
	}
	return false
}

// procState reads the state letter of /proc/<pid>/stat (Linux); ok is false without /proc.
func procState(pid int) (string, bool) {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", false
	}
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 || i+2 >= len(b) {
		return "", false
	}
	return string(b[i+2]), true
}

// isDaemonPid reports whether pid belongs to a `tailcoop tunneld` process (best effort: an
// unreadable cmdline counts as yes so a stopped daemon is not left behind).
func isDaemonPid(pid string) bool { return isDaemonPidIn("/proc", pid) }

// isDaemonByCmdline reports whether pid is a `tailcoop tunneld` process: tunneld has to be a
// word of its command line (/proc on Linux, ps elsewhere). For a pid that came from a search by
// name that is the proof; without it a short-lived CLI called tailcoop would be taken for the
// daemon.
func isDaemonByCmdline(pid string) bool {
	var words []string
	if b, err := os.ReadFile(filepath.Join("/proc", pid, "cmdline")); err == nil {
		words = strings.Split(string(b), "\x00")
	} else if out, err := exec.Command("ps", "-o", "args=", "-p", pid).Output(); err == nil {
		words = strings.Fields(string(out)) // FreeBSD, macOS: no /proc
	} else {
		return false
	}
	return daemonCommandLine(words)
}

// daemonCommandLine says whether a command line is the daemon's: tunneld is one word of it.
func daemonCommandLine(words []string) bool {
	for _, w := range words {
		if w == "tunneld" {
			return true
		}
	}
	return false
}

func isDaemonPidIn(procRoot, pid string) bool {
	b, err := os.ReadFile(filepath.Join(procRoot, pid, "cmdline"))
	if err != nil {
		return true
	}
	return strings.Contains(string(b), "tunneld")
}
