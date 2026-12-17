#!/bin/sh
# SPDX-License-Identifier: GPL-2.0-only
# Install from the signed repository the way a router does, in stock OpenWrt rootfs containers of
# the supported generations, with dist/repo served by a plain HTTP server on a throwaway network:
#
#   ./verify-repo.sh                 # dist/repo, containers removed at the end
#   ./verify-repo.sh --keep          # keep them (docker exec tc-rel-2512 ...)
#   REPO=<dir> ./verify-repo.sh
#   PREV=<tree> ./verify-repo.sh   # PREV: the signed tree of the previous release - then
#                                  # the upgrade commands of the install documents are run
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
# the client binary is the built one, and the client answers in the language it is asked in;
# (4) 25.12 and 24.10, x86_64: a copy of the feed with one byte of the tailcoop package changed,
# served under the genuine, unchanged signed index, is refused - the signature covers the
#     package's checksum, so a mirror that was tampered with (or just broke) cannot slip a
#     different binary in. Nothing comes from the Internet for that: the copy is served by a
#     second httpd on the throwaway network, and the containers already hold the dependencies.
#
# Before any container: the package recipe stops without the binary hash (tailcoop/hash.mk), the
# install documents name the fingerprints of the keys this tree ships, and they name the same
# upgrade commands in both languages - with the package names on opkg, where `opkg upgrade`
# without them prints its usage and upgrades nothing (the release notes of 0.1.3 to 0.1.6 offered
# it without; nothing had read them). With PREV those commands are then run, from the previous
# release to this one, in a container per package manager generation.
# The containers are this script's own (fixed names, as ../e2e/run.sh does with owrt/wgmock).
set -eu
cd "$(dirname "$0")"

REPO=$(cd "${REPO:-dist/repo}" && pwd)
[ -f "$REPO/.tailcoop-openwrt-repo" ] || { echo "$REPO is not a tree made by release-repo.sh" >&2; exit 2; }
# PREV: the signed tree of the previous release (the dist/repo of its tag; optional). With it the
# upgrade commands the install documents name are run in containers that hold that release: a
# router on it has to arrive at this one with exactly what the documents say. Without it those
# commands are read as text only, and the run says so at the end.
PREV=${PREV:-}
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
TAMPER_HTTP=tc-rel-tamper
IMG_2512=${IMG_2512:-openwrt/rootfs:x86-64-25.12.6}
IMG_2512_ARM8=${IMG_2512_ARM8:-openwrt/rootfs:armsr-armv8-25.12.6}
IMG_2410=${IMG_2410:-openwrt/rootfs:x86-64-24.10.8}
IMG_2305=${IMG_2305:-openwrt/rootfs:x86-64-23.05.6}
SHA=$(shasum -a 256 dist/tailcoop-amd64 | cut -d' ' -f1)
SHA_ARM64=$(shasum -a 256 dist/tailcoop-arm64 | cut -d' ' -f1)

FP=$(ls "$REPO/keys" | grep -E '^[0-9a-f]{16}$' || true)
[ -n "$FP" ] || { echo "no opkg key (16 hex digits) in $REPO/keys" >&2; exit 2; }

cleanup() {
	docker rm -f $HTTP $TAMPER_HTTP tc-rel-prev tc-rel-2512 tc-rel-2512-upg tc-rel-2512-arm8 \
		tc-rel-2410 tc-rel-2410-upg tc-rel-2305 tc-rel-2305-upg >/dev/null 2>&1 || true
	docker network rm "$NET" >/dev/null 2>&1 || true
}
# On failure keep the containers for inspection (docker exec tc-rel-2512 ...).
TAMPER=
trap 'rc=$?; [ -n "$TAMPER" ] && rm -rf "$TAMPER"; if [ "$rc" = 0 ] && [ "$KEEP" = 0 ]; then cleanup; else echo "containers kept for inspection (rc=$rc)"; fi' EXIT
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

# ---- host-side checks: the recipe, the binary hash, the documents ----

