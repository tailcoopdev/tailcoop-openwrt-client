# TailCoop client for OpenWrt: source code

Source code of the TailCoop VPN client for routers: the tunnel daemon, its RPC interface, its
command line, the local web console and the LuCI application, together with the scripts that
compile and package them.

Ready-to-install, signed packages are published in
[tailcoopdev/tailcoop-openwrt](https://github.com/tailcoopdev/tailcoop-openwrt); the README
there has the three-command install for OpenWrt 25.12 and later (apk) and for 23.05 / 24.10
(opkg). Product information: <https://tailcoop.uk>.

## What is in this repository

| Path | Contents | License |
| --- | --- | --- |
| `*.go` | the `tailcoop` multi-call binary: `tunneld` (daemon), `rpc`, `cli`, sign-in, the local web console and the router integration (OpenWrt, and the OPNsense / VyOS / Merlin / DD-WRT / FreeBSD variants built from the same sources) | GPL-2.0-only |
| `common/` | client code linked into the binary: control-server API calls, activation codes, usage and region lists, WireGuard configuration, tunnel control, the packet obfuscation layer | GPL-2.0-only |
| `tailcoop/` | OpenWrt package recipe (`Makefile`), `hash.mk` (the sha256 of the released binary tarball the recipe builds from) and the procd init script | GPL-2.0-only |
| `build.sh`, `apk-mkpkg.sh`, `release-repo.sh`, `verify-repo.sh` | cross-compilation and packaging, assembly of the signed package repository, signed-install verification | GPL-2.0-only |
| `repo-docs/` | README of the package repository (English, Chinese) | GPL-2.0-only |
| `luci-app-tailcoop/` | LuCI application: JavaScript view, status-page widget, menu and ACL files, translation template and catalogues | Apache-2.0 |
| `mkpkg/` | packaging tool (`ipk`, `luci`, `i18n`, `bintar`) | Apache-2.0 |
| `docs/plan/obfs-test-vectors.json` | golden test vectors of the obfuscation codec (test key, salt, plaintext, ciphertext) | GPL-2.0-only |

The license texts are `LICENSE` (GPL-2.0), `LICENSE.Apache-2.0.txt` and
`THIRD_PARTY_LICENSES.md` (the licenses of the modules the binary links).

Not in this repository: the TailCoop server, and the desktop and mobile clients. This
repository is exported from TailCoop's main repository and holds everything that is compiled
into the router client and its packages, nothing else.

## How it works

`tunneld` is started by procd. It signs the device in, fetches a WireGuard configuration from
the control server and runs a userspace WireGuard tunnel ([wireguard-go]). The tunnel's packets
are wrapped in an obfuscation layer so that they look like random bytes to a passive observer;
confidentiality and integrity come from WireGuard itself, the layer only hides its fingerprint.
The daemon keeps LAN traffic direct with split routes, points dnsmasq at the tunnel, sets up NAT
for the LAN clients and reconnects unattended.

The LuCI page and the local web console talk to `tailcoop rpc`, a JSON interface over the same
functions the command line uses; the ACL file grants the page exactly the commands it needs.
The command line:

    tailcoop status           tunnel state, account, auto-connect
    tailcoop up [region]      connect (optionally switching the exit region); enables auto-connect
    tailcoop down             disconnect; disables auto-connect
    tailcoop exit             list exit regions / switch the preferred region
    tailcoop login            sign in with an e-mail code (also available in the web interface)
    tailcoop logout           sign out and remove the device's credentials
    tailcoop usage [--days N] traffic statistics
    tailcoop redeem <code>    redeem an activation code
    tailcoop doctor           environment self-check
    tailcoop logs [N]         the last N log lines (default 50)

## Building

Requirements: Go 1.27.4 or newer, and a Unix shell with `sed` and `shasum`.

    go test ./...    # unit tests
    ./build.sh       # static binaries for every router architecture, ipk packages for opkg,
                     # the LuCI app and its language packs -> dist/

For OpenWrt 25.12 and later (apk) `build.sh` also needs the `apk` tool of an OpenWrt SDK
(`staging_dir/host/bin/apk`, a Linux x86_64 binary), so on other hosts run this step in a Linux
container with the SDK mounted:

    SDK_DIR=/path/to/openwrt-sdk ./build.sh     # adds dist/apk/<arch>/*.apk

`release-repo.sh <keys-dir> <out-dir>` assembles the signed package repository from `dist/`,
and `verify-repo.sh` installs from it in stock OpenWrt rootfs containers. Both are documented in
their headers.

`tailcoop/Makefile` is the OpenWrt package recipe of the client (prebuilt binary), and it builds
in an OpenWrt SDK the SDK's own way: copy `tailcoop/` to `package/tailcoop/` of the SDK (with
the `hash.mk` that `build.sh` wrote), put `dist/tailcoop-<version>-bin.tar.gz` into the SDK's
`dl/` directory, and run `make package/tailcoop/compile`. As in the SDK for every package that
depends on a kernel module, this builds the kernel first; that is why `build.sh` packs with
`apk-mkpkg.sh` instead.

