# TailCoop for OpenWrt

The package repository of the [TailCoop](https://tailcoop.uk) VPN client for OpenWrt:
`tailcoop` (client and daemon), `luci-app-tailcoop` (the web interface) and its language packs.

The package indexes are signed. A router that does not hold the repository key refuses the feed,
so what gets installed is what was signed here.

## Supported systems

| OpenWrt | Package manager | Architectures |
|---|---|---|
| 25.12 and later | apk | `x86_64`, `aarch64_generic`, `aarch64_cortex-a53`, `aarch64_cortex-a72`, `arm_cortex-a7_neon-vfpv4`, `arm_cortex-a15_neon-vfpv4`, `mipsel_24kc`, `mips_24kc`, `riscv64_riscv64` |
| 23.05, 24.10 | opkg | the same |

Derivatives of these releases (ImmortalWrt, iStoreOS, ...) use the same commands. To see a
device's architecture:

```sh
. /etc/openwrt_release; echo $DISTRIB_ARCH
```

Dependencies that are not in this repository (`kmod-tun`, `ip-full`, `ca-bundle`, `dnsmasq`,
`luci-base`, `rpcd-mod-file`) come from the official OpenWrt feeds of the same release, so the
router needs Internet access while installing. The client needs about 12 MB in the overlay.

## Install

Run over SSH as root.

### OpenWrt 25.12 and later (apk)

```sh
# 1. Trust the repository's key (once)
wget -O /etc/apk/keys/tailcoop.pem https://raw.githubusercontent.com/tailcoopdev/tailcoop-openwrt/main/keys/tailcoop.pem

# 2. Add the feed of this device's architecture (once; the address stays the same for later versions)
. /etc/openwrt_release
echo "https://raw.githubusercontent.com/tailcoopdev/tailcoop-openwrt/main/apk/$DISTRIB_ARCH/packages.adb" > /etc/apk/repositories.d/tailcoop.list

# 3. Install
apk update
apk add luci-app-tailcoop luci-i18n-tailcoop-zh-cn
```

### OpenWrt 23.05 / 24.10 (opkg)

```sh
# 1. Trust the repository's key (once). opkg looks the key up by its fingerprint,
#    so the file name must stay exactly this.
mkdir -p /etc/opkg/keys
wget -O /etc/opkg/keys/8cb249925ce164e8 https://raw.githubusercontent.com/tailcoopdev/tailcoop-openwrt/main/keys/8cb249925ce164e8

# 2. Add the feed of this device's architecture (once)
. /etc/openwrt_release
echo "src/gz tailcoop https://raw.githubusercontent.com/tailcoopdev/tailcoop-openwrt/main/opkg/$DISTRIB_ARCH" >> /etc/opkg/customfeeds.conf

# 3. Install
opkg update
opkg install luci-app-tailcoop luci-i18n-tailcoop-zh-cn
```

### Check the key before you trust it

The key is fetched from the same address as the packages, so on its own it proves nothing: a wrong
or replaced key would simply sign whatever it is given. That is why the fingerprints of the two key
files are given here, outside the download. Compare the file on the router before the first
`apk update` / `opkg update`:

```sh
# apk (25.12 and later): SHA-256 of the key file
sha256sum /etc/apk/keys/tailcoop.pem
# 0b590e5e3255cfadc2e7252703ae65f9cdb92ccb1d7e64e5ee8064b0a2e30f6d

# ... and of the key itself (the DER the PEM file carries), independent of how the PEM text is
# wrapped. With the openssl-util package, or with any base64:
openssl pkey -pubin -in /etc/apk/keys/tailcoop.pem -outform DER | sha256sum
grep -v '^-' /etc/apk/keys/tailcoop.pem | base64 -d | sha256sum
# 7df753de327487580116f21b85b575db692ca17890e329b6c6cdd8c866cb9dbb

# opkg (23.05 / 24.10): SHA-256 of the key file
sha256sum /etc/opkg/keys/8cb249925ce164e8
# 80af401700034e034cbd4dc5fa922a376fd111f301087ab71a983fc8980372e8

# ... and usign's fingerprint of that file, which is also its name
usign -F -p /etc/opkg/keys/8cb249925ce164e8 | tail -n 1
# 8cb249925ce164e8
```

A file that does not match is not the key of this repository: remove it and fetch it again over a
connection you trust before going on.

If a download is cut off (an unstable line to GitHub shows `wget: exited with error 4` or
`unexpected end of file`), run the install command again: apk and opkg continue where they
stopped. A package that arrived incomplete is not installed.

## Use

- **Web interface**: LuCI, *Services > TailCoop*. Sign in (email code, account device code or
  token), connect, switch the exit, follow usage and the current plan, buy a plan or redeem an
  activation code, run the self-test.
- **Command line**: `tailcoop status`, `tailcoop login --email you@example.com`, `tailcoop up`,
  `tailcoop down`.
- **Language**: the interface follows the LuCI language (*System > Language and Style*). Chinese
  needs the `luci-i18n-tailcoop-zh-cn` package, which the commands above install.
- **Service**: `/etc/init.d/tailcoop` is enabled at boot and reconnects on its own with the saved
  account.

## Update and removal

```sh
apk update && apk upgrade                      # 25.12 and later
opkg update && opkg upgrade tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn   # 23.05 / 24.10

apk del luci-app-tailcoop luci-i18n-tailcoop-zh-cn tailcoop                      # 25.12 and later
opkg remove luci-i18n-tailcoop-zh-cn luci-app-tailcoop && opkg remove tailcoop   # 23.05 / 24.10
```

The packages of `0.1.0` were published again on 2026-12-12 under the same version: their
metadata now names the current maintainer and the source repository, and the init script carries
its license header. The program is the same: function by function, the instructions are those of
the first publication's binary. The file differs in the module path, the revision it records and
the addresses that depend on them. `upgrade` does not replace an installation of the first
publication, because the version is the same; to replace it:

```sh
apk update && apk del luci-app-tailcoop luci-i18n-tailcoop-zh-cn tailcoop && apk add luci-app-tailcoop luci-i18n-tailcoop-zh-cn         # 25.12 and later
opkg update && opkg install --force-reinstall tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn                                       # 23.05 / 24.10
```

Version `0.1.1` (2026-12-15) brings the fixes of a code review of the client; how it is used does
not change. What is different on the router: a daemon that was killed while connected (out of
memory, `kill -9`) no longer leaves the whole router without a name resolution - it recovers on
its next start; the DNS forwardings of the router itself are switched off only while the tunnel
is up, and are put back when it goes down; a state file cut by a power loss no longer stops the
daemon; removing the packages cleans up the firewall zone and keeps `/etc/tailcoop`; the web
console answers private-network addresses only and slows down repeated failed logins. `upgrade`
installs it over `0.1.0`; the account is kept.

Version `0.1.2` (2026-12-15) corrects one thing in `0.1.1`: on 25.12 and later, `apk upgrade`
put the new program in place but left the daemon of the old version running - until the router
was rebooted or `/etc/init.d/tailcoop restart` was run. From `0.1.2` on, the package restarts
the service when it upgrades it, so the new program is what runs. With `0.1.1` installed: `apk
update && apk upgrade`, or one `/etc/init.d/tailcoop restart`. Nothing else changed.

Version `0.1.3` (2026-12-16) makes the web interface one language throughout - the language
LuCI is set to. On an interface in English the page used to mix both languages: its "Recent
log" block was the daemon's own output, Chinese sentences with English errors inside; the names
of the exits and of the plans, and the daemon's error messages, were Chinese whichever language
the page was in. An English page now shows them in English, a Chinese page in Chinese, as
before. In the place of the log there is "Recent events": what the daemon went through, newest
first, something that happened again counted on its line. The daemon's raw output is kept under
it, folded away, for a problem report. The sign-in card's row of the terms of service is three
links again (in `0.1.2` it read as three addresses run into one text). The command line and the
router's own web console are in Chinese, as before. The English names of the exits, and the
service's own error messages in English, are sent by the next version of the service; until a
router has them the page shows the English names it has built in for the known exits. With
`0.1.2` installed: `apk update && apk upgrade` (23.05, 24.10: `opkg update && opkg upgrade tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn`).

Version `0.1.4` (2026-12-17) corrects three faults on the routers that have no package manager
and install the client with `tailcoop install` instead (ASUSWrt-Merlin and the like; the client's
README lists them): there a command could wait forever for the firmware's `nvram`, an uninstall
could leave the daemon running, and installing the same version again could start a second daemon.
On OpenWrt the package does what `0.1.3` did; it is published so that every platform is on the
same version. With `0.1.3` installed: `apk update && apk upgrade` (23.05, 24.10: `opkg update
&& opkg upgrade tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn`).

Version `0.1.5` (2026-12-17) makes two things right. The e-mail with the sign-in code follows the
language of the page that asked for it: a router page in English gets the e-mail in English, any
other page gets it in Chinese (the command line and the router's own web console keep Chinese). And
the exit that was named only "US" is named after its city now, "US · Boston", because its machine is
in Boston. The service was updated at the same time: since then it sends the English error messages
and the English names of the exits itself, and the browser sign-in page of the account device code
is in the language of the browser. With `0.1.4` installed: `apk update && apk upgrade` (23.05,
24.10: `opkg update && opkg upgrade tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn`).

Version `0.1.6` (2026-12-17) finishes the English of the self-test on the systems the client
installs itself on (ASUSWrt-Merlin, DD-WRT, Padavan, FreshTomato, Keenetic, OPNsense, VyOS): with
a page in English two of its lines were still Chinese there - the firewall and the DNS check - and
so were the hints it shows while the daemon is down and before the sign-in. On OpenWrt the package
does what `0.1.5` did. With `0.1.5` installed: `apk update && apk upgrade` (23.05, 24.10: `opkg
update && opkg upgrade tailcoop luci-app-tailcoop luci-i18n-tailcoop-zh-cn`).

That is for an installation made from the repository, as the steps above do it. An installation
made from downloaded package files (`apk add ./file.apk`) is pinned by apk to those files, and
`upgrade` leaves it as it is; the `apk del ... && apk add ...` above moves it to the repository's
version, `/etc/tailcoop` being kept as well.

The same with the `apk del ... && apk add ...` above: `del` removes the packages first, `add`
fetches the new ones from GitHub. When the line fails in between, apk installs what it got and
names the error - on a router the two small LuCI packages came through, the 4 MB `tailcoop` did
not - and the client is missing until the command is run again.

Update the index first, as the command begins by doing: `apk add` goes by the index the router
kept from its last `apk update`. Run without that shortly after a release, the index still names
the previous release, whose packages are no longer at this address - `del` has removed the
packages, `add` cannot fetch the ones it read, and the client is missing until `apk update` and
the `apk add` are run again (seen on a router on 2026-12-16, the day 0.1.3 replaced 0.1.2).

On 23.05 and 24.10 the line begins with `opkg update`, which also asks the official feeds for
their lists. One of them that does not download just then makes `opkg update` end with
`Collected errors`, and the line stops there (`&&`), before `upgrade`: run it again - the next
update fetches what failed (seen in the stock images while checking release 0.1.6).

That opkg `install --force-reinstall` removes the installed packages before it downloads the new
ones. When the line to GitHub is cut off in between, the old ones are gone and the new ones are
not in; `/etc/tailcoop` is not affected. Run the command again once the line is back.

The account and the keys (`/etc/tailcoop/`) do not belong to the packages and stay.

## What is in this repository

```
keys/tailcoop.pem       apk feed key
keys/<16 hex digits>    opkg feed key, named by its fingerprint
apk/<arch>/             signed index (packages.adb) and the packages of each architecture
opkg/<arch>/            signed index (Packages, Packages.gz, Packages.sig) and the packages
SHA256SUMS              checksums of every key, index and package
BUILD-INFO.txt          version, build time, client binary checksum per architecture
LICENSE                 license of the client (GNU General Public License, version 2)
```

Each release is tagged (`v<version>`) when it is first published. The client binary inside the
package of an architecture is exactly the file whose checksum `BUILD-INFO.txt` lists.

## Source code and license

The client in these packages is free software. Its source code is published at
[tailcoopdev/tailcoop-openwrt-client](https://github.com/tailcoopdev/tailcoop-openwrt-client):
the tag `v<version>` there holds the source of that version (`v0.1.6` is the source of the
current packages), and the packages here were built and packaged with the scripts of that tag.
(The tag `v0.1.0` of this repository keeps the first
publication of `0.1.0`, made with an earlier revision of those scripts: its metadata names the
earlier maintainer and a repository address that no longer exists.)

- `tailcoop` (client, daemon, OpenWrt integration): GNU General Public License, version 2. The
  license text is [`LICENSE`](LICENSE) in this repository.
- `luci-app-tailcoop` and the packaging tools: Apache License 2.0 (see the source repository).

## Integrity: what the signature covers

- The **keys** are what the signatures are checked against; their out-of-band fingerprints are in
  [Check the key before you trust it](#check-the-key-before-you-trust-it).
- **apk**: the index `packages.adb` carries the repository's signature; apk checks it before it
  uses the index. Without the key in `/etc/apk/keys/` the feed is refused (`UNTRUSTED`).
- **opkg**: `Packages.sig` signs the uncompressed `Packages`; without the key in
  `/etc/opkg/keys/` the list is discarded (`Signature check failed`) and nothing installs.

Report a problem through the contact page of [tailcoop.uk](https://tailcoop.uk).
