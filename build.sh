#!/bin/sh
# SPDX-License-Identifier: GPL-2.0-only
# Build TailCoop for OpenWrt end to end:
#   dist/tailcoop-<goarch>                     static binaries for every router arch
#   dist/tailcoop-freebsd-amd64                 OPNsense (FreeBSD) build, same sources
#   dist/tailcoop-<ver>-bin.tar.gz             SDK source tarball (tailcoop/Makefile downloads it)
#   dist/tailcoop_<ver>-1_<ARCH>.ipk           opkg packages (OpenWrt 23.05 / 24.10)
#   dist/luci-app-tailcoop_<ver>-1_all.ipk     LuCI app (its source strings are English)
#   dist/luci-i18n-tailcoop-zh-cn_<ver>-1_all.ipk  zh-cn language pack for it (more: po/<lang>/)
#   dist/i18n-root/                             the language pack's file tree, for apk-mkpkg.sh
# apk-based releases (25.12+) build from tailcoop/ + luci-app-tailcoop/ with the SDK.
set -eu
cd "$(dirname "$0")"

VERSION=$(sed -nE 's/^const version = "([^"]+)".*/\1/p' daemon.go)
RELEASE=1
DIST=dist
mkdir -p "$DIST"

# -buildvcs=false: what a binary records is the source, not the checkout it was built in. With
# the stamp on, two checkouts of the same source (another commit, a modified tree) give two
# different files, and then neither the package repository's "built from the tag, byte-identical"
# nor tailcoop/hash.mk (the hash of the tarball built from the tag) can hold.
build() {
	goos=$1
	goarch=$2
	shift 2
	name=$goarch
	[ "$goos" = linux ] || name="$goos-$goarch"
	env CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" "$@" go build -trimpath -buildvcs=false -ldflags="-s -w" -o "$DIST/tailcoop-$name" .
}

build linux amd64
build linux arm64
build linux mipsle GOMIPS=softfloat
build linux mips GOMIPS=softfloat
build linux arm GOARM=7
build linux riscv64
build freebsd amd64 # OPNsense

go run ./mkpkg bintar -version "$VERSION" -dir "$DIST" -out "$DIST/tailcoop-$VERSION-bin.tar.gz"
sha=$(shasum -a 256 "$DIST/tailcoop-$VERSION-bin.tar.gz" | cut -d' ' -f1)
echo "TAILCOOP_BIN_SHA256:=$sha" > tailcoop/hash.mk

for pair in x86_64:amd64 aarch64_generic:arm64 aarch64_cortex-a53:arm64 aarch64_cortex-a72:arm64 \
	mipsel_24kc:mipsle mips_24kc:mips arm_cortex-a7_neon-vfpv4:arm arm_cortex-a15_neon-vfpv4:arm \
	riscv64_riscv64:riscv64; do
	arch=${pair%%:*}
	go=${pair##*:}
	go run ./mkpkg ipk -version "$VERSION" -arch "$arch" -bin "$DIST/tailcoop-$go" \
		-init tailcoop/files/tailcoop.init -out "$DIST/tailcoop_${VERSION}-${RELEASE}_${arch}.ipk"
done
go run ./mkpkg luci -version "$VERSION" -src luci-app-tailcoop -out "$DIST/luci-app-tailcoop_${VERSION}-${RELEASE}_all.ipk"
# The LuCI app follows the LuCI language: English source strings, translations shipped as
# luci.mk-style language packs (luci-i18n-tailcoop-<lang>, one per po/<lang>/ directory). The
# catalogue is compiled here, so apk-mkpkg.sh packs the very same files (dist/i18n-root).
for po in luci-app-tailcoop/po/*/tailcoop.po; do
	lang=${po#luci-app-tailcoop/po/}; lang=${lang%%/*}
	[ "$lang" = templates ] && continue
	case "$lang" in
		zh-cn) label="简体中文 (Simplified Chinese)" ;;
		*) echo "build.sh: no label for language $lang" >&2; exit 1 ;;
	esac
	go run ./mkpkg i18n -version "$VERSION" -lang "$lang" -label "$label" -po "$po" \
		-out "$DIST/luci-i18n-tailcoop-${lang}_${VERSION}-${RELEASE}_all.ipk" -root-out "$DIST/i18n-root/$lang"
done

# apk-based releases (25.12+): needs an OpenWrt SDK tree, but only for its host apk (any target's
# SDK packs any arch).   SDK_DIR=~/openwrt-sdk-25.12.6-ramips-mt7621 ./build.sh
# The same nine architecture names as the ipk loop above: a device looks for the feed directory of
# its own name (DISTRIB_ARCH, e.g. aarch64_cortex-a53) and apk accepts a package only when the
# package's architecture is on the device's list - "aarch64_generic" does not cover it.
if [ -n "${SDK_DIR:-}" ]; then
	for pair in x86_64:amd64 aarch64_generic:arm64 aarch64_cortex-a53:arm64 aarch64_cortex-a72:arm64 \
		mipsel_24kc:mipsle mips_24kc:mips arm_cortex-a7_neon-vfpv4:arm arm_cortex-a15_neon-vfpv4:arm \
		riscv64_riscv64:riscv64; do
		arch=${pair%%:*}; go=${pair##*:}
		# apk file names carry no arch: one directory per arch, like the SDK's bin/packages/<arch>/.
		# The language packs are arch-independent, so each directory gets them all.
		./apk-mkpkg.sh "$SDK_DIR" "$DIST/tailcoop-$go" "$arch" "$DIST/apk/$arch" "$DIST/i18n-root"
	done
	ls -la "$DIST"/apk/*/
fi

ls -la "$DIST"