## Tags

`vX.Y.Z` is the source of package version `X.Y.Z`. The client sources at `v0.1.0` are the ones
the published packages `0.1.0-r1` were built from, in a checkout of the tag - so a binary built
the same way is byte-identical to the one the packages carry. The sources differ from the tree
of the first publication of `0.1.0` in import paths, license headers and the data of the tests
only, nothing that changes what the program does: function by function, the instructions of
amd64, arm64 and mipsle are those of the first publication's binary (compared with the
addresses in the instructions set aside; the file itself is not byte-identical, as the module
path it records is longer).

`v0.1.1` is the source of the packages `0.1.1-r1`: the client after the fixes of a code review
(2026-12: the daemon, the DNS takeover, the web console and the packaging). A checkout of the
tag builds and passes its tests on its own (`go build ./... && go test ./...`).

`v0.1.2` is the source of the packages `0.1.2-r1`: the same client; the package restarts the
service when it upgrades it, so that the new program is what runs (`0.1.1` left the daemon of
the old version running until a reboot).

`v0.1.3` is the source of the packages `0.1.3-r1`: the web interface follows the language LuCI
is set to throughout - the names of the exits and the plans, the error messages and the daemon's
recent happenings in that language (the "Recent log" block of the daemon's raw output became
"Recent events"); the terms-of-service row of the sign-in card renders as three links again.

`v0.1.4` is the source of the packages `0.1.4-r1`. It corrects three faults of the client on the
routers that have no package manager and install it with `tailcoop install` (ASUSWrt-Merlin,
DD-WRT, Padavan, FreshTomato, Keenetic, VyOS, OPNsense and other Linux boxes); they were measured
on an ASUS RT-AX58U with 512 MB:

- A command could wait forever for `nvram`, the firmware's settings store, when that did not
  answer - and with it whatever had started the command and was waiting for it. Every call of
  `nvram` is bounded now.
- An uninstall, and a stop, could leave the daemon running when its pid file was out of date: the
  program was gone and the tunnel's console still answered. The daemon is now also found by name.
- Installing the same version again could start a second daemon, which died at once for lack of
  memory and left its pid behind as if it were running. The launcher now tells from the process
  itself whether the installed program runs; it neither rewrites the program nor interrupts the
  daemon, and after an upgrade it replaces a daemon that still runs the old program.

On OpenWrt the package does what `0.1.3` did; it is published so that every platform is on the
same version.

`v0.1.5` is the source of the packages `0.1.5-r1`. The e-mail with the sign-in code follows the
language of the page that asked for it: English on a router page in English, Chinese on every other
page. The exit that was named only "US" is named after its city now, "US · Boston". The service was
updated at the same time: it sends the English error messages and the English names of the exits
itself, and the browser sign-in page of the account device code is in the language of the browser.

`v0.1.6` is the source of the packages `0.1.6-r1`. It finishes the English of the self-test on the
systems the client installs itself on (ASUSWrt-Merlin, DD-WRT, Padavan, FreshTomato, Keenetic,
OPNsense, VyOS): with a page in English two of its lines were still Chinese there - the firewall
and the DNS check - and so were the hints shown while the daemon is down and before the sign-in.
On OpenWrt the package does what `0.1.5` did.

## Security

The client holds nothing but the user's own credentials: a session token, a WireGuard key it
generates itself, and a per-device key handed out by the server. Quotas, device limits and
revocation are enforced by the server, not by the client. If you believe you have found a
vulnerability, please write to <dev@tailcoop.uk> before publishing it.

## Contributing

Issues and pull requests are welcome. By contributing you agree that your contributions are
licensed under the license of the files you change.

## Maintainer

Junjun Zhang <dev@tailcoop.uk>

[wireguard-go]: https://github.com/tailscale/wireguard-go
