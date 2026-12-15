#!/bin/sh
# SPDX-License-Identifier: GPL-2.0-only
# Assemble the signed, binary-only package repository published at
# github.com/tailcoopdev/tailcoop-openwrt from build.sh's output:
#
#   SDK_VOLUME=tc-apk-sdk release-repo.sh <keys-dir> <out-dir>
#
#   <out-dir>/                               the current release sits at the root, so that
#     README.md, README.zh-cn.md             a feed address stays valid for every later
#                                              version; earlier ones are the git tags v<version>
#     LICENSE                                 license of the client (GPL-2.0); the source is
#                                              published at github.com/tailcoopdev/tailcoop-openwrt-client
#     keys/tailcoop.pem                      apk feed key (public) -> /etc/apk/keys/
#     keys/<16 hex digits>                   opkg feed key (public) -> /etc/opkg/keys/<same name>
#                                            (opkg's usign looks the key up BY FINGERPRINT: the
#                                            file name must stay exactly this)
#     SHA256SUMS                            every key, index and package
#     apk/<arch>/packages.adb                signed index for OpenWrt 25.12+ (apk), + *.apk
#                                              tailcoop, luci-app-tailcoop, luci-i18n-tailcoop-zh-cn
#     opkg/<arch>/Packages.gz                signed index for OpenWrt 23.05 / 24.10 (opkg), + *.ipk
#                                              (Packages and Packages.sig sit beside it)
#                                              tailcoop + the LuCI app and its language packs
#
# <keys-dir> is never published:  apk/tailcoop.key (RSA, PEM)   opkg/tailcoop.sec (usign)
#
# The repository is the feed and the download area at once. An opkg feed URL is the directory,
# an apk feed URL is the index file itself, so the package names stored in the indexes resolve
# next to them wherever the tree is served from.
#
# Indexing and signing need the SDK's host tools (apk mkndx, usign: Linux x86_64 binaries), run
# through docker with the keys mounted read-only:
#   SDK_VOLUME=<docker volume>   volume holding the SDK tree (the tc-apk container's /sdk)
#   SDK_DIR=<path>               an SDK tree on this host, or on a Linux build host directly
set -eu
cd "$(dirname "$0")"
[ $# -eq 2 ] || { echo "usage: [SDK_VOLUME=<docker volume> | SDK_DIR=<sdk tree>] release-repo.sh <keys-dir> <out-dir>" >&2; exit 2; }

KEYS=$(cd "$1" && pwd)
OUT=$(cd "$(dirname "$2")" && pwd)/$(basename "$2")
[ "$OUT" != "/" ] && [ -n "$(basename "$OUT")" ] || { echo "refusing out-dir $OUT" >&2; exit 1; }
VERSION=$(sed -nE 's/^const version = "([^"]+)".*/\1/p' daemon.go)
RELEASE=1

for f in apk/tailcoop.key apk/tailcoop.pem opkg/tailcoop.sec opkg/tailcoop.pub; do
	[ -s "$KEYS/$f" ] || { echo "missing signing key: $KEYS/$f" >&2; exit 1; }
done
# The install documents carry the out-of-band fingerprints of the two public keys (the users
# fetch the keys from this very repository, so the fingerprints have to live in it as text):
# a release made with rotated keys but stale documents must not go out.
for k in apk/tailcoop.pem opkg/tailcoop.pub; do
	sum=$(shasum -a 256 "$KEYS/$k" | cut -d' ' -f1)
	for doc in repo-docs/README.md repo-docs/README.zh-cn.md; do
		grep -qF "$sum" "$doc" || { echo "$doc does not name the SHA-256 of $k ($sum): the out-of-band fingerprints are stale" >&2; exit 1; }
	done
done
[ -f dist/apk/x86_64/tailcoop-$VERSION-r$RELEASE.apk ] || { echo "dist/ is missing the apk packages (see build.sh SDK_DIR=)" >&2; exit 1; }
[ -f dist/tailcoop_${VERSION}-${RELEASE}_x86_64.ipk ] || { echo "dist/ is missing the ipk packages (run ./build.sh)" >&2; exit 1; }
# the LuCI app's language packs (its source strings are English)
ls dist/luci-i18n-tailcoop-*_${VERSION}-${RELEASE}_all.ipk >/dev/null 2>&1 || { echo "dist/ is missing the luci-i18n-tailcoop-* packages (run ./build.sh)" >&2; exit 1; }
[ -f dist/apk/x86_64/luci-i18n-tailcoop-zh-cn-$VERSION-r$RELEASE.apk ] || { echo "dist/apk is missing the luci-i18n-tailcoop-* packages (run ./build.sh SDK_DIR=)" >&2; exit 1; }

# Only ever replace a directory this script produced before
if [ -e "$OUT" ] && [ ! -f "$OUT/.tailcoop-openwrt-repo" ]; then
	echo "refusing to overwrite $OUT: not a previous repository tree" >&2
	exit 1
fi
rm -rf "$OUT"
mkdir -p "$OUT/keys"
cp "$KEYS/apk/tailcoop.pem" "$OUT/keys/"   # the opkg key is copied under its fingerprint below

if [ -n "${SDK_VOLUME:-}" ]; then
	MNT="-v $SDK_VOLUME:/sdk:ro"
elif [ -n "${SDK_DIR:-}" ]; then
	MNT="-v $(cd "$SDK_DIR" && pwd):/sdk:ro"
else
	echo "set SDK_VOLUME or SDK_DIR (see the header of this script)" >&2
	exit 2
fi
IMAGE=${SDK_IMAGE:-$(docker inspect tc-apk --format '{{.Config.Image}}' 2>/dev/null || true)}
[ -n "$IMAGE" ] || IMAGE=debian:12-slim

# sdk_sh: run a script on stdin with the SDK tools on PATH, the keys read-only at /keys, $OUT at /out
sdk_sh() {
	docker run --rm -i $MNT -v "$KEYS":/keys:ro -v "$OUT":/out "$IMAGE" sh -s
}

echo "== packages"
for d in dist/apk/*/; do
	arch=$(basename "$d")
	mkdir -p "$OUT/apk/$arch"
	# client + LuCI app + language packs: one directory per arch is a feed of its own
	cp "$d"*-"$VERSION"-r"$RELEASE".apk "$OUT/apk/$arch/"
	ls "$OUT/apk/$arch"/luci-i18n-tailcoop-*.apk >/dev/null || { echo "dist/apk/$arch has no language pack" >&2; exit 1; }
done
for d in dist/tailcoop_"$VERSION"-"$RELEASE"_*.ipk; do
	name=$(basename "$d" .ipk)
	arch=${name#tailcoop_"$VERSION"-"$RELEASE"_} # keep the whole arch: aarch64_cortex-a53, mips_24kc, ...
	mkdir -p "$OUT/opkg/$arch"
	cp "$d" "$OUT/opkg/$arch/"
done
# the LuCI app and its language packs are arch "all": ship them with every architecture
for t in "$OUT"/opkg/*/; do
	cp dist/luci-app-tailcoop_"$VERSION"-"$RELEASE"_all.ipk dist/luci-i18n-tailcoop-*_"$VERSION"-"$RELEASE"_all.ipk "$t"
done

echo "== opkg: Packages (one stanza per package, from the ipk control files)"
python3 - "$OUT" <<'PY'
import hashlib, os, sys, tarfile

root = sys.argv[1]

def control_fields(path):
    """The control lines of an .ipk: since OpenWrt 23.05 ipkg-build writes it as a gzip-compressed
    tar of ./debian-binary, ./control.tar.gz and ./data.tar.gz (opkg reads no other container)."""
    with tarfile.open(path, 'r:*') as outer:
        for m in outer.getmembers():
            if m.name.lstrip('./') != 'control.tar.gz':
                continue
            with tarfile.open(fileobj=outer.extractfile(m), mode='r:gz') as tf:
                for c in tf.getmembers():
                    if c.name.lstrip('./') == 'control':
                        return tf.extractfile(c).read().decode().strip('\n') + '\n'
    raise SystemExit('no control file in ' + path)

stanzas = []
# every architecture directory is a feed of its own; the LuCI app (arch "all") is in each of them
for arch in sorted(os.listdir(os.path.join(root, 'opkg'))):
    feed = os.path.join(root, 'opkg', arch)
    names = sorted(n for n in os.listdir(feed) if n.endswith('.ipk'))
    if not names:
        raise SystemExit('no .ipk in ' + feed)
    stanzas = []
    for name in names:
        path = os.path.join(feed, name)
        body = open(path, 'rb').read()
        # a stanza ends with a blank line; description continuation lines stay indented
        stanza = control_fields(path)
        stanza += 'Filename: %s\nSHA256sum: %s\nSize: %d\n' % (name, hashlib.sha256(body).hexdigest(), len(body))
        stanzas.append(stanza)
    with open(os.path.join(feed, 'Packages'), 'w') as out:
        out.write('\n'.join(stanzas))
    print('  %s: %s' % (arch, ', '.join(s.splitlines()[0][9:] for s in stanzas)))
PY

echo "== apk: packages.adb (signed index), opkg: Packages.gz + Packages.sig (usign)"
sdk_sh <<'SH'
set -eu
if [ -x /sdk/staging_dir/host/bin/apk ]; then sdk=/sdk; else sdk=$(ls -d /sdk/openwrt-sdk-* | head -1); fi
PATH="$sdk/staging_dir/host/bin:$PATH"
fp=$(usign -F -p /keys/opkg/tailcoop.pub | tail -n 1 | tr -d '[:space:]')
[ -n "$fp" ] || { echo "cannot read the fingerprint of opkg/tailcoop.pub" >&2; exit 1; }
cp /keys/opkg/tailcoop.pub "/out/keys/$fp"
for d in /out/apk/*/; do
	# the packages themselves are unsigned, as in the official repositories: trust comes from
	# this index, which carries the feed's signature
	(cd "$d" && apk mkndx --allow-untrusted --output packages.adb --sign-key /keys/apk/tailcoop.key ./*.apk >/dev/null)
done
for d in /out/opkg/*/; do
	# Packages.sig signs the UNCOMPRESSED index, as the official feeds do: opkg decompresses the
	# list first and verifies what it stored, never the .gz
	(cd "$d" && gzip -9n -c Packages > Packages.gz && usign -S -p /keys/opkg/tailcoop.pub -s /keys/opkg/tailcoop.sec -m Packages -x Packages.sig >/dev/null)
done
echo "  indexed $(ls -d /out/apk/*/ | wc -l | tr -d ' ') apk and $(ls -d /out/opkg/*/ | wc -l | tr -d ' ') opkg architectures"
SH

echo "== checksums and build info"
(
	cd "$OUT"
	# the documents are not part of the release's integrity: they change without the packages
	find ./keys ./apk ./opkg -type f | sed 's|^\./||' | LC_ALL=C sort | xargs shasum -a 256 > SHA256SUMS
)
built=$(TZ=UTC stat -f '%Sm' -t '%Y-%m-%dT%H:%M:%SZ' dist/tailcoop-amd64 2>/dev/null || TZ=UTC date -u -r "$(stat -c %Y dist/tailcoop-amd64)" +%Y-%m-%dT%H:%M:%SZ)
{
	echo "TailCoop OpenWrt packages $VERSION-$RELEASE"
	echo "built: $built"
	echo "client binary sha256 (the package for an architecture carries exactly this file):"
	for b in amd64 arm64 arm mipsle mips riscv64; do
		printf '  %-32s %s\n' "tailcoop-$b" "$(shasum -a 256 "dist/tailcoop-$b" | cut -d' ' -f1)"
	done
} > "$OUT/BUILD-INFO.txt"
cp repo-docs/README.md repo-docs/README.zh-cn.md LICENSE "$OUT/"
touch "$OUT/.tailcoop-openwrt-repo"

echo "wrote $OUT"
(cd "$OUT" && find . -type f | sed 's|^\./||' | LC_ALL=C sort | sed 's/^/  /')