# makefile_guard runs the recipe's Build/Configure as the SDK would, with the make variables
# substituted: this is the block that refuses to build without the hash of the binary tarball.
makefile_guard() { # makefile_guard <TAILCOOP_BIN_SHA256> <TAILCOOP_ALLOW_UNVERIFIED_BIN>
	sed -n '/^define Build\/Configure/,/^endef/p' tailcoop/Makefile | sed '1d;$d' \
		| sed -e "s|\$(TAILCOOP_BIN_SHA256)|$1|" -e "s|\$(TAILCOOP_ALLOW_UNVERIFIED_BIN)|$2|" | sh -s
}

step "package recipe: no build without the hash of the binary tarball"
[ -f tailcoop/hash.mk ] || fail "tailcoop/hash.mk is missing (build.sh writes it)"
BIN_SHA=$(sed -nE 's/^TAILCOOP_BIN_SHA256:=([0-9a-f]{64})$/\1/p' tailcoop/hash.mk)
[ -n "$BIN_SHA" ] || fail "tailcoop/hash.mk does not hold a 64-hex TAILCOOP_BIN_SHA256: $(cat tailcoop/hash.mk)"
[ "$BIN_SHA" = "$(shasum -a 256 "dist/tailcoop-$VERSION-bin.tar.gz" | cut -d' ' -f1)" ] \
	|| fail "tailcoop/hash.mk names $BIN_SHA, which is not the hash of dist/tailcoop-$VERSION-bin.tar.gz"
# The public source tree carries hash.mk (the hash of a published file) and must not ignore it.
# The two files are this repository's (the tree that exports); the exported tree does not have them.
if [ -f publish/export.py ]; then
	grep -q '^/tailcoop/hash.mk$' publish/public/gitignore && fail "publish/public/gitignore still ignores tailcoop/hash.mk"
	grep -q 'tailcoop/hash.mk' publish/export.py || fail "publish/export.py does not export tailcoop/hash.mk"
fi
makefile_guard "" "" 2>/dev/null && fail "the recipe builds with an empty TAILCOOP_BIN_SHA256"
echo "ok: an empty hash stops the build"
makefile_guard "" 1 || fail "TAILCOOP_ALLOW_UNVERIFIED_BIN=1 does not let an explicit local build through"
echo "ok: TAILCOOP_ALLOW_UNVERIFIED_BIN=1 is the explicit way out"
makefile_guard "$BIN_SHA" "" || fail "the recipe refuses the released hash"
echo "ok: the released hash builds"

step "install documents name the fingerprints of the keys this tree ships"
for k in tailcoop.pem "$FP"; do
	sum=$(shasum -a 256 "$REPO/keys/$k" | cut -d' ' -f1)
	for doc in README.md README.zh-cn.md; do
		grep -qF "$sum" "$REPO/$doc" \
			|| fail "$REPO/$doc does not name the SHA-256 of keys/$k ($sum): the out-of-band fingerprints are stale"
	done
	echo "ok: keys/$k  $sum"
done

step "the install documents name the upgrade commands, and on opkg they name the packages"
# The lines are taken as a reader copies them from the code block of the documents. `opkg upgrade`
# takes package names: without them it prints its usage and upgrades nothing (24.10.8, 23.05.6).
upg_lines() { grep -E '^(apk|opkg) update && [a-z]+ upgrade' "$1" | sed 's/[[:space:]]*#.*$//; s/[[:space:]]*$//'; }
EN_UPG=$(upg_lines "$REPO/README.md")
[ -n "$EN_UPG" ] || fail "$REPO/README.md has no line 'apk update && ... upgrade' or 'opkg update && ... upgrade'"
[ "$EN_UPG" = "$(upg_lines "$REPO/README.zh-cn.md")" ] || fail "the upgrade lines differ between README.md and README.zh-cn.md"
APK_UPG=$(printf '%s\n' "$EN_UPG" | grep '^apk ' | head -n 1)
OPKG_UPG=$(printf '%s\n' "$EN_UPG" | grep '^opkg ' | head -n 1)
[ -n "$APK_UPG" ] && [ -n "$OPKG_UPG" ] || fail "the documents name one line for apk and one for opkg: $(printf '%s' "$EN_UPG")"
[ "$OPKG_UPG" = "opkg update && opkg upgrade tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn" ] \
	|| fail "the opkg line does not end in the three package names: $OPKG_UPG"
