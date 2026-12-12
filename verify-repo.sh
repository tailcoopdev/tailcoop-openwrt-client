#!/bin/sh
# SPDX-License-Identifier: GPL-2.0-only
# Install from the signed repository the way a router does, in stock OpenWrt rootfs containers of
# the supported generations, with dist/repo served by a plain HTTP server on a throwaway network:
#
#   ./verify-repo.sh                 # dist/repo, containers removed at the end
#   ./verify-repo.sh --keep          # keep them (docker exec tc-rel-2512 ...)
#   REPO=<dir> ./verify-repo.sh
#
#   25.12  apk   key -> /etc/apk/keys/tailcoop.pem, the feed is the index file (packages.adb)
#          (x86_64, and arm64 through the stock armv8 image: apk checks the package's
#           architecture against the device's list)
#   24.10  opkg  key -> /etc/opkg/keys/<fingerprint>, the feed is the directory (Packages + .sig)
#   23.05  opkg  the same
#
# Each generation: (1) without the feed key the feed is refused - the signature is what makes the
# repository trustworthy, so that is checked before anything is installed; (2) with the key,
# `apk add` / `opkg install luci-app-tailcoop luci-i18n-tailcoop-zh-cn` pulls tailcoop and the
# dependencies that are not in this repository (kmod-tun, ip-full, luci-base, ...) from the
# official feeds of the same release, so the containers need Internet access (from
# archive.openwrt.org when downloads.openwrt.org does not serve that release at the moment);
# (3) the files are
# where the packages put them - an earlier ipk container format installed packages with no file
# at all, which only a check of the files catches - the language pack registered its language,
# the client binary is the built one, and the client answers in the language it is asked in.
#
# The containers are this script's own (fixed names, as ../e2e/run.sh does with owrt/wgmock).
set -eu
cd "$(dirname "$0")"

REPO=$(cd "${REPO:-dist/repo}" && pwd)
[ -f "$REPO/.tailcoop-openwrt-repo" ] || { echo "$REPO is not a tree made by release-repo.sh" >&2; exit 2; }
VERSION=$(sed -nE 's/^const version = "([^"]+)".*/\1/p' daemon.go)
ARCH=x86_64
ARM_ARCH=aarch64_generic
KEEP=0
for a in "$@"; do
	case "$a" in
	--keep) KEEP=1 ;;
	*) echo "usage: [REPO=<dir>] $0 [--keep]" >&2; exit 2 ;;
	esac
done

NET=tc-rel
HTTP=tc-rel-http
IMG_2512=${IMG_2512:-openwrt/rootfs:x86-64-25.12.6}
IMG_2512_ARM8=${IMG_2512_ARM8:-openwrt/rootfs:armsr-armv8-25.12.6}
IMG_2410=${IMG_2410:-openwrt/rootfs:x86-64-24.10.8}
IMG_2305=${IMG_2305:-openwrt/rootfs:x86-64-23.05.6}
SHA=$(shasum -a 256 dist/tailcoop-amd64 | cut -d' ' -f1)
SHA_ARM64=$(shasum -a 256 dist/tailcoop-arm64 | cut -d' ' -f1)

FP=$(ls "$REPO/keys" | grep -E '^[0-9a-f]{16}$' || true)
[ -n "$FP" ] || { echo "no opkg key (16 hex digits) in $REPO/keys" >&2; exit 2; }

cleanup() {
	docker rm -f $HTTP tc-rel-2512 tc-rel-2512-arm8 tc-rel-2410 tc-rel-2305 >/dev/null 2>&1 || true
	docker network rm "$NET" >/dev/null 2>&1 || true
}
# On failure keep the containers for inspection (docker exec tc-rel-2512 ...).
trap 'rc=$?; if [ "$rc" = 0 ] && [ "$KEEP" = 0 ]; then cleanup; else echo "containers kept for inspection (rc=$rc)"; fi' EXIT
# A failed run keeps its containers; they are this script's own, so the next run takes the names back.
cleanup

fail() { echo "FAIL: $*" >&2; exit 1; }
step() { echo; echo "=== $* ==="; }
ctr() { docker exec "$1" sh -c "$2" 2>&1 || true; }
expect_in() { # expect_in <container> "label" "needle" -- script
	c=$1 label=$2 needle=$3; shift 4
	out=$(ctr "$c" "$*")
	printf '%s\n' "$out" | grep -qF -- "$needle" || fail "$label: expected '$needle' in: $(printf '%s' "$out" | tail -c 700)"
	echo "ok: $label"
}
refute_in() { # refute_in <container> "label" "needle" -- script
	c=$1 label=$2 needle=$3; shift 4
	out=$(ctr "$c" "$*")
	printf '%s' "$out" | grep -qF -- "$needle" && fail "$label: did not expect '$needle' in: $(printf '%s' "$out" | tail -c 700)"
	echo "ok: $label"
}
refused_in() { # refused_in <container> "label" -- script : the command has to fail
	c=$1 label=$2; shift 3
	if docker exec "$c" sh -c "$*" >/dev/null 2>&1; then
		fail "$label: the command succeeded"
	fi
	echo "ok: $label"
}

