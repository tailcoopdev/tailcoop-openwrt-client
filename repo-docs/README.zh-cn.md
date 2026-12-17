# TailCoop for OpenWrt（简体中文）

[TailCoop](https://tailcoop.uk) VPN 客户端的 OpenWrt 软件源：`tailcoop`（客户端与守护进程）、
`luci-app-tailcoop`（LuCI 网页界面）及其语言包。

软件源索引带签名。路由器上没有本源的密钥就会拒绝这个源，所以装上去的就是这里签过名的内容。

## 支持的系统

| OpenWrt | 包管理器 | 架构 |
|---|---|---|
| 25.12 及以上 | apk | `x86_64`、`aarch64_generic`、`aarch64_cortex-a53`、`aarch64_cortex-a72`、`arm_cortex-a7_neon-vfpv4`、`arm_cortex-a15_neon-vfpv4`、`mipsel_24kc`、`mips_24kc`、`riscv64_riscv64` |
| 23.05、24.10 | opkg | 同上 |

这些版本的衍生系统（ImmortalWrt、iStoreOS 等）命令相同。查看设备的架构：

```sh
. /etc/openwrt_release; echo $DISTRIB_ARCH
```

不在本源里的依赖（`kmod-tun`、`ip-full`、`ca-bundle`、`dnsmasq`、`luci-base`、`rpcd-mod-file`）
来自同版本 OpenWrt 的官方源，安装期间路由器需要能上网。客户端约占 12 MB 的 overlay 空间。

## 安装

以 root 通过 SSH 执行。

### OpenWrt 25.12 及以上（apk）

```sh
# 1. 信任本源的密钥（只需一次）
wget -O /etc/apk/keys/tailcoop.pem https://raw.githubusercontent.com/tailcoopdev/tailcoop-openwrt/main/keys/tailcoop.pem

# 2. 添加本设备架构的软件源（只需一次；地址不随版本变化）
. /etc/openwrt_release
echo "https://raw.githubusercontent.com/tailcoopdev/tailcoop-openwrt/main/apk/$DISTRIB_ARCH/packages.adb" > /etc/apk/repositories.d/tailcoop.list

# 3. 安装
apk update
apk add luci-app-tailcoop luci-i18n-tailcoop-zh-cn
```

### OpenWrt 23.05 / 24.10（opkg）

```sh
# 1. 信任本源的密钥（只需一次）。opkg 按指纹查找密钥，文件名必须保持原样。
mkdir -p /etc/opkg/keys
wget -O /etc/opkg/keys/8cb249925ce164e8 https://raw.githubusercontent.com/tailcoopdev/tailcoop-openwrt/main/keys/8cb249925ce164e8

# 2. 添加本设备架构的软件源（只需一次）
. /etc/openwrt_release
echo "src/gz tailcoop https://raw.githubusercontent.com/tailcoopdev/tailcoop-openwrt/main/opkg/$DISTRIB_ARCH" >> /etc/opkg/customfeeds.conf

# 3. 安装
opkg update
opkg install luci-app-tailcoop luci-i18n-tailcoop-zh-cn
```

### 信任密钥之前先核对

密钥和软件包是从同一个地址下载的，单凭它本身什么都证明不了：密钥错了或被替换了，它只会照样签发拿给它的任何东西。
所以两个密钥文件的指纹写在这里（下载渠道之外）。第一次执行 `apk update` / `opkg update` 之前，先在路由器上比对：

```sh
# apk（25.12 及以上）：密钥文件的 SHA-256
sha256sum /etc/apk/keys/tailcoop.pem
# 0b590e5e3255cfadc2e7252703ae65f9cdb92ccb1d7e64e5ee8064b0a2e30f6d

# ……以及密钥本身的指纹（PEM 文件里装的那段 DER），与 PEM 的换行方式无关。装有 openssl-util 包时：
openssl pkey -pubin -in /etc/apk/keys/tailcoop.pem -outform DER | sha256sum
# 没有 openssl 也行，用任意 base64：
grep -v '^-' /etc/apk/keys/tailcoop.pem | base64 -d | sha256sum
# 7df753de327487580116f21b85b575db692ca17890e329b6c6cdd8c866cb9dbb

# opkg（23.05 / 24.10）：密钥文件的 SHA-256
sha256sum /etc/opkg/keys/8cb249925ce164e8
# 80af401700034e034cbd4dc5fa922a376fd111f301087ab71a983fc8980372e8

# ……以及 usign 给这个文件的指纹，也就是它的文件名
usign -F -p /etc/opkg/keys/8cb249925ce164e8 | tail -n 1
# 8cb249925ce164e8
```

对不上的文件就不是本仓库的密钥：删掉它，换一条你信任的线路重新下载，再继续。

下载中途被断（到 GitHub 的线路不稳时会出现 `wget: exited with error 4` 或 `unexpected end of file`）：
重新执行安装命令即可，apk 和 opkg 会从没装完的地方继续；没下载完整的包不会被当成已安装。

## 使用

- **网页界面**：LuCI 的「服务 → TailCoop」。登录（邮箱验证码、母鸡账号或令牌）、连接、切换出口、
  查看流量与当前套餐、购买套餐或兑换激活码、运行自检。
- **命令行**：`tailcoop status`、`tailcoop login --email you@example.com`、`tailcoop up`、`tailcoop down`。
- **语言**：界面语言跟随 LuCI（「系统 → 语言和界面」）。中文需要 `luci-i18n-tailcoop-zh-cn`，
  上面的命令已经装上。
- **服务**：`/etc/init.d/tailcoop` 开机自启，会用保存的账号自动重连。

## 更新与卸载

```sh
apk update && apk upgrade                      # 25.12 及以上
opkg update && opkg upgrade tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn   # 23.05 / 24.10

apk del luci-app-tailcoop luci-i18n-tailcoop-zh-cn tailcoop                      # 25.12 及以上
opkg remove luci-i18n-tailcoop-zh-cn luci-app-tailcoop && opkg remove tailcoop   # 23.05 / 24.10
```

`0.1.0` 的包在 2026-12-12 以相同的版本号重新发布过：包元数据改为现在的维护者和源码仓库地址，
init 脚本带上许可证头。程序本身没有变化：逐函数的指令都与首次发布的二进制相同，文件里不同的是模块路径、
记录的修订号，以及随之变化的地址。版本号相同，`upgrade` 不会替换首次发布的那次安装；要替换的话：

```sh
apk update && apk del luci-app-tailcoop luci-i18n-tailcoop-zh-cn tailcoop && apk add luci-app-tailcoop luci-i18n-tailcoop-zh-cn         # 25.12 及以上
opkg update && opkg install --force-reinstall tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn                                       # 23.05 / 24.10
```

`0.1.1`（2026-12-15）是代码审查后的修复版，使用方式没有变化。路由器上不同的是：守护进程在连接中被杀
（内存不足、`kill -9`）后，不会再让整台路由器失去域名解析，下次启动即恢复；路由器自己的 DNS 转发只在
隧道连通期间被停用，断开后原样恢复；被断电截断的状态文件不会再让守护进程停止工作；卸载软件包会清理
防火墙区并保留 `/etc/tailcoop`；网页控制台只应答私网地址，并限制连续登录失败。`upgrade` 会从 `0.1.0`
升级上来，账号保留。

`0.1.2`（2026-12-15）修正 `0.1.1` 的一处问题：25.12 及以上用 `apk upgrade` 升级后，新程序已经装好，
旧版本的守护进程却还在运行，要到重启路由器或执行 `/etc/init.d/tailcoop restart` 才换新。从 `0.1.2` 起，
软件包在升级时会重启服务，运行的就是新程序。已经装了 `0.1.1` 的：`apk update && apk upgrade`，或者
执行一次 `/etc/init.d/tailcoop restart`。其他没有变化。

`0.1.3`（2026-12-16）让网页界面从头到尾只用一种语言——LuCI 设置的那一种。界面是英文时，页面原来是
两种语言混着的：「最近日志」一块是守护进程的原样输出，中文句子里夹着英文报错；出口名、套餐名、守护
进程的报错，不论界面是什么语言都是中文。现在英文界面显示英文，中文界面照旧显示中文。原来的日志块换
成「最近事件」：守护进程经历过的事，最新的在前，同一件事反复发生只在那一行计数；守护进程的原样输出
留在它下面，默认折叠，写问题报告时用。登录卡上服务条款那一行重新是三个链接（`0.1.2` 里读作连成一
串的三个地址）。命令行和路由器自带的网页控制台照旧是中文。出口的英文名、服务端报错的英文，要等服务
端的下一个版本下发；路由器拿到之前，页面显示它内置的已知出口英文名。已经装了 `0.1.2` 的：`apk
update && apk upgrade`（23.05、24.10：`opkg update && opkg upgrade tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn`）。

`0.1.4`（2026-12-17）修正三处问题，都在没有包管理器、用 `tailcoop install` 安装客户端的那类路由器上
（ASUSWrt-Merlin 等，客户端的 README 有清单）：那里一条命令可能一直等固件的 `nvram` 而不返回；卸载
后守护进程可能还在运行；重装同一版本可能又拉起一个守护进程。OpenWrt 上这个包做的事和 `0.1.3` 一样，
发布它是为了让各个平台都在同一个版本上。已经装了 `0.1.3` 的：`apk update && apk upgrade`
（23.05、24.10：`opkg update && opkg upgrade tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn`）。

`0.1.5`（2026-12-17）改两处。登录验证码邮件跟随页面语言：英文界面收到英文邮件，其余界面收到中文邮件（命令行和
路由器自带的网页控制台照旧中文）。原先只叫「美国」的那个出口改为带地点的「美国·波士顿」，它的机器在波士顿。
服务端同时更新了：此后出口的英文名和服务端报错的英文由服务端自己下发，母鸡账号登录打开的浏览器登录页也按
浏览器语言显示。已经装了 `0.1.4` 的：`apk update && apk upgrade`（23.05、24.10：`opkg update && opkg upgrade tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn`）。

`0.1.6`（2026-12-17）补齐客户端自己安装的那些系统（梅林、DD-WRT、Padavan、FreshTomato、Keenetic、OPNsense、VyOS）
上自检的英文：英文页面里自检有两行还是中文（防火墙和 DNS 两项），后台服务没在运行时和未登录时的提示也是。
OpenWrt 上的包和 `0.1.5` 做的事一样。已经装了 `0.1.5` 的：`apk update && apk upgrade`（23.05、24.10：`opkg update && opkg upgrade tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn`）。

这说的是按上面的步骤从软件源安装的实例。用下载下来的包文件安装的实例（`apk add ./文件.apk`）被 apk
钉在那几个文件上，`upgrade` 不会动它；用上面替换安装的 `apk del … && apk add …` 就换成软件源的版本，
`/etc/tailcoop` 同样保留。

上面替换安装的 `apk del … && apk add …` 也一样：`del` 先卸掉已装的包，`add` 再从 GitHub 取新的。线路中途
断开时，apk 把取到的装上并报出错（真机上见过：两个小的 LuCI 包取到了，4 MB 的 `tailcoop` 没取到），
客户端因此缺失，线路好了把命令再执行一遍即可。

先刷新索引，命令开头的 `apk update` 就是这个作用：`apk add` 按路由器上一次 `apk update` 留下的索引找包。
发布刚切换的那段时间不刷新就执行，索引里写的还是上一个版本，而它的包已经不在这个地址——`del` 把包卸
掉了，`add` 取不到它读到的那些，客户端因此缺失，要 `apk update` 之后再执行一次 `apk add` 才回来（2026-12-16
发 0.1.3 替换 0.1.2 时在路由器上实测到）。

23.05、24.10 上命令开头的 `opkg update` 也会去取官方源的索引。其中某个恰好没下载下来时，`opkg update` 以
`Collected errors` 结束，这一行就停在这里（`&&`），走不到 `upgrade`：再执行一次即可，下一次更新会把没取到的取回来
（核对 0.1.6 时在全新镜像里遇到）。

opkg 那条 `install --force-reinstall` 是先卸掉已装的包、再去下载新的。到 GitHub 的线路中途断开时，旧的
已卸、新的没装上；`/etc/tailcoop` 不受影响，线路恢复后把这条命令再执行一遍即可。

账号与密钥（`/etc/tailcoop/`）不属于任何包，会保留。

## 仓库内容

```
keys/tailcoop.pem       apk 软件源密钥
keys/<16 位十六进制>    opkg 软件源密钥，文件名即指纹
apk/<arch>/             带签名的索引（packages.adb）与各架构的包
opkg/<arch>/            带签名的索引（Packages、Packages.gz、Packages.sig）与包
SHA256SUMS              密钥、索引、每个包的校验和
BUILD-INFO.txt          版本、构建时间、各架构客户端二进制的校验和
LICENSE                 客户端的许可证（GNU 通用公共许可证第 2 版）
```

每个版本首次发布时打一个 git 标签（`v<版本>`）。某架构安装包里的客户端二进制，就是
`BUILD-INFO.txt` 中列出的那个文件（校验和一致）。

## 源码与许可证

包里的客户端是自由软件，源码发布在
[tailcoopdev/tailcoop-openwrt-client](https://github.com/tailcoopdev/tailcoop-openwrt-client)：
各版本的源码即其中的同名标签（当前包对应 `v0.1.6`），这里的包就是用该标签的脚本由这份源码构建、打包的。
（本仓库的标签 `v0.1.0` 保留的是 0.1.0 的首次发布，当时用的是这些脚本的较早版本：包的元数据
里是旧的维护者和一个已不存在的仓库地址。）

- `tailcoop`（客户端、守护进程、OpenWrt 集成）：GNU 通用公共许可证第 2 版，许可证原文即本仓库的
  [`LICENSE`](LICENSE)。
- `luci-app-tailcoop` 与打包工具：Apache 许可证 2.0（见源码仓库）。

## 完整性：签名覆盖了什么

- **密钥**是签名校验的依据，它的带外指纹见[「信任密钥之前先核对」](#信任密钥之前先核对)。
- **apk**：索引 `packages.adb` 带本源签名，apk 校验通过才会使用索引。`/etc/apk/keys/` 里没有密钥时
  整个源被拒绝（`UNTRUSTED`）。
- **opkg**：`Packages.sig` 签的是未压缩的 `Packages`；`/etc/opkg/keys/` 里没有密钥时列表被丢弃
  （`Signature check failed`），什么都装不上。

问题反馈请走 [tailcoop.uk](https://tailcoop.uk) 的联系页面。