# And nowhere else either: a line broken over two lines reads as one here.
for doc in README.md README.zh-cn.md; do
	if tr '\n' ' ' < "$REPO/$doc" | grep -qE '`opkg +update +&& +opkg +upgrade`'; then
		fail "$REPO/$doc names \`opkg update && opkg upgrade\` without the packages somewhere"
	fi
done
echo "ok: $APK_UPG"
echo "ok: $OPKG_UPG"
echo "ok: no sentence of either document offers opkg upgrade without the packages"

flip_byte() { # flip_byte <file>: change exactly one byte in the middle of the file
	f=$1
	size=$(stat -f %z "$f" 2>/dev/null || stat -c %s "$f")
	off=$((size / 2))
	b=$(dd if="$f" bs=1 skip="$off" count=1 2>/dev/null | od -An -tu1 | tr -d ' \n')
	printf "\\$(printf '%03o' $(((b + 1) % 256)))" | dd of="$f" bs=1 seek="$off" conv=notrunc 2>/dev/null
}

tampered_feed() { # tampered_feed <apk|opkg>: copy the x86_64 feed, change one byte of the tailcoop package
	mkdir -p "$TAMPER/$1"
	cp -R "$REPO/$1/$ARCH" "$TAMPER/$1/"
	# the directory is named after the package manager, the file after the package format
	case $1 in apk) ext=apk ;; opkg) ext=ipk ;; *) fail "tampered_feed: $1" ;; esac
	pkg=$(ls "$TAMPER/$1/$ARCH"/tailcoop*."$ext")
	flip_byte "$pkg"
	cmp -s "$pkg" "$REPO/$1/$ARCH/$(basename "$pkg")" && fail "flip_byte left $pkg unchanged"
	echo "  tampered: $1/$ARCH/$(basename "$pkg")"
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
	# it now and then condemned feeds that are reachable. On a loaded machine the failures come
	# in runs (a release met four in a row, twice), so the update is given up to 12 tries.
	# The update runs to its end before its output is read. Read through a pipe that closes at
	# the first failure (grep -q), opkg is cut off mid-update: the lists after the failing one
	# are never fetched in that try, and it goes on as an orphan holding the lock, which the next
	# try meets ("Could not obtain administrative lock" - words that are not looked for, so not
	# a verdict either; seen as four opkg at once in a container). An opkg left over is waited
	# for, and the exit status counts.
	try=0
	while :; do
		verdict=$(ctr "$1" 'while pidof opkg >/dev/null 2>&1; do sleep 2; done
			opkg update >/tmp/opkg-update.out 2>&1
			if [ $? -eq 0 ] && ! grep -q "Failed to download" /tmp/opkg-update.out; then echo reachable; else echo FAILED; fi')
		if [ "$verdict" = "reachable" ]; then break; fi
		try=$((try + 1))
		if [ "$try" -ge 12 ]; then break; fi
		echo "note: an official list did not download (attempt $try): $(ctr "$1" 'grep -m1 "Failed to download\|Could not obtain" /tmp/opkg-update.out' | sed 's/.*Failed to download //' | cut -c1-150), updating again"
		sleep 5
	done
	label="official feeds reachable (kmod-tun and ip-full come from there)${2:+, archive.openwrt.org}"
	if [ "$verdict" != "reachable" ]; then fail "$label: expected 'reachable' in: $verdict"; fi
	echo "ok: $label"
}