# One apk generation: the index signature decides whether the feed exists at all.
apk_feed() { # apk_feed <container> <feed directory (DISTRIB_ARCH)> <sha256 of the built binary>
	c=$1 archdir=$2 sha=$3
	ctr "$c" "echo 'http://$HTTP/apk/$archdir/packages.adb' > /etc/apk/repositories.d/tailcoop.list"
	refused_in "$c" "without the key apk refuses the feed" -- 'apk update'
	expect_in "$c" "apk says the signature is the reason" "UNTRUSTED" -- 'apk update 2>&1 || true'
	refused_in "$c" "without the key nothing installs from it" -- 'apk add luci-app-tailcoop'
	ctr "$c" "wget -qO /etc/apk/keys/tailcoop.pem http://$HTTP/keys/tailcoop.pem"
	expect_in "$c" "apk update with the key" "OK:" -- 'apk update'
	expect_in "$c" "the feed offers the language pack" "luci-i18n-tailcoop-zh-cn" -- 'apk search tailcoop'
	expect_in "$c" "apk add luci-app-tailcoop luci-i18n-tailcoop-zh-cn" "luci-i18n-tailcoop-zh-cn" -- \
		'apk add luci-app-tailcoop luci-i18n-tailcoop-zh-cn'
	for p in tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn; do
		# `apk info -e <name>` prints the name (and succeeds) only for an installed package
	expect_in "$c" "installed: $p" "$p" -- "apk info -e $p"
	done
	installed_ok "$c" "$sha"
}

# What has to be true after `luci-app-tailcoop luci-i18n-tailcoop-zh-cn` was installed, everywhere.
installed_ok() { # installed_ok <container> <sha256 of the built client binary>
	c=$1 sha=$2
	expect_in "$c" "the client binary is the built one" "$sha" -- 'sha256sum /usr/bin/tailcoop'
	# The file belongs to the package in the manager's own records (the ipk container defect left
	# packages "installed" with an empty file list).
	if docker exec "$c" sh -c 'command -v apk' >/dev/null 2>&1; then
		expect_in "$c" "the package manager recorded the file" "is owned by tailcoop" -- 'apk info -W /usr/bin/tailcoop'
	else
		expect_in "$c" "the package manager recorded the file" "recorded" -- \
			'grep -qx "/usr/bin/tailcoop" /usr/lib/opkg/info/tailcoop.list && echo recorded'
	fi
	expect_in "$c" "service script" "tailcoop" -- 'ls /etc/init.d/ | grep tailcoop'
	expect_in "$c" "rpcd ACL" "luci-app-tailcoop" -- 'ls /usr/share/rpcd/acl.d/'
	expect_in "$c" "LuCI view" "overview.js" -- 'ls /www/luci-static/resources/view/tailcoop/'
	expect_in "$c" "zh-cn catalogue" "tailcoop.zh-cn.lmo" -- 'ls /usr/lib/lua/luci/i18n/'
	expect_in "$c" "language registered (LuCI language menu, auto detection)" "简体中文" -- 'uci -q get luci.languages.zh_cn'
	refute_in "$c" "one-shot uci-defaults script removed" "luci-i18n" -- 'ls /etc/uci-defaults/'
	expect_in "$c" "client texts in English" "System clock" -- "tailcoop rpc doctor '{\"lang\":\"en\"}'"
	expect_in "$c" "client texts in Chinese" "系统时间" -- 'tailcoop rpc doctor'
}

# kmod-tun and ip-full come from the official feeds of the same release. downloads.openwrt.org does
# not serve every older release at every time (23.05.6 answered 503 for its lists for a while): the
# container then takes the same official lists from archive.openwrt.org, so that the check does not
# depend on which mirror is up.
official_feeds() { # official_feeds <container> [archive]: from archive.openwrt.org in any case
	if [ "${2:-}" = archive ] || [ "$(ctr "$1" 'opkg update 2>&1 | grep -c "Failed to download"' | tail -n 1)" != "0" ]; then
		ctr "$1" "sed -i 's|https://downloads.openwrt.org/|https://archive.openwrt.org/|' /etc/opkg/distfeeds.conf"
	fi
	# A list that fails now and then inside Docker ("wget returned 4", "Failed to send request:
	# Operation not permitted") is fetched again by the next update: a repeated update is
	# harmless, a missing list is not. The verdict is part of that: as one more separate update
	# it now and then condemned feeds that are reachable.
	try=0
	while :; do
		verdict=$(ctr "$1" 'opkg update 2>&1 | grep -q "Failed to download" && echo FAILED || echo reachable')
		if [ "$verdict" = "reachable" ]; then break; fi
		try=$((try + 1))
		if [ "$try" -ge 4 ]; then break; fi
		echo "note: an official list did not download (attempt $try), updating again"
		sleep 3
	done
	label="official feeds reachable (kmod-tun and ip-full come from there)${2:+, archive.openwrt.org}"
	if [ "$verdict" != "reachable" ]; then fail "$label: expected 'reachable' in: $verdict"; fi
	echo "ok: $label"
}

