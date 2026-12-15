# LuCI application for the TailCoop VPN client (plain JS view, no ucode).
include $(TOPDIR)/rules.mk

LUCI_TITLE:=TailCoop VPN client
LUCI_DESCRIPTION:=LuCI page for TailCoop: login (email code / account device code / token), connect, exit region, usage, activation codes, diagnostics.
LUCI_DEPENDS:=+luci-base +tailcoop +rpcd-mod-file
LUCI_PKGARCH:=all
PKG_VERSION:=0.1.2
PKG_RELEASE:=1

include $(TOPDIR)/feeds/luci/luci.mk

# call BuildPackage - OpenWrt buildroot signature