# One opkg generation: the list's signature decides whether the feed exists for opkg at all.
# `opkg install tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn`, then the check that all three
# are installed - each by its own line, so that luci-app-tailcoop's cannot pass for tailcoop's.
opkg_install_all() { # opkg_install_all <container>
	c=$1
	expect_in "$c" "opkg install luci-app-tailcoop luci-i18n-tailcoop-zh-cn" "Configuring luci-i18n-tailcoop-zh-cn" -- \
		'opkg install luci-app-tailcoop luci-i18n-tailcoop-zh-cn'
	# A dependency of tailcoop that does not download (the official mirrors answer 503 now and then)
	# leaves tailcoop out while the two packages asked for are installed anyway: opkg collects the
	# error instead of stopping. Say so and try again, with the official lists from the archive.
	# On a bad day the second try met the next such error (three runs of one release), so a
	# download error is tried again, up to five times; any other outcome is a verdict. The
	# "installed" checks below say it when it never worked.
	for attempt in 2 3 4 5 6; do
		[ -n "$(ctr "$c" 'opkg list-installed | grep "^tailcoop - "')" ] && break
		[ "$attempt" = 2 ] && echo "note: the first attempt left tailcoop out: $(ctr "$c" 'opkg install --noaction tailcoop 2>&1 | grep -E "^ \* " | head -n 3' | tr '\n' ' ' | cut -c1-260)"
		official_feeds "$c" archive
		# Named explicitly: opkg takes the two already installed packages for up to date and does
		# not look at their dependency again.
		label="opkg install tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn, attempt $attempt"
		out=$(ctr "$c" 'opkg install tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn')
		if printf '%s\n' "$out" | grep -qF "Configuring tailcoop"; then echo "ok: $label"; break; fi
		printf '%s\n' "$out" | grep -q "Failed to download" || fail "$label: expected 'Configuring tailcoop' in: $(printf '%s' "$out" | tail -c 700)"
		echo "note: a dependency did not download (attempt $attempt): $(printf '%s\n' "$out" | grep -m1 'Failed to download' | sed 's/.*Failed to download //' | cut -c1-150)"
		sleep 5
	done
	for p in tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn; do
		expect_in "$c" "installed: $p" "$p - " -- "opkg list-installed | grep '^$p - '"
	done
}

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
	opkg_install_all "$c"
	installed_ok "$c" "$SHA"
}

# One opkg generation, after the signed install: a package replaced under the unchanged signed
# list is refused (the SHA256sum in the list is what opkg checks the download against).
opkg_tamper() { # opkg_tamper <container>
	c=$1
	pkg=$(basename "$(ls "$TAMPER/opkg/$ARCH"/tailcoop_*_"$ARCH".ipk)")
	ctr "$c" "sed -i 's|http://$HTTP/|http://$TAMPER_HTTP/|' /etc/opkg/customfeeds.conf"
	expect_in "$c" "the signed list of the tampered copy is still accepted" "Signature check passed" -- 'opkg update'
	expect_in "$c" "the server hands out the changed bytes" "$(shasum -a 256 "$TAMPER/opkg/$ARCH/$pkg" | cut -d' ' -f1)" -- \
		"wget -qO- http://$TAMPER_HTTP/opkg/$ARCH/$pkg | sha256sum"
	refused_in "$c" "the changed package is refused" -- 'opkg install --force-reinstall tailcoop'
	expect_in "$c" "and opkg says why" "mismatch" -- 'opkg install --force-reinstall tailcoop 2>&1 || true'
	# opkg removes the installed package before it downloads the replacement it was asked to
	# reinstall (24.10.8: "Removing package tailcoop from root..." comes first), so a refused
	# --force-reinstall can leave no client behind; apk keeps the installed one, and a plain
	# `opkg upgrade` downloads first and keeps it. What must never happen is the changed file
	# being what is installed.
	expect_in "$c" "the signed client is what is installed, or nothing - never the changed one" ok -- \
		"if [ -e /usr/bin/tailcoop ] && ! sha256sum /usr/bin/tailcoop | grep -q $SHA; then exit 1; fi; echo ok"
}

step "repository on a plain HTTP server (what a GitHub raw URL is as well)"
docker network create "$NET" >/dev/null
docker run -d --name "$HTTP" --network "$NET" -v "$REPO":/www:ro busybox httpd -f -p 80 -h /www >/dev/null
expect_in "$HTTP" "served" "TailCoop OpenWrt packages" -- "wget -qO- http://127.0.0.1/BUILD-INFO.txt"

# The tampered copies of the x86_64 feeds (one byte of each tailcoop package changed) on a second
# httpd of the same network: what a mirror that was tampered with serves under the genuine index.
TAMPER=$(mktemp -d)
tampered_feed apk
tampered_feed opkg
docker run -d --name "$TAMPER_HTTP" --network "$NET" -v "$TAMPER":/www:ro busybox httpd -f -p 80 -h /www >/dev/null

