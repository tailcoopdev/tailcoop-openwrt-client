# Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
# SPDX-License-Identifier: GPL-2.0-only
# OpenWrt package: TailCoop VPN client (prebuilt static multi-call binary).
# The binary is cross-compiled by build.sh with the repository's Go toolchain (wireguard-go +
# wgbind cannot build inside the OpenWrt SDK's Go feed) and released as
# tailcoop-<version>-bin.tar.gz containing tailcoop-{amd64,arm64,mipsle,mips,arm,riscv64}.
include $(TOPDIR)/rules.mk

PKG_NAME:=tailcoop
PKG_VERSION:=0.1.0
PKG_RELEASE:=1
PKG_MAINTAINER:=Junjun Zhang <dev@tailcoop.uk>
PKG_LICENSE:=GPL-2.0-only
PKG_SOURCE:=tailcoop-$(PKG_VERSION)-bin.tar.gz
PKG_SOURCE_URL:=https://github.com/tailcoopdev/tailcoop-openwrt-client/releases/download/v$(PKG_VERSION)
# sha256 of the binary tarball, written by build.sh (deterministic builds).
TAILCOOP_BIN_SHA256:=
-include ./hash.mk
PKG_HASH:=$(TAILCOOP_BIN_SHA256)

# The binary tarball has no top-level directory, so the default unpack (which extracts into the
# parent of PKG_BUILD_DIR and expects a tailcoop-<version>/ directory at the top of the archive)
# would leave the binaries outside the build directory: unpack into PKG_BUILD_DIR itself.
# Recursive assignment (=): PKG_BUILD_DIR is defined by package.mk, which is included below.
PKG_UNPACK = mkdir -p $(PKG_BUILD_DIR) && gzip -dc $(DL_DIR)/$(PKG_SOURCE) | tar -C $(PKG_BUILD_DIR) $(TAR_OPTIONS)

include $(INCLUDE_DIR)/package.mk

# OpenWrt ARCH → Go binary in the tarball. $(strip): every continued line of the nested $(if)
# leaves a space in front of the value, and a path with spaces in it finds no file.
GOARCH := $(strip $(if $(findstring x86_64,$(ARCH)),amd64,\
	$(if $(findstring aarch64,$(ARCH)),arm64,\
	$(if $(findstring riscv64,$(ARCH)),riscv64,\
	$(if $(findstring mipsel,$(ARCH)),mipsle,\
	$(if $(findstring mips_,$(ARCH)),mips,\
	$(if $(findstring arm,$(ARCH)),arm,unknown)))))))

define Package/tailcoop
  SECTION:=net
  CATEGORY:=Network
  TITLE:=TailCoop VPN client (userspace WireGuard + router integration)
  URL:=https://github.com/tailcoopdev/tailcoop-openwrt-client
  DEPENDS:=+kmod-tun +ip-full +ca-bundle +dnsmasq
endef

define Package/tailcoop/description
  TailCoop VPN client for OpenWrt: static multi-call binary (tunneld / rpc / cli)
  built on wireguard-go with the wgbind obfuscation layer, split routes so LAN stays
  direct, dnsmasq upstream switched to the tunnel, masquerading firewall zone for LAN
  clients, procd service with unattended reconnect. Managed through luci-app-tailcoop.
endef

define Build/Configure
endef

define Build/Compile
	[ -x $(PKG_BUILD_DIR)/tailcoop-$(GOARCH) ] || { echo "no prebuilt binary for $(ARCH) ($(GOARCH))"; exit 1; }
endef

define Package/tailcoop/install
	$(INSTALL_DIR) $(1)/usr/bin $(1)/etc/init.d $(1)/etc/tailcoop $(1)/var/run/tailcoop
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/tailcoop-$(GOARCH) $(1)/usr/bin/tailcoop
	$(INSTALL_BIN) ./files/tailcoop.init $(1)/etc/init.d/tailcoop
endef

define Package/tailcoop/postinst
#!/bin/sh
[ -n "$${IPKG_INSTROOT}" ] || {
	chmod 0700 /etc/tailcoop 2>/dev/null
	/etc/init.d/tailcoop enable
	/etc/init.d/tailcoop start
}
endef

$(eval $(call BuildPackage,tailcoop))
