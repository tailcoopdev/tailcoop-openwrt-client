#!/bin/sh
# SPDX-License-Identifier: GPL-2.0-only
# Pack tailcoop + luci-app-tailcoop as APKv3 for apk-based OpenWrt releases (25.12+), using an
# OpenWrt SDK tree only for its host apk:
#
#   apk-mkpkg.sh <sdk-dir> <client-binary> <arch> <out-dir> [<i18n-root>]
#   apk-mkpkg.sh ~/openwrt-sdk-25.12.6-ramips-mt7621 dist/tailcoop-mipsle mipsel_24kc dist
#   apk-mkpkg.sh ~/openwrt-sdk-25.12.6-ramips-mt7621 dist/tailcoop-mipsle mipsel_24kc dist dist/i18n-root
#
# With <i18n-root> (what `mkpkg i18n -root-out` wrote: one directory per language, each with
# the package's files and a .label) the luci-i18n-tailcoop-<lang> packages are built as well.
# The result follows the SDK's include/package-pack.mk: the same `apk mkpkg` call, the same
# wrappers around the postinst (default_postinst enables and starts a service that ships
# /etc/init.d/<pkgname>; the LuCI package reloads rpcd, which reads its ACL files only at
# startup) and around the prerm / postrm (default_prerm stops the service, default_postrm runs
# the uci-defaults cleanup; the package's own scripts follow), with the file trees of the
# packages' install rules. Checked against the SDK's own
# `make package/tailcoop/compile` (25.12.6): same files, modes and scripts. Left out is what
# the SDK adds for its own tree - the <name>-any virtual package, the implicit libc dependency,
# the feeds/... origin, the long description of the recipe, and sstrip of the binary (about
# 14 KB) - none of which changes anything on the device.
# It does not run `make package/<x>/compile`: +kmod-tun makes that build the whole kernel, and
# luci-base's C dependencies need headers the SDK does not ship.
#
# The host apk is the same x86_64-linux binary in every SDK, so any 25.12 SDK packs any arch.
# The packages are unsigned: install them with `apk add --allow-untrusted`.
#
# Lessons from the first real-device round, all of which this script encodes:
#   - root in a build container often has umask 000: directories created here were recorded
#     world-writable in the package;
#   - the postinst text in a Makefile escapes `$` as `$$` for make — it must be undone, or
#     `[ -n "$${IPKG_INSTROOT}" ]` is always true and the service is never enabled;
#   - everything in the package has to be a regular file or a directory owned by root.
set -eu
umask 022
# The package records the owner of the files as they sit in the staging tree, so it has to be
# built by root: the SDK image runs as "buildbot" (uid 1000), and a package built that way put
# every file on the R3P owned by 65534. TAILCOOP_APK_ANY_USER=1 is for a non-root build whose
# files are made root-owned another way.
if [ "$(id -u)" != 0 ] && [ "${TAILCOOP_APK_ANY_USER:-}" != 1 ]; then
	echo "apk-mkpkg.sh: run as root (uid 0) - the package records the owner of its files" >&2
	exit 1