# ---- 25.12: apk ----
step "25.12 (apk, x86_64): the index signature decides"
docker run -d --privileged --platform linux/amd64 --name tc-rel-2512 --network "$NET" "$IMG_2512" sleep infinity >/dev/null
expect_in tc-rel-2512 "stock image" "25.12" -- 'cat /etc/openwrt_release'
apk_feed tc-rel-2512 "$ARCH" "$SHA"

step "25.12 (apk): a package replaced under the unchanged signed index is refused"
pkg=$(basename "$(ls "$TAMPER/apk/$ARCH"/tailcoop-*.apk)")
ctr tc-rel-2512 "echo 'http://$TAMPER_HTTP/apk/$ARCH/packages.adb' > /etc/apk/repositories.d/tailcoop.list"
expect_in tc-rel-2512 "the signed index of the tampered copy is still accepted" "OK:" -- 'apk update'
expect_in tc-rel-2512 "the server hands out the changed bytes" "$(shasum -a 256 "$TAMPER/apk/$ARCH/$pkg" | cut -d' ' -f1)" -- \
	"wget -qO- http://$TAMPER_HTTP/apk/$ARCH/$pkg | sha256sum"
# The genuine package of the first installation must not come from a cache this time.
ctr tc-rel-2512 'rm -rf /etc/apk/cache /var/cache/apk /tmp/cache/apk 2>/dev/null'
refused_in tc-rel-2512 "the changed package is refused" -- 'apk fix --reinstall tailcoop'
expect_in tc-rel-2512 "the installed client is still the signed one" "$SHA" -- 'sha256sum /usr/bin/tailcoop'

step "25.12 (apk, arm64): the same through the stock armv8 image"
docker run -d --privileged --name tc-rel-2512-arm8 --network "$NET" "$IMG_2512_ARM8" sleep infinity >/dev/null
expect_in tc-rel-2512-arm8 "stock image" "DISTRIB_ARCH='$ARM_ARCH'" -- 'cat /etc/openwrt_release'
apk_feed tc-rel-2512-arm8 "$ARM_ARCH" "$SHA_ARM64"

# ---- 24.10: opkg ----
step "24.10 (opkg): Packages.sig decides"
docker run -d --privileged --platform linux/amd64 --name tc-rel-2410 --network "$NET" "$IMG_2410" sleep infinity >/dev/null
expect_in tc-rel-2410 "stock image" "24.10" -- 'cat /etc/openwrt_release'
opkg_feed tc-rel-2410
step "24.10 (opkg): a package replaced under the unchanged signed list is refused"
opkg_tamper tc-rel-2410

# ---- 23.05: opkg ----
step "23.05 (opkg): the oldest release still in use"
docker run -d --privileged --platform linux/amd64 --name tc-rel-2305 --network "$NET" "$IMG_2305" sleep infinity >/dev/null
expect_in tc-rel-2305 "stock image" "23.05" -- 'cat /etc/openwrt_release'
opkg_feed tc-rel-2305
step "23.05 (opkg): a package replaced under the unchanged signed list is refused"
opkg_tamper tc-rel-2305

# ---- the upgrade path: only with PREV=<signed tree of the previous release> ----
if [ -z "$PREV" ]; then
	echo
	echo "note: the upgrade commands were checked as text only - PREV=<tree of the previous release> also runs them"
