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
apk del luci-app-tailcoop luci-i18n-tailcoop-zh-cn tailcoop && apk add luci-app-tailcoop luci-i18n-tailcoop-zh-cn   # 25.12 及以上
opkg install --force-reinstall tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn                                   # 23.05 / 24.10
```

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
版本 `0.1.0` 的源码即其中的标签 `v0.1.0`，这里的包就是用该标签的脚本由这份源码构建、打包的。
（本仓库的标签 `v0.1.0` 保留的是 0.1.0 的首次发布，当时用的是这些脚本的较早版本：包的元数据
里是旧的维护者和一个已不存在的仓库地址。）

- `tailcoop`（客户端、守护进程、OpenWrt 集成）：GNU 通用公共许可证第 2 版，许可证原文即本仓库的
  [`LICENSE`](LICENSE)。
- `luci-app-tailcoop` 与打包工具：Apache 许可证 2.0（见源码仓库）。

## 完整性：签名覆盖了什么

- **apk**：索引 `packages.adb` 带本源签名，apk 校验通过才会使用索引。`/etc/apk/keys/` 里没有密钥时
  整个源被拒绝（`UNTRUSTED`）。
- **opkg**：`Packages.sig` 签的是未压缩的 `Packages`；`/etc/opkg/keys/` 里没有密钥时列表被丢弃
  （`Signature check failed`），什么都装不上。

问题反馈请走 [tailcoop.uk](https://tailcoop.uk) 的联系页面。