fi
[ $# -eq 4 ] || [ $# -eq 5 ] || { echo "usage: $0 <sdk-dir> <client-binary> <arch> <out-dir> [<i18n-root>]" >&2; exit 2; }
SDK=$1; BIN=$2; ARCH=$3; OUT=$4
HERE=$(cd "$(dirname "$0")" && pwd)
APK=$SDK/staging_dir/host/bin/apk
[ -x "$APK" ] || { echo "$0: no host apk in $SDK (expected $APK)" >&2; exit 1; }
[ -x "$BIN" ] || { echo "$0: missing client binary $BIN" >&2; exit 1; }
VER=$(sed -nE 's/^PKG_VERSION:=([^ ]+)/\1/p' "$HERE/tailcoop/Makefile")
REL=$(sed -nE 's/^PKG_RELEASE:=([^ ]+)/\1/p' "$HERE/tailcoop/Makefile")
[ -n "$VER" ] && [ -n "$REL" ] || { echo "$0: no PKG_VERSION / PKG_RELEASE in tailcoop/Makefile" >&2; exit 1; }
W=$(mktemp -d /tmp/tailcoop-apk.XXXXXX)
mkdir -p "$OUT"
trap 'rm -rf "$W"' EXIT

# wrap_script writes the SDK's package-script wrappers for one package into the given dir:
# post-install, post-upgrade (same body, marked as an upgrade), pre-deinstall and, when a postrm
# body is given, post-deinstall. The bodies are the package's own script text (Makefile or
# tailcoop/files/*); `$` is unescaped ($$ -> $) exactly as for the postinst.
wrap_script() { # wrap_script <pkgname> <dir> <postinst body> [<prerm body>] [<postrm body>]
	P=$1 A=$2 BODY=$3 PRERM=${4:-} POSTRM=${5:-}
	{
		echo "#!/bin/sh"
		echo '[ "${IPKG_NO_SCRIPT}" = "1" ] && exit 0'
		echo '[ -s "${IPKG_INSTROOT}/lib/functions.sh" ] || exit 0'
		echo '. ${IPKG_INSTROOT}/lib/functions.sh'
		echo 'export root="${IPKG_INSTROOT}"'
		echo "export pkgname=\"$P\""
		echo "add_group_and_user"
		echo "default_postinst"
		# a Makefile escapes $ as $$ for make
		sed 's/\$\+/\$/g' "$BODY"
	} > "$A/post-install"
	{
		echo "#!/bin/sh"
		echo "export PKG_UPGRADE=1"
		sed '/^\s*#!/d' "$A/post-install"
	} > "$A/post-upgrade"
	{
		echo "#!/bin/sh"
		echo '[ -s "${IPKG_INSTROOT}/lib/functions.sh" ] || exit 0'
		echo '. ${IPKG_INSTROOT}/lib/functions.sh'
		echo 'export root="${IPKG_INSTROOT}"'
		echo "export pkgname=\"$P\""
		# default_prerm stops and disables every /etc/init.d script the package ships; the
		# package's own prerm follows (stop the daemon, tear the tunnel down while the binary
		# is still installed - the postrm runs after the files are gone).
		echo "default_prerm"
		if [ -n "$PRERM" ]; then sed 's/\$\+/\$/g' "$PRERM"; fi
	} > "$A/pre-deinstall"
	[ -n "$POSTRM" ] || return 0
	{
		echo "#!/bin/sh"
		echo '[ -s "${IPKG_INSTROOT}/lib/functions.sh" ] || exit 0'
		echo '. ${IPKG_INSTROOT}/lib/functions.sh'
		echo 'export root="${IPKG_INSTROOT}"'
		echo "export pkgname=\"$P\""
		# 25.12 firmware's /lib/functions.sh has no default_postrm (the SDK's staging tree has):
		# call it only when it exists, or every uninstall prints "default_postrm: not found".
		echo 'type default_postrm >/dev/null 2>&1 && default_postrm'
		sed 's/\$\+/\$/g' "$POSTRM"
	} > "$A/post-deinstall"
}

# seal records the SDK's file list and fixes the modes of the entries the script made itself.
seal() { # seal <pkgname> <root>
	(cd "$2" && find . -type f,l -printf "/%P\n" | sort > "$2/lib/apk/packages/$1.list")
	chmod 755 "$2"
	find "$2" -type d -exec chmod 755 {} +
	chmod 644 "$2/lib/apk/packages/$1.list"
}

mkpkg() { # mkpkg <pkgname> <control dir> <root> <info args...>
	P=$1 A=$2 I=$3; shift 3
	set -- "$@" --script "post-install:$A/post-install" --script "post-upgrade:$A/post-upgrade" \
		--script "pre-deinstall:$A/pre-deinstall"
	if [ -f "$A/post-deinstall" ]; then
		set -- "$@" --script "post-deinstall:$A/post-deinstall"
	fi
	"$APK" mkpkg --info "name:$P" --info "version:$VER-r$REL" "$@" \
		--files "$I" --output "$OUT/$P-$VER-r$REL.apk"
}

# ---- tailcoop --------------------------------------------------------------------------
P=tailcoop; I=$W/$P/root; A=$W/$P/ctl
mkdir -p "$I/usr/bin" "$I/etc/init.d" "$I/etc/tailcoop" "$I/var/run/tailcoop" "$I/lib/apk/packages" "$A"
cp "$BIN" "$I/usr/bin/tailcoop"; chmod 755 "$I/usr/bin/tailcoop"
cp "$HERE/tailcoop/files/tailcoop.init" "$I/etc/init.d/tailcoop"; chmod 755 "$I/etc/init.d/tailcoop"
chmod 700 "$I/etc/tailcoop"
sed -n '/^define Package\/tailcoop\/postinst/,/^endef/p' "$HERE/tailcoop/Makefile" | sed '1d;$d' | sed '/^\s*#!/d' > "$A/postinst-pkg"
[ -s "$A/postinst-pkg" ] || { echo "$0: no Package/tailcoop/postinst in tailcoop/Makefile" >&2; exit 1; }
# prerm / postrm live as plain files next to the init script (the ipk packs the same bytes).
for s in prerm postrm; do
	[ -s "$HERE/tailcoop/files/tailcoop.$s" ] || { echo "$0: missing tailcoop/files/tailcoop.$s" >&2; exit 1; }
	sed '/^\s*#!/d' "$HERE/tailcoop/files/tailcoop.$s" > "$A/$s-pkg"
done
wrap_script "$P" "$A" "$A/postinst-pkg" "$A/prerm-pkg" "$A/postrm-pkg"
seal "$P" "$I"
mkpkg "$P" "$A" "$I" \
	--info "arch:$ARCH" --info "license:GPL-2.0-only" --info "origin:$P" \
	--info "url:https://github.com/tailcoopdev/tailcoop-openwrt-client" --info "maintainer:Junjun Zhang <dev@tailcoop.uk>" \
	--info "depends:kmod-tun ip-full ca-bundle dnsmasq" \
	--info "description:TailCoop VPN client (userspace WireGuard + router integration)"

# ---- luci-app-tailcoop -----------------------------------------------------------------
# luci.mk's postinst for every LuCI package (luci 26.288): drop the LuCI caches and make rpcd
# re-read its ACL files. Without the reload a freshly installed page is "Access denied" until
# the next reboot; the reload restarts rpcd through procd, so open LuCI sessions are logged out.
P=luci-app-tailcoop; I=$W/$P/root; A=$W/$P/ctl
mkdir -p "$I/lib/apk/packages" "$A"
cat > "$A/postinst-pkg" <<'EOF'
[ -n "${IPKG_INSTROOT}" ] || { rm -f /tmp/luci-indexcache.*
	rm -rf /tmp/luci-modulecache/
	/etc/init.d/rpcd reload 2>/dev/null
	exit 0
}
EOF
# htdocs/<path> → /www/<path>, root/<path> → /<path>: exactly how luci.mk installs the app.
(cd "$HERE/luci-app-tailcoop" && find htdocs root -type f) | while IFS= read -r f; do
	case "$f" in
	htdocs/*) dest="$I/www/${f#htdocs/}" ;;
	root/*) dest="$I/${f#root/}" ;;
	esac
	mkdir -p "$(dirname "$dest")"
	cp "$HERE/luci-app-tailcoop/$f" "$dest"
	chmod 644 "$dest"
done
wrap_script "$P" "$A" "$A/postinst-pkg"
seal "$P" "$I"
mkpkg "$P" "$A" "$I" \
	--info "arch:noarch" --info "license:Apache-2.0" --info "origin:$P" \
	--info "url:https://github.com/tailcoopdev/tailcoop-openwrt-client" --info "maintainer:Junjun Zhang <dev@tailcoop.uk>" \
	--info "depends:luci-base tailcoop rpcd-mod-file" \
	--info "description:LuCI app for the TailCoop VPN client"

# ---- luci-i18n-tailcoop-<lang> ---------------------------------------------------------
# luci.mk's LuciTranslation package: the compiled catalogue under /usr/lib/lua/luci/i18n/ and
# an uci-defaults script that registers the language in luci.languages. default_postinst runs
# those scripts (see /lib/functions.sh), so the "auto" language detection and the language
# selector know the language right after the install. The files come from mkpkg i18n, the same
# ones the .ipk carries.
for D in "${5:-}"/*/; do
	[ -d "$D" ] || continue
	lcode=${D%/}; lcode=${lcode##*/}
	[ -f "$D/.label" ] || { echo "$0: no .label in $D" >&2; exit 1; }
	P=luci-i18n-tailcoop-$lcode; I=$W/$P/root; A=$W/$P/ctl
	mkdir -p "$I/lib/apk/packages" "$A"
	(cd "$D" && find . -type f ! -name .label) | while IFS= read -r f; do
		dest="$I/${f#./}"
		mkdir -p "$(dirname "$dest")"
		cp "$D/$f" "$dest"
		chmod 644 "$dest"
	done
	cp "$W/luci-app-tailcoop/ctl/postinst-pkg" "$A/postinst-pkg"
	wrap_script "$P" "$A" "$A/postinst-pkg"
	seal "$P" "$I"
	mkpkg "$P" "$A" "$I" \
		--info "arch:noarch" --info "license:Apache-2.0" --info "origin:luci-app-tailcoop" \
		--info "url:https://github.com/tailcoopdev/tailcoop-openwrt-client" --info "maintainer:Junjun Zhang <dev@tailcoop.uk>" \
		--info "depends:luci-app-tailcoop" \
		--info "description:Translation for luci-app-tailcoop - $(cat "$D/.label")"
done

ls -la "$OUT/tailcoop-$VER-r$REL.apk" "$OUT/luci-app-tailcoop-$VER-r$REL.apk"
[ -z "${5:-}" ] || ls -la "$OUT"/luci-i18n-tailcoop-*.apk