else
	PREV=$(cd "$PREV" && pwd)
	[ -f "$PREV/.tailcoop-openwrt-repo" ] || fail "PREV=$PREV is not a tree made by release-repo.sh"
	PREV_VER=$(sed -nE 's/^TailCoop OpenWrt packages ([0-9.]+)-[0-9]+$/\1/p' "$PREV/BUILD-INFO.txt")
	[ -n "$PREV_VER" ] || fail "$PREV/BUILD-INFO.txt does not name a package version"
	[ "$PREV_VER" != "$VERSION" ] || fail "PREV=$PREV is this release ($VERSION): the previous one is needed"
	docker run -d --name tc-rel-prev --network "$NET" -v "$PREV":/www:ro busybox httpd -f -p 80 -h /www >/dev/null
	expect_in tc-rel-prev "the previous release is served" "packages $PREV_VER-" -- 'wget -qO- http://127.0.0.1/BUILD-INFO.txt'

	step "25.12 (apk, x86_64): the documented command takes $PREV_VER to $VERSION"
	c=tc-rel-2512-upg
	docker run -d --privileged --platform linux/amd64 --name "$c" --network "$NET" "$IMG_2512" sleep infinity >/dev/null
	ctr "$c" 'mkdir -p /var/lock'
	ctr "$c" "echo 'http://tc-rel-prev/apk/$ARCH/packages.adb' > /etc/apk/repositories.d/tailcoop.list"
	ctr "$c" 'wget -qO /etc/apk/keys/tailcoop.pem http://tc-rel-prev/keys/tailcoop.pem'
	expect_in "$c" "apk update from the previous release" "OK:" -- 'apk update'
	expect_in "$c" "the previous release, installed by name as the documents install" "tailcoop-$PREV_VER-r" -- \
		'apk add luci-app-tailcoop luci-i18n-tailcoop-zh-cn >/dev/null 2>&1; apk info tailcoop'
	ctr "$c" "echo 'http://$HTTP/apk/$ARCH/packages.adb' > /etc/apk/repositories.d/tailcoop.list"
	expect_in "$c" "the documented apk line brings this release" "Upgrading tailcoop ($PREV_VER-r" -- "$APK_UPG"
	expect_in "$c" "and the client is this release" "tailcoop-$VERSION-r" -- 'apk info tailcoop'
	installed_ok "$c" "$SHA"

	for gen in 2410 2305; do
		name=$(echo "$gen" | sed 's/\(..\)\(..\)/\1.\2/')
		eval "img=\$IMG_$gen"
		c=tc-rel-$gen-upg
		step "$name (opkg): the documented command takes $PREV_VER to $VERSION"
		docker run -d --privileged --platform linux/amd64 --name "$c" --network "$NET" "$img" sleep infinity >/dev/null
		ctr "$c" 'mkdir -p /var/lock'
		official_feeds "$c"
		ctr "$c" "echo 'src/gz tailcoop http://tc-rel-prev/opkg/$ARCH' >> /etc/opkg/customfeeds.conf"
		ctr "$c" "mkdir -p /etc/opkg/keys && wget -qO /etc/opkg/keys/$FP http://tc-rel-prev/keys/$FP"
		expect_in "$c" "opkg update from the previous release" "/opkg/$ARCH/Packages.gz" -- 'opkg update'
		opkg_install_all "$c"
		expect_in "$c" "the previous release is what got installed" "tailcoop - $PREV_VER-" -- "opkg list-installed | grep '^tailcoop - '"
		ctr "$c" "sed -i 's|http://tc-rel-prev/|http://$HTTP/|' /etc/opkg/customfeeds.conf"
		expect_in "$c" "opkg update sees this release" "Signature check passed" -- 'opkg update'
		# The line begins with `opkg update`, which also asks the official feeds for their lists: one
		# that does not download just then makes it end with "Collected errors", and the line stops
		# there (`&&`), as it does on a router. The install documents say to run it again: the lists
		# that did download are kept, so every run gets further. Anything else than a list that did
		# not download is a verdict.
		n=0
		while :; do
			out=$(ctr "$c" "$OPKG_UPG")
			if printf '%s\n' "$out" | grep -qF "Upgrading tailcoop on root from $PREV_VER-"; then
				echo "ok: the documented opkg line brings this release"
				break
			fi
			n=$((n + 1))
			if [ "$n" -ge 8 ] || ! printf '%s\n' "$out" | grep -q "Failed to download"; then
				fail "the documented opkg line brings this release: expected 'Upgrading tailcoop on root from $PREV_VER-' in: $(printf '%s' "$out" | tail -c 700)"
			fi
			echo "note: an official list did not download in the documented line (attempt $n), running it again"
			sleep 5
		done
		expect_in "$c" "and the client is this release" "tailcoop - $VERSION-" -- 'opkg list-installed | grep tailcoop'
		installed_ok "$c" "$SHA"
	done
fi

echo
echo "ALL REPOSITORY CHECKS PASSED"
