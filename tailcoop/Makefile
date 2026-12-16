# Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
# SPDX-License-Identifier: GPL-2.0-only
# OpenWrt package: TailCoop VPN client (prebuilt static multi-call binary).
# The binary is cross-compiled by build.sh with the repository's Go toolchain (wireguard-go +
# wgbind cannot build inside the OpenWrt SDK's Go feed) and released as
# tailcoop-<version>-bin.tar.gz containing tailcoop-{amd64,arm64,mipsle,mips,arm,riscv64}.
include $(TOPDIR)/rules.mk

PKG_NAME:=tailcoop
PKG_VERSION:=0.1.3
PKG_RELEASE:=1
PKG_MAINTAINER:=Junjun Zhang <dev@tailcoop.uk>
PKG_LICENSE:=GPL-2.0-only
PKG_SOURCE:=tailcoop-$(PKG_VERSION)-bin.tar.gz
PKG_SOURCE_URL:=https://github.com/tailcoopdev/tailcoop-openwrt-client/releases/download/v$(PKG_VERSION)
# sha256 of the binary tarball, written by build.sh (deterministic builds) into hash.mk and
# exported with the public source tree (it is the hash of a published file: public information).
# An empty hash would let the SDK download the tarball unchecked and package whatever arrived,
# so Build/Configure below refuses to build without it. TAILCOOP_ALLOW_UNVERIFIED_BIN=1 is the
# explicit way out, for a local build of a tarball that has not been released yet.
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

# No configure step - but this is where the recipe stops when the binary tarball has no hash:
# after the download, before anything is packaged. verify-repo.sh runs this block as the SDK
# would, with and without the hash.
define Build/Configure
	if [ -z "$(TAILCOOP_BIN_SHA256)" ] && [ "$(TAILCOOP_ALLOW_UNVERIFIED_BIN)" != "1" ]; then \
		echo "tailcoop: TAILCOOP_BIN_SHA256 is empty - the prebuilt binary tarball would be packaged without a hash check." >&2; \
		echo "tailcoop: build.sh writes tailcoop/hash.mk for the released tarball; set TAILCOOP_ALLOW_UNVERIFIED_BIN=1 to build without it." >&2; \
		exit 1; \
	fi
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
	# An upgrade (apk sets PKG_UPGRADE) puts the new binary under the running daemon, and
	# start does not restart a service that runs: restart it, so that the new binary is
	# what runs. opkg stops the daemon with the old package's prerm before this runs.
	if [ -n "$${PKG_UPGRADE}" ] && /etc/init.d/tailcoop running; then
		/etc/init.d/tailcoop restart
	fi
	/etc/init.d/tailcoop start
}
endef

define Package/tailcoop/prerm
#!/bin/sh
[ "$${IPKG_NO_SCRIPT}" = "1" ] && exit 0
[ -n "$${IPKG_INSTROOT}" ] && exit 0
daemon_pids() {
	for d in /proc/[0-9]*; do
		[ -r "$$d/cmdline" ] || continue
		if xargs -0 -n2 echo < "$$d/cmdline" 2>/dev/null | head -n 1 | grep -q '^tailcoop tunneld$$'; then
			echo "$${d#/proc/}"
		fi
	done
}
if [ -x /etc/init.d/tailcoop ]; then
	/etc/init.d/tailcoop stop
else
	for p in $$(daemon_pids); do kill "$$p" 2>/dev/null; done
fi
n=0
while [ "$$n" -lt 5 ] && [ -n "$$(daemon_pids)" ]; do
	sleep 1
	n=$$((n + 1))
done
for p in $$(daemon_pids); do kill -9 "$$p" 2>/dev/null; done
[ -x /usr/bin/tailcoop ] && /usr/bin/tailcoop cleanup 2>/dev/null
exit 0
endef

define Package/tailcoop/postrm
#!/bin/sh
[ "$${IPKG_NO_SCRIPT}" = "1" ] && exit 0
[ -n "$${IPKG_INSTROOT}" ] && exit 0
have() { command -v "$$1" >/dev/null 2>&1; }
dns_changed=0
for f in /tmp/dnsmasq*/tailcoop.conf; do
	[ -f "$$f" ] || continue
	rm -f "$$f"
	dns_changed=1
done
B=/etc/tailcoop/dnsmasq-uci.json
if [ -f "$$B" ] && have uci && have jsonfilter; then
	i=0
	while :; do
		idx=$$(jsonfilter -i "$$B" -e "@.instances[$$i].index" 2>/dev/null) || break
		[ -n "$$idx" ] || break
		ref="dhcp.@dnsmasq[$$idx]"
		if [ "$$(jsonfilter -i "$$B" -e "@.instances[$$i].noresolv_set" 2>/dev/null)" = "true" ]; then
			uci -q set "$$ref.noresolv=$$(jsonfilter -i "$$B" -e "@.instances[$$i].noresolv" 2>/dev/null)"
		else
			uci -q delete "$$ref.noresolv"
		fi
		servers=$$(jsonfilter -i "$$B" -e "@.instances[$$i].servers[*]" 2>/dev/null)
		if [ -n "$$servers" ]; then
			uci -q delete "$$ref.server"
			echo "$$servers" | while read -r s; do
				[ -n "$$s" ] && uci -q add_list "$$ref.server=$$s"
			done
		fi
		i=$$((i + 1))
	done
	uci commit dhcp
	rm -f "$$B"
	dns_changed=1
fi
if [ "$$dns_changed" = 1 ] && [ -x /etc/init.d/dnsmasq ]; then
	/etc/init.d/dnsmasq restart
fi
if have uci && [ "$$(uci -q get firewall.tailcoop.name)" = "tailcoop" ]; then
	{
		for s in $$(uci -q show firewall 2>/dev/null | grep '=forwarding$$' | cut -d. -f2 | cut -d= -f1); do
			case "$$(uci -q get "firewall.$$s.src")/$$(uci -q get "firewall.$$s.dest")" in
			tailcoop/*|*/tailcoop) echo "delete firewall.$$s" ;;
			esac
		done
		echo "delete firewall.tailcoop"
		echo "commit firewall"
	} | uci -q batch
	[ -x /etc/init.d/firewall ] && /etc/init.d/firewall reload
elif have uci && [ -n "$$(uci -q get firewall.tailcoop_lan.dest)" ]; then
	printf 'delete firewall.tailcoop_lan\ncommit firewall\n' | uci -q batch
	[ -x /etc/init.d/firewall ] && /etc/init.d/firewall reload
fi
rm -f /etc/rc.d/S*tailcoop /etc/rc.d/K*tailcoop
rm -rf /var/run/tailcoop
rm -f /tmp/tailcoop-daemon.log /tmp/tailcoop-routes.json
exit 0
endef

$(eval $(call BuildPackage,tailcoop))