# One opkg generation: the list's signature decides whether the feed exists for opkg at all.
opkg_feed() { # opkg_feed <container>
	c=$1
	# The rootfs image has no /var/lock: on a router boot creates it before opkg runs.
	ctr "$c" 'mkdir -p /var/lock'
	official_feeds "$c"
	ctr "$c" "echo 'src/gz tailcoop http://$HTTP/opkg/$ARCH' >> /etc/opkg/customfeeds.conf"
	expect_in "$c" "opkg update reaches the feed" "/opkg/$ARCH/Packages.gz" -- 'opkg update'
	expect_in "$c" "without the key opkg rejects the list" "Signature check failed" -- 'opkg update'
	refute_in "$c" "the rejected list is not kept" "tailcoop" -- 'ls /var/opkg-lists/'
	refused_in "$c" "without the key nothing installs from it" -- 'opkg install luci-app-tailcoop'
	expect_in "$c" "and opkg says why" "Unknown package 'luci-app-tailcoop'" -- 'opkg install luci-app-tailcoop 2>&1 || true'
	ctr "$c" "mkdir -p /etc/opkg/keys && wget -qO /etc/opkg/keys/$FP http://$HTTP/keys/$FP"
	expect_in "$c" "opkg update with the key" "Signature check passed" -- 'opkg update'
	expect_in "$c" "opkg install luci-app-tailcoop luci-i18n-tailcoop-zh-cn" "Configuring luci-i18n-tailcoop-zh-cn" -- \
		'opkg install luci-app-tailcoop luci-i18n-tailcoop-zh-cn'
	# A dependency of tailcoop that does not download (the official mirrors answer 503 now and then)
	# leaves tailcoop out while the two packages asked for are installed anyway: opkg collects the
	# error instead of stopping. Say so and try again, with the official lists from the archive.
	for attempt in 2 3; do
		[ -n "$(ctr "$c" 'opkg list-installed | grep "^tailcoop - "')" ] && break
		echo "note: the first attempt left tailcoop out: $(ctr "$c" 'opkg install --noaction tailcoop 2>&1 | grep -E "^ \* " | head -n 3' | tr '\n' ' ' | cut -c1-260)"
		official_feeds "$c" archive
		# Named explicitly: opkg takes the two already installed packages for up to date and does
		# not look at their dependency again.
		expect_in "$c" "opkg install tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn, attempt $attempt" "Configuring tailcoop" -- \
			'opkg install tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn'
	done
	for p in tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn; do
		expect_in "$c" "installed: $p" "$p - " -- "opkg list-installed | grep '^$p - '"
	done
	installed_ok "$c" "$SHA"
}

step "repository on a plain HTTP server (what a GitHub raw URL is as well)"
docker network create "$NET" >/dev/null
docker run -d --name "$HTTP" --network "$NET" -v "$REPO":/www:ro busybox httpd -f -p 80 -h /www >/dev/null
expect_in "$HTTP" "served" "TailCoop OpenWrt packages" -- "wget -qO- http://127.0.0.1/BUILD-INFO.txt"

# ---- 25.12: apk ----
step "25.12 (apk, x86_64): the index signature decides"
docker run -d --privileged --platform linux/amd64 --name tc-rel-2512 --network "$NET" "$IMG_2512" sleep infinity >/dev/null
expect_in tc-rel-2512 "stock image" "25.12" -- 'cat /etc/openwrt_release'
apk_feed tc-rel-2512 "$ARCH" "$SHA"

step "25.12 (apk, arm64): the same through the stock armv8 image"
docker run -d --privileged --name tc-rel-2512-arm8 --network "$NET" "$IMG_2512_ARM8" sleep infinity >/dev/null
expect_in tc-rel-2512-arm8 "stock image" "DISTRIB_ARCH='$ARM_ARCH'" -- 'cat /etc/openwrt_release'
apk_feed tc-rel-2512-arm8 "$ARM_ARCH" "$SHA_ARM64"

# ---- 24.10: opkg ----
step "24.10 (opkg): Packages.sig decides"
docker run -d --privileged --platform linux/amd64 --name tc-rel-2410 --network "$NET" "$IMG_2410" sleep infinity >/dev/null
expect_in tc-rel-2410 "stock image" "24.10" -- 'cat /etc/openwrt_release'
opkg_feed tc-rel-2410

# ---- 23.05: opkg ----
step "23.05 (opkg): the oldest release still in use"
docker run -d --privileged --platform linux/amd64 --name tc-rel-2305 --network "$NET" "$IMG_2305" sleep infinity >/dev/null
expect_in tc-rel-2305 "stock image" "23.05" -- 'cat /etc/openwrt_release'
opkg_feed tc-rel-2305

echo
echo "ALL REPOSITORY CHECKS PASSED"
