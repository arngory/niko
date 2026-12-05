# Niko on OpenWrt routers: the study

A study before MVP, 2026-12-05: how the Niko client gets onto an OpenWrt router, with measurements. Nothing here is
built yet beyond throwaway measurement builds. The owner's decisions are marked with their date; everything else is a
proposal.

Sizes are in MB of 10^6 bytes. "xz" is `xz -9e` of the whole file; the flash a file really takes depends on where it
lies (see [Flash in practice](#flash-in-practice)).

## 1. Requirements (owner, 2026-12-05)

- **First target:** MediaTek MT7981B (Filogic 820), 2× Cortex-A53, aarch64. OpenWrt target `mediatek/filogic`,
  package architecture `aarch64_cortex-a53`, musl. 128 MB flash, 256 MB RAM.
- **Flash:** the whole client takes 32–40 MB at most; the smaller the better.
- **Features:** to start with, what `nikod` + `nikoctl` do on Linux: profiles, share links, subscriptions, a
  raycontrol node's invite, connect and disconnect, proxy and VPN-like modes, tests and pings, logs, settings.
  Router-specific behaviour (which LAN clients go through Niko, the LuCI pages and so on) is agreed later, on a real
  device.
- **Language:** the wrapper around the core is written in Rust. The owner plans to move the whole client to Rust
  after MVP because of Go's memory use; this wrapper is the first step. The core stays our Go sing-box fork for now.
- **Order (owner, 2026-12-05):** QEMU first (OpenWrt armsr/armv8); the real router later. The test router is a
  production router: work on it must not break it ([section 10](#10-working-on-the-real-router)).
- **Kernel (owner, 2026-12-05):** the router gets BBRv3, so its kernel changes
  ([section 11](#11-our-own-openwrt-tree-bbrv3)).

## 2. How it was measured

- **Builds:** `linux/arm64`, `CGO_ENABLED=0`, `-trimpath -ldflags "-s -w -checklinkname=0"`, Go 1.27.4 (libcore's
  toolchain), the core at the release pin `4ac7db7` (sing-box 1.14.6-neko-1), niko at `53f48dcb`. The desktop tag set
  is `desktop.yml`'s `TAGS`: `with_gvisor, with_quic, with_wireguard, with_utls, with_clash_api, with_xhttp, with_awg,
  with_dnstt, with_masterdnsvpn, with_yggdrasil, badlinkname, tfogo_checklinkname0`.
- **Device stand-in:** OpenWrt 25.12.6 armsr/armv8 (`generic-ext4-combined-efi`, kernel 6.12.112, musl) under
  `qemu-system-aarch64 -M virt -cpu cortex-a53 -smp 2 -m 256` (TCG, UEFI from `AAVMF_CODE.no-secboot.fd`), user-mode
  network. 256 MB leaves 232 MB to the system, as on the board. The binaries came on a second virtio disk; the far end
  was the core on the host (a Shadowsocks inbound on loopback) and a 64 MB file served on the host's loopback.
- **Rust:** rustc 1.99.0, target `aarch64-unknown-linux-musl` (added with rustup), linked with
  `aarch64-linux-gnu-gcc` against Rust's self-contained musl; `opt-level = "z"`, `lto = true`, `codegen-units = 1`,
  `panic = "abort"`, `strip = true`.
- The scratch builds, scripts and the VM are in `_tools/openwrt-study/` beside the repositories, outside any repository.

## 3. Flash

### The core by tag set

`cmd/sing-box` of the fork (the plain core, no daemon), each row the desktop set minus what it names:

| Tag set | Raw | xz | Saved (raw / xz) | What is lost |
|---|---:|---:|---:|---|
| desktop (all of `TAGS`) | 48.30 | 11.40 | — | — |
| + `with_naive_outbound,with_purego` | 49.09 | 11.57 | +0.79 / +0.17 | (naive's Go side only; the library is apart, section 4) |
| − `with_gvisor` | 44.50 | 10.56 | 3.80 / 0.85 | TUN stacks `gvisor` and `mixed` (`system` stays); WireGuard and AWG endpoints in userspace mode: they need `"system": true`, a kernel TUN of their own |
| − `with_quic` | 45.15 | 10.78 | 3.15 / 0.63 | Hysteria2, TUIC, naive over QUIC, XHTTP over HTTP/3, DNS over QUIC and HTTP/3 |
| − `with_yggdrasil` | 46.07 | 10.98 | 2.23 / 0.43 | the Yggdrasil endpoint (raycontrol nodes' Yggdrasil paths) |
| − `with_masterdnsvpn` | 47.32 | 11.10 | 0.98 / 0.30 | MasterDnsVPN |
| − `with_dnstt` | 47.84 | 11.23 | 0.46 / 0.18 | dnstt |
| − `with_wireguard,with_awg` | 48.04 | 11.33 | 0.26 / 0.07 | WireGuard and AmneziaWG |
| − `with_xhttp` | 48.17 | 11.37 | 0.13 / 0.04 | VLESS XHTTP |
| − `with_awg` | 48.23 | 11.38 | 0.07 / 0.02 | AmneziaWG (WireGuard stays) |
| − `with_clash_api` | 48.30 | 11.38 | 0.00 / 0.02 | the Clash API (Niko's setting, off by default) |
| lean: − gvisor, clash_api, yggdrasil, dnstt, masterdnsvpn | 40.44 | 9.63 | 7.86 / 1.77 | all of those |
| lean − wireguard, awg | 39.71 | 9.44 | 8.59 / 1.96 | and WireGuard, AWG |
| none of the `with_*` tags | 35.72 | 8.51 | 12.58 / 2.89 | everything above, and uTLS (REALITY, the Chrome fingerprint) |

Raw sizes move in steps of 64 KiB (the linker aligns segments), so the smallest row shows 0 raw.

**What this says:** the protocols Niko's nodes use cost little each. The core without any optional tag is already
35.7 MB raw: the base itself (the protocols that need no tag, the router, DNS, rule-sets, the TLS stacks) is most of it.
Trimming tags buys at most a quarter of the binary, and each tag dropped is a feature lost against the desktop. The one
tag a router can drop without losing a feature is `with_gvisor`: the router has root and `kmod-tun`, so its TUN runs on
the `system` stack and WireGuard runs as a kernel TUN.

### nikod over the plain core

`nikod` is one binary: the core, the core's daemon `boxdd` (gRPC over a unix socket) and `NikoService` (libcore's
`nikoservice`, `nikostore`, `nikoconf`, `nikofmt`, `nikosub`, `nikoray` and the probes). The core runs inside it, in the
same process (measured: one process on the VM). `nikoctl` is a separate client.

| Binary | Tags | Raw | xz |
|---|---|---:|---:|
| `sing-box` | desktop | 48.30 | 11.40 |
| `boxdd` (the core's daemon) | desktop | 58.65 | 13.73 |
| `nikod` | desktop | 60.75 | 14.28 |
| `nikod` | desktop + naive (Go side) | 61.54 | 14.44 |
| `sing-box` | desktop − gvisor | 44.50 | 10.56 |
| **`nikod`** | **desktop − gvisor (the router set)** | **46.20** | **11.04** |
| `nikod` | desktop − gvisor + naive (Go side) | 46.92 | 11.21 |
| `nikod` | lean | 42.27 | 10.13 |
| `nikod` | lean − wireguard, awg | 41.48 | 9.94 |
| `nikod` | none | 37.55 | 9.02 |
| `nikoctl` (Go) | — | 15.73 | 4.04 |

- **Niko's own Go is small: about 1.7–1.8 MB raw** (`nikod` minus `sing-box` at the same tags: 1.70 without gvisor,
  1.83 lean, 1.83 with none). By symbols the biggest parts are `nikofmt` and `nikoconf` (~0.19 MB each), then YAML
  (subscriptions) and `encoding/json/v2`.
- **With `with_gvisor`, `boxdd` costs 10 MB more.** `boxdd` imports `experimental/libbox`, whose native shell session
  imports `protocol/tailscale/tailssh`; that package builds only with `with_gvisor` and pulls in 218 packages of
  Tailscale. Niko uses none of it. Without gvisor the whole difference between `nikod` and the plain core is the 1.7 MB
  above. (A fork change could put libbox's shell session behind `with_tailscale` for the desktop as well; for the router
  dropping gvisor is enough.)
- **`nikoctl` is 15.7 MB** for a gRPC client: Go's runtime, gRPC and protobuf, and the core's `daemon` package it
  imports. A Rust client of the same API is 0.86 MB (section 7).

### Flash in practice

Where the file lies decides what it costs. For `nikod` of the router set (46.20 MB raw) and the Rust client:

| Where | How it is compressed | `nikod` | Rust client |
|---|---|---:|---:|
| In the firmware image (our build, section 11) | squashfs, xz, 256 KiB blocks (`mksquashfs`, measured, both files together) | 12.9 together | |
| Installed with `apk` on the overlay (NAND) | UBIFS per 4 KiB block; the kernel formats the empty overlay with zstd (`get_default_compressor`, zstd first; OpenWrt 25.12 enables ZSTD, LZO and ZLIB) | ~20.3 (zstd per 4 KiB, estimated) | ~0.4 |
| the same, if the overlay were LZO | | ~23.4 (`lzop`, whole file; per block it is worse) | |
| The `.apk` download | deflate | ~16.3 (`gzip -9`) | ~0.3 |
| `/tmp` (tmpfs, RAM) | none | 46.2 **of RAM** | 0.86 |

So the same client is ~13 MB in our image and ~20 MB installed on top of a stock image. Both are inside the budget.
Running it from `/tmp` costs its raw size in RAM, which matters for the first runs on the real router (section 10).

For scale (OpenWrt's own feed, `aarch64_cortex-a53`): `sing-box` 1.13.21 is 15.2 MB as an apk (`sing-box-tiny` 10.8
MB), `xray-core` 10.7 MB, `tailscale` 10.5 MB, `yggdrasil` 6.5 MB. Upstream sing-box's own OpenWrt apk (1.14.7, with
naive statically linked and more tags) is 29.9 MB. A firmware image for an MT7981 board is ~9.3 MB (sysupgrade of the
GL-MT3000 or Cudy TR3000, 25.12.6).

## 4. naive

naive is Chromium's network stack, `libcronet`, which the core calls through cronet-go. On Windows and Linux desktops
the core loads `libcronet` with purego from beside its executable (`with_purego`, `CGO_ENABLED=0`); on Android it is
linked in statically through cgo.

**What there is for a router:**

- Our fork of cronet-go (`go-158`, the pin `3cd23713`) has `lib/` for `android_*`, `linux_amd64`, `windows_amd64` and
  `windows_arm64` only: no `linux_arm64`, no musl.
- Upstream SagerNet/cronet-go (branch `go`) has `linux_arm64_musl`: a static `libcronet.a` (62.7 MB, Chromium
  154.0.8037.49) linked through **cgo**, `-static`, with the tag `with_musl` — no purego for musl. Upstream sing-box
  builds its OpenWrt packages (`aarch64_cortex-a53` among them) from that musl variant, `CGO_ENABLED=1` and the
  Chromium toolchain (`build-naive --libc=musl`).
- klzgrad/naiveproxy publishes `openwrt-aarch64_cortex-a53` builds of the `naive` program (v154.0.8037.49-5: 3.35 MB
  tar.xz, 3.69 MB for the static one). openwrt/packages has no naiveproxy; ImmortalWrt does (built from source).

**purego on musl, measured:** the core built with `with_purego` and `CGO_ENABLED=0` is dynamically linked
(interpreter `/lib/ld-linux-aarch64.so.1`, needs `libdl.so.2`, `libpthread.so.0`, `libc.so.6`). On OpenWrt it does not
start: `./sb_full+naive: not found` (the shell's message for a missing interpreter). musl's loader would take those
library names as itself, so `-ldflags=-I /lib/ld-musl-aarch64.so.1` might make it start, but purego's fake cgo on musl
is untested upstream, and there is no musl `libcronet.so` to load anyway.

**Size:** our `libcronet` is 8.87 MB for `windows_arm64` (2.97 MB xz) and 12.46 MB for `linux_amd64` (3.31 MB xz).
A `linux_arm64` musl build of the same Chromium should be ~9–12 MB raw and ~3–3.5 MB xz, which matches naiveproxy's
3.35 MB tar.xz. In the image that is +3.5 MB, on the overlay ~+6 MB: **naive fits the flash budget.**

**Verdict:** naive fits by size but is a project of its own: a `linux_arm64_musl` build of our cronet-go fork (Chromium
158, our patches: UDP over naive, the socket factory off the network thread, the trust anchors), and either cgo with
the musl toolchain for the core or a musl `libcronet.so` with purego proven on musl. It also brings Chromium's memory
(not measured on a router yet). Proposal: **naive is a package of its own** (`niko-naive`); the core without it refuses a naive profile (`naive
outbound is not included in this build`), as `nikod-static` does on Linux now. The owner wants it in the first router
release if it can be done (section 15), so the musl build is a step of the plan (4a), not an afterthought.

## 5. RAM

Measured on the VM (section 2): `nikod` of the router set from the data disk, a Shadowsocks profile in proxy mode, the
far end on the host. `VmRSS` and `RssAnon` from `/proc/<pid>/status`, kB. `RssAnon` is what the process itself holds
(Go's heap and stacks); the rest of `VmRSS` is the binary's pages, clean and dropped by the kernel when memory is short
(seen in the 256-connection row).

| `nikod`, phase | VmRSS | RssAnon |
|---|---:|---:|
| started, no profile connected | 34 224 | 5 412 |
| connected, at rest | 39 472 | 6 916 |
| after one 64 MB download | 41 456 | 7 708 |
| 8 downloads of 64 MB at once, peak | 44 576 | 10 816 |
| 64 connections, 150 KB/s each, peak | 50 860 | 16 668 |
| 256 connections, 40 KB/s each, peak | 44 520 | 26 212 |
| 30 s after the 256 | 35 568 | 24 780 |
| 120 s after the 256 | 35 404 | 24 536 |
| disconnected (the core stopped, `nikod` stays) | 27 404 | 9 776 |
| `GOMEMLIMIT=16MiB GOGC=50`, connected, at rest | 39 436 | 6 780 |
| the same, 256 connections, peak | 52 908 | 26 488 |
| the same, 120 s after | 53 136 | 26 536 |

The plain core (`sing-box`, lean tags, the same Shadowsocks outbound by hand): connected at rest 30 552 / 4 388; 64
connections at 150 KB/s, peak 41 520 / 13 444. So Niko's layers add ~2.5–3 MB of heap and ~6 MB of code pages over
the core (partly the tag sets: the lean core lacks Yggdrasil and the DNS tunnels).

In VPN mode at rest (TUN on the `system` stack): 34 572 / 9 852.

**What this says:**

- **At rest the client needs ~40 MB, of which ~7 MB is its own heap.** OpenWrt armsr itself used 28 MB of 232 MB
  after boot; a filogic board with Wi-Fi drivers and hostapd uses more (to measure on the device), so a 256 MB router
  keeps well over 100 MB free with Niko connected.
- **Under load the heap grows with connections, not with bandwidth:** ~16 MB at 64 slow connections, ~26 MB at 256.
  Go returns freed heap to the system slowly (two minutes later the heap was still 24.5 MB, as on Android, where it
  took ~150 s; `research/memory.md`). With many LAN clients the peak matters more than the rest.
- **The load generator shares the VM:** 256 `curl` processes took ~100 MB, which is why the code pages of `nikod` were
  dropped in that row. The kernel did not kill anything (no OOM in `dmesg`).
- **Limits:** the core has `experimental.debug.memory_limit` (sets Go's soft limit to its value / 1.5) and `gc_percent`,
  and an `oom-killer` service that closes connections under memory pressure when given `memory_limit`. `GOMEMLIMIT`
  and `GOGC` from the init script do the same for the whole of `nikod`. Measured: `GOMEMLIMIT=16MiB GOGC=50` changed
  nothing under 256 connections (peak heap 26.5 MB against 26.2 MB without them). The heap there is live: buffers of
  open connections, which no collector frees. A soft limit only makes Go collect harder; what bounds the memory is the
  number of connections and their buffers. So the router needs a cap on connections (or smaller buffers) for big LANs,
  the `oom-killer` service as the core's own brake, and `nikod`'s `oom_score_adj` raised so the kernel takes it before
  hostapd and dnsmasq.
- **Not measured:** naive (Chromium's allocator and its own pools; on Android the naive service process was 64–68 MB
  PSS), UDP-heavy load (QUIC protocols, Hysteria2), rule-sets loaded in memory (the Russian preset), the real board.

## 6. OpenWrt integration

### Packages

- **OpenWrt 25.12 uses apk** (25.12.0, March 2026, replaced opkg); 24.10 uses opkg/ipk, and its security support
  ended in September 2026 (its last release is 24.10.8). The current release is 25.12.6. Proposal: 25.12 and apk only.
- An apk built with the SDK is installed alone with `apk add --allow-untrusted`: 25.12 signs the feed's index
  (`packages.adb`), not each package. A feed of our own has its index signed with our key, and the key goes into
  `/etc/apk/keys/` on the router.
- The SDK and the ImageBuilder exist for `mediatek/filogic` (25.12.6: SDK 247 MB, ImageBuilder 564 MB, gcc 14.3.0).
  The feed's Go packages are built by `golang-package.mk` with cgo and external linking; ours are prebuilt static Go
  binaries, so the package only installs files (as upstream sing-box's own OpenWrt packages do).

### What others do

- **openwrt/packages `net/sing-box`** (1.13.21 in 25.12): `/usr/bin/sing-box`, `/etc/config/sing-box` (UCI: `enabled`,
  `user`, `conffile`, `workdir`), a procd init that runs `sing-box run -c <conffile> -D <workdir>` with respawn and a
  reload trigger, its own user (TUN needs root). Depends on `ca-bundle kmod-inet-diag kmod-tun`. Menuconfig picks tags;
  no naive.
- **homeproxy** (ImmortalWrt, LuCI): ucode generates the sing-box JSON from UCI; transparent proxy by default is
  `redirect_tproxy` (TCP by nft redirect to port 5331, UDP by tproxy to 5332, mark 101, `ip route add local 0.0.0.0/0
  dev lo table 100`), also `redirect_tun` and `tun`; the core's own outbounds carry `routing_mark` 100 against loops.
  nft rules come as fw4 includes in `/var/run/homeproxy/*.nft` and `fw4 reload`. DNS: dnsmasq gets a `conf-dir` with
  `server=127.0.0.1#5333` (all, or per domain with `nftset=` sets). procd runs the core under ujail with capabilities
  when there is no TUN.
- **nikki** (mihomo): Redirect, TPROXY and TUN modes; needs firewall4, `kmod-nft-tproxy`, `kmod-nft-socket`,
  `kmod-tun`.
- Nobody publishes a RAM comparison of tproxy and TUN on small routers.

### Transparent routing of LAN clients: TUN or tproxy

The core already has what homeproxy builds by hand: TUN with `auto_route` and **`auto_redirect`** (the core writes its
own nftables table, TCP by redirect, UDP through the TUN; the core's documentation recommends it on Linux, "better
than tproxy"). Niko's VPN mode on Linux is a TUN with `auto_route` and `strict_route` today (`nikoconf/desktop.go`).
Proposal for the router's VPN-like mode: the same TUN on the `system` stack plus `auto_redirect`, interfaces included
or excluded by the router's settings (LAN clients, the router itself), so Niko does not need its own nft scripts.
tproxy stays the fallback if `auto_redirect` and fw4 or hardware flow offloading do not get along on the device. Kernel
modules: `kmod-tun` (25 KB), `kmod-nft-queue`, `kmod-inet-diag` (13 KB); for tproxy also `kmod-nft-tproxy` and
`kmod-nft-socket` (3 KB each). They cost nothing in flash.

Proxy mode on a router is the mixed inbound on the LAN address instead of 127.0.0.1: for devices set up by hand, and
for the router's own programs.

### DNS

dnsmasq stays the LAN's resolver (DHCP names, local zones). In VPN-like mode the core's DNS takes over through dnsmasq:
`server=127.0.0.1#<port>` and `no-resolv` written into a dnsmasq `conf-dir` when Niko connects, removed when it
disconnects, as homeproxy does. Per-domain routing can later use `nftset=` the same way.

### procd and UCI

- `/etc/init.d/niko`: procd starts `nikod run -D /etc/niko --socket <path>` with respawn, `nofile` raised, a reload
  trigger on `/etc/config/niko`; `stop` disconnects first so the nft table and dnsmasq file go away.
- `/etc/config/niko`: only what OpenWrt itself needs to know (enabled, the mode, which interfaces). Profiles, nodes and
  settings stay in `nikod`'s store as on the desktop; UCI does not duplicate them.

### What nikod needs for OpenWrt (measured on the VM)

`nikod` of the router set runs on OpenWrt as it is (static Go): it imports a share link, connects in proxy mode,
answers `nikoctl` and the Rust client, carries traffic. Three things differ from desktop Linux, and VPN mode needs two
more (below):

1. **The socket path.** `nikod run` refuses to start: `socket directory: protected path is not a directory: /run`.
   On OpenWrt `/run` is a link to `/var/run`, `/var` a link to `/tmp`, and `/tmp` is world-writable, so
   `validateProtectedLinuxDirectory` refuses every path under it. With `--socket /etc/niko/niko.sock` it runs. The
   router build needs a socket place that passes the check (a root-only directory outside `/tmp`, or a check that
   accepts the sticky root-owned `/tmp`, which is safe for a root-owned 0755 directory inside it).
2. **The working directory.** `/var/lib/niko` is in RAM on OpenWrt: the store would vanish on reboot. It has to be
   `/etc/niko` (on the overlay, kept by `sysupgrade` if listed in `/lib/upgrade/keep.d`).
3. **Writes to flash.** The store is small (64 KB after one profile), but `state.json` (pings, traffic, the selected
   profile) changes often. On NAND it should be written rarely or kept in `/tmp` and saved on stop.

**VPN mode, measured.** Connected in VPN mode as on the desktop, `nikod` of the router set fails: `start
inbound/tun[tun-in]: gVisor is not included in this build` — `nikoconf`'s default stack is `mixed`, which is gVisor's
for UDP. With the stack set to `system` (`tun_implementation = 1`, set through `UpdateSettings` by the Rust prototype;
`nikoctl` has no settings command) the core comes up: TUN `niko0`, its rules 9000–9010 to table 2022, all of it gone
after `disconnect`, and the core's DNS answers. But no connection passes: fw4's input chain (policy drop, `input
REJECT` in the defaults) refuses what comes in on `niko0`, an interface in no zone, and the `system` stack receives
the TUN's TCP as input to the router. With one rule (`iifname "niko0" accept`, added by hand for the test)
`https://example.com` answered 200 through the tunnel. So the router build needs, besides the stack: a fw4 zone or an
nft include for the TUN, which the package installs and removes. LAN clients behind the router were not tried yet
(section 14, step 5).

`boxdd`'s `service` commands call `systemctl` and polkit; OpenWrt has neither. procd replaces them; the router does not
use `nikod service ...`.

### LuCI (later)

A LuCI app is JavaScript views plus an rpcd backend. The backend can be the Rust client run by rpcd with `--json`
(an `rpcd` exec plugin or a ucode module calling it), so LuCI needs no second API. Size: tens of KB.

## 7. The Rust wrapper

### What it does and what stays in Go

Niko's Go outside the core is ~29 000 lines (non-test: `nikofmt` 6 800, `nikoconf` 5 500, `nikosub` 3 500,
`nikoservice` 3 700, `nikostore` 3 200, `nikoray` 2 300, the probes and the rest), all of it checked against the
Android app by golden fixtures. Two ways to put Rust in front of the core:

| | A. Rust client of `nikod` (proposed) | B. Rust generates the config, runs the plain core |
|---|---|---|
| Rust does | the command line (`nikoctl`'s commands and the settings, which `nikoctl` lacks), OpenWrt glue (procd, UCI, dnsmasq file, LuCI backend), later more | all of the above plus share links, subscriptions, raycontrol (invite, API, probes), the store, config generation |
| Go does | `nikod`: the core, the store, `nikoconf`, links, subscriptions, raycontrol | the core only |
| Feature parity | the desktop's, at once: the same `NikoService` API (12) | after rewriting ~29 000 lines and passing the goldens |
| Flash | `nikod` 46.2 + Rust 0.86 raw | core 44.5 + Rust (a few MB) raw: 1.7 MB less |
| RAM | Go's heap of the Niko layers stays (small: below) | that small part moves to Rust |
| Before MVP | yes | no |

**Proposal: A now, B as the post-MVP Rust move**, piece by piece behind the same `NikoService` API, with the golden
fixtures in `shared/` as the judge: the store first, then links and subscriptions, config generation last. Measured
fact for that decision: Niko's own layers are 1.7 MB of the binary and a few MB of heap; the Go memory is the core's.
The RAM win the owner is after comes when the core itself leaves Go, not from moving the wrapper.

The Rust binary replaces `nikoctl` on the router (15.7 MB raw, 4.0 MB xz saved). It is a command, not a resident
daemon: procd, hotplug and rpcd run it when needed, so it costs no RAM at rest.

### The API between them

`nikod` serves gRPC (HTTP/2) on a unix socket and identifies the caller by `SO_PEERCRED`. A Rust client of it:

| Prototype (`aarch64-unknown-linux-musl`, static) | Raw | xz | What it is |
|---|---:|---:|---|
| `hello` (std only) | 0.40 | 0.14 | the floor: Rust's std and static musl |
| JSON over a unix socket (`serde`, `serde_json`) | 0.40 | 0.16 | a line of JSON each way; would need a new API in `nikod` |
| **gRPC (`tonic` 0.14, `prost`, `tokio` current-thread)** | **0.86** | **0.32** | `NikoService` from `shared/proto`: `GetInfo` and `ListProfiles` over `/etc/niko/niko.sock` |

The gRPC prototype ran on the OpenWrt VM against `nikod`: `niko dev core 1.14.6-neko-1 api 12 store 4`, then the
profile count. gRPC costs 0.46 MB raw (0.16 MB xz) over a JSON API and needs nothing new in `nikod`, so **gRPC with
tonic**. Notes: `tonic-prost-build` with `build_transport(false)` (the API's `Connect` call collides with tonic's
generated `connect`), `protoc` at build time, a small argument parser (`lexopt` or `argh`, not `clap`) to keep it
under ~1 MB.

## 8. Testing without the device

**OpenWrt armsr/armv8 under QEMU** (done for this study): the 25.12.6 image boots in ~40 s under TCG with 256 MB and
two Cortex-A53, gets an address on user-mode network, installs packages with apk (curl was installed this way), and
runs our static binaries. Enough for:

- packaging: the apk, its files, `apk add` and removal, an upgrade keeping `/etc/niko`;
- procd: start, respawn, stop, reload on UCI change;
- the store, the socket, `nikod`'s API, the Rust client, every profile kind that needs no special hardware;
- fw4 and nftables: `auto_redirect` and tproxy with a second NIC as LAN and a client behind it (a second VM or a network
  namespace), dnsmasq's handover;
- memory under load, with the caveats in section 5.

Caveats: the armsr packages are `aarch64_generic`, not `aarch64_cortex-a53`, so our apk has to be built for both or
installed with the architecture forced; TCG is slow (the 64 MB download through the core ran at ~5 MB/s), so
throughput means nothing there.

**Only the real router shows:** throughput and CPU on the real cores (AES and ChaCha speed, QUIC's userspace cost);
memory beside the Wi-Fi drivers and hostapd; hardware flow offloading (the MT7981's PPE) against `auto_redirect` and
tproxy; the NAND overlay's real compression and free space; the vendor's partitions and recovery; the kernel with BBRv3.

## 9. Developing against the real router from afar

The owner's test router is elsewhere. The options:

| Option | For | Against |
|---|---|---|
| A local Claude session on a machine next to the router (LAN) | no exposure of the router to anything; low latency | a machine to keep there, its own setup; the same rules on root (below) apply to it |
| The router on an overlay (Yggdrasil, WireGuard, Tailscale), reached from this machine | no machine there; this machine's tools and builds | the overlay is one more thing that can break; its firewall must keep the rest of the LAN closed |
| Reverse SSH from the router to a server we hold | no inbound port at the router | a long-lived outbound tunnel to keep up; one more server; the same root issue |

**The owner's choice (2026-12-05), later:** a Yggdrasil client on this development machine, peered with the raycontrol
node directly or through public peers; the router on Yggdrasil too, its firewall opening SSH only to this machine's
Yggdrasil address, with Yggdrasil's `AllowedPublicKeys` set — the router alone, nothing else of that LAN.

How it is made safe:

- The router's management Yggdrasil is the OpenWrt package (`yggdrasil`, 6.5 MB apk), **not Niko's Yggdrasil**: access
  must not depend on the software under test.
- A fw4 zone for the Yggdrasil interface: input `REJECT` except TCP 22 from this machine's `200::/7` address; no
  forwarding from that zone anywhere. The firewall is the real limit: `AllowedPublicKeys` only decides who may peer
  with the router directly, not who can reach it over the Yggdrasil network.
- The router peers outward (to the node or public peers) and listens on nothing.

**Root:** this environment's auto-mode rules deny `ssh root@*`, and OpenWrt logs in as root. A session here therefore
cannot log in as root, and must not get the same through another spelling (`ssh -l root`, a `Host` alias with
`User root`). What works instead:

- a non-root account for the session (`niko-dev`, a line in `/etc/passwd` and a home with its key; dropbear accepts it);
- what it may do as root, through `sudo` limited to one script (`/usr/libexec/niko-dev`, root's): put our binaries
  into `/tmp/niko`, start and stop them, read their logs, show (not change) `nft list ruleset`, `logread`, `free`;
- or the key restricted with a forced command (`command="/usr/libexec/niko-dev"` in `authorized_keys`), the script
  reading the requested action from `SSH_ORIGINAL_COMMAND`;
- everything else (installing, UCI, firewall, the overlay's own configuration) the owner does, or a step the owner
  approves on the spot.

## 10. Working on the real router

The test router is a production router (owner, 2026-12-05): the plan must not break it.

- **`/tmp` first.** Our binaries run from `/tmp` (tmpfs) and nothing goes to flash until it is proven. `/tmp` is RAM:
  `nikod` there costs its 46 MB raw size in RAM on top of its working set; the first runs use the lean build or
  check `free` first.
- **Back up before any install:** `sysupgrade -b /tmp/backup-<date>.tar.gz` (all of `/etc/config` and the files
  `sysupgrade` keeps), copied off the router.
- **No `sysupgrade` and no firmware flashing from a session.** Firmware (our image with BBRv3, section 11) is flashed by
  the owner, by hand, with the recovery path checked first.
- **Recovery:** check what the board has before anything else. MT7981 boards differ: some have a U-Boot web failsafe
  (GL.iNet), some have dual firmware slots (Xiaomi AX3000T's stock layout), the OpenWrt U-Boot layouts (`ubootmod`
  images of Cudy, BPI-R3) carry a recovery initramfs in UBI; a serial console is the last resort. Which board it is
  decides this: for the ZN-M5 it is checked before the device stage (section 15).
- **Our changes are reversible by one command:** VPN-like mode removes its nft table and its dnsmasq file on stop, and
  a watchdog in the first builds disconnects if the router loses its uplink for a minute (so a broken rule set does not
  cut the owner off).
- **Access** as in section 9: a non-root account or a forced-command key, over the overlay only.

## 11. Our own OpenWrt tree: BBRv3

**A package feed is enough for the client itself.** Niko, later its LuCI app and the optional naive package are
packages: built with the SDK (or as prebuilt static binaries packed by the SDK), served from a feed of our own with a
signed index, and put into an image with the ImageBuilder when we want them inside the firmware. That needs no fork.

**A fork of OpenWrt is needed only for kernel or firmware changes**, and the owner's BBRv3 is one (2026-12-05):

- Mainline Linux and OpenWrt have BBR v1 only (`kmod-tcp-bbr`). BBRv3 is Google's out-of-tree patch set
  ([google/bbr](https://github.com/google/bbr)): branches on Linux 6.8 (`bbr-v3-2024-02-22-01`), 6.13.7 (`v3`) and
  7.1 (`bbr-v3-2026-09-16-01`).
- OpenWrt 25.12's `mediatek/filogic` uses kernel **6.12** (6.12.112 in 25.12.6); OpenWrt main has moved the target to
  6.18. Google has no 6.12 branch; the backport that XanMod and CachyOS carry exists for 6.12 (CachyOS
  `kernel-patches/6.12/0002-bbr3.patch`: 16 files, +1940 −553).
- The patch changes TCP's core (`include/net/tcp.h`, `inet_connection_sock.h`, `tcp_input.c`, `tcp_output.c`,
  `tcp_rate.c`), not only `tcp_bbr.c`, so it **cannot be a kernel module**: the kernel itself is rebuilt. A rebuilt
  kernel no longer takes the official feed's `kmod-*` packages (the kernel hash differs), so our tree builds the kernel
  modules we need too.

So: **our own OpenWrt tree**, a branch off the release (`openwrt-25.12`) with the BBRv3 patch in
`target/linux/generic/` (or `mediatek/patches-6.12`), `CONFIG_TCP_CONG_BBR=y` and BBR as the default, built with the
buildroot for `mediatek/filogic` and the router's profile; Niko stays a package feed beside it, built against that tree.

What BBR changes on the router: only TCP that the router itself sends — the core's own connections to the node (VLESS
REALITY, XHTTP, naive over HTTP/2, Shadowsocks). LAN clients' traffic that the router merely forwards keeps their own
congestion control; QUIC protocols (Hysteria2, naive over HTTP/3, slipstream) have their own congestion control in
userspace, which a kernel patch does not touch (a separate study, roadmap).

Upkeep: the patch is re-applied and re-tested on every kernel bump of the release branch (6.12.x) and ported when the
target moves to 6.18; images are flashed only by the owner.

## 12. Architecture (proposal)

```
LuCI (later) ── rpcd ──┐
procd /etc/init.d/niko ┤
hotplug, the shell ────┴─> niko (Rust, ~0.9 MB): commands, OpenWrt glue (UCI, dnsmasq file), LuCI backend
                                 │ gRPC on a unix socket (NikoService, API 12)
                                 v
                          nikod (Go, 46 MB raw): boxdd + NikoService + the core in one process
                                 │ TUN + auto_route + auto_redirect (nftables), or the mixed inbound
                                 v
                          kernel: kmod-tun, nftables (fw4 beside), BBRv3 in our image
```

**Budget split** (flash; MB):

| Part | Raw | In our image (squashfs) | Installed on a stock image (overlay) |
|---|---:|---:|---:|
| `nikod`, router set (desktop − gvisor) | 46.2 | 12.9 (with the Rust client) | ~20.3 |
| `niko`, Rust | 0.9 | | ~0.4 |
| init, UCI default, scripts | <0.1 | <0.1 | <0.1 |
| **The client** | **47.1** | **~13** | **~21** |
| `niko-naive` (optional, estimated) | ~9–12 | ~3.5 | ~6 |
| LuCI app (later) | <0.1 | <0.1 | <0.1 |
| The store, rule-sets (in `/etc/niko`) | — | — | a few MB, to measure |

As flash used, the client is within 32–40 MB in every case, naive included, with the rest kept for rule-sets and
growth. As raw file size it is not: 47.1 MB, and even the lean set with the Rust client is 43.2 MB (without
Yggdrasil and the DNS tunnels). Getting under 40 MB raw would take protocols Niko's nodes use (QUIC, uTLS). Which unit
the budget means is still open (section 15, 2).

## 13. Risks

- **Memory beside Wi-Fi.** The VM has no Wi-Fi drivers; a real MT7981 board uses more at rest. Go's heap grows with
  open connections (26 MB at 256 slow ones) and `GOMEMLIMIT` does not bring it down (section 5); without a bound the
  core can push the router into the OOM killer, which may take hostapd or dnsmasq rather than `nikod`. Mitigation: a
  cap on connections for big LANs, the core's `oom-killer` service, `nikod`'s `oom_score_adj` raised, a test with many
  LAN clients on the device.
- **`auto_redirect` against fw4 and flow offloading.** Two writers of nftables, and the PPE bypassing nft for offloaded
  flows. Mitigation: test on the device; tproxy as the fallback.
- **Locking the owner out** of a production router by a rule or a DNS change. Mitigation: section 10 (the `/tmp` stage,
  one-command undo, the uplink watchdog, the management overlay independent of Niko).
- **BBRv3 upkeep:** an out-of-tree patch on every kernel bump, and the kernel modules of our own build from then on.
- **Two toolchains to keep:** Go for `nikod` and Rust for the client, plus the OpenWrt buildroot; CI time.
- **naive** needs a musl build of our Chromium fork; until then naive profiles do not work on the router.
- **Flash wear** from the store's frequent writes (`state.json`) on NAND.
- **Desktop assumptions** (systemd, polkit, `/run`, the `mixed` stack, an open input path for the TUN) show up one by
  one on OpenWrt; the five found so far are in section 6.

## 14. The plan

1. **Router build of `nikod`** (Go, no new features): the router tag set (desktop − gvisor) for `linux/arm64`;
   `--socket` and `-D` defaults for OpenWrt (or a router names set in `cmd/nikod`); the protected-path check that
   accepts OpenWrt's `/tmp`; `state.json` written rarely. CI builds it and runs the QEMU smoke test (below).
2. **The Rust client `niko`**: a crate in a repository of its own (owner, section 15), tonic over the socket,
   `nikoctl`'s commands one by one with the same texts (`nikoctl`'s tests as the reference), `--json` for LuCI.
3. **QEMU stand**: a script that boots the armsr image, installs the apk, runs import → connect → traffic → disconnect,
   and checks memory; in CI as a nightly job.
4. **The package and the feed**: `niko` apk (files: `nikod`, `niko`, init, UCI default, `keep.d`), our feed with a
   signed index, for `aarch64_cortex-a53` (and `aarch64_generic` for QEMU).
4a. **naive for the router** (owner: in the first release if possible): a `linux_arm64` musl `libcronet` from our
   cronet-go fork's build (Chromium 158, our patches), linked as upstream does for musl (cgo, static) or loaded with
   purego once that is proven on musl; the `niko-naive` package. The build runs in the fork's CI, started by the owner.
5. **Router mode in `nikoconf`**: VPN-like mode as TUN `system` + `auto_route` + `auto_redirect` with interface choice,
   and the fw4 zone (or nft include) that lets the TUN's traffic in; WireGuard endpoints `"system": true`; the mixed
   inbound on the LAN address in proxy mode; dnsmasq handover; tested in QEMU with a LAN client.
6. **On the real router (from `/tmp`)**: after the backup and the recovery check; memory with Wi-Fi, throughput,
   offloading. Then the decision on what is installed to flash.
7. **Our OpenWrt tree with BBRv3** for `mediatek/filogic` and the router's profile; the image with Niko from the feed;
   flashed by the owner.
8. **Later:** the LuCI app; the router-specific behaviour agreed on the device; then the Rust move
   (section 7, B).

## 15. The owner's answers (2026-12-05) and what stays open

Answered:

1. **The board:** ZN-M5 (MT7981B), the first device to hand. Its OpenWrt profile, flash layout and recovery path are
   checked when the QEMU stage ends (section 10: before anything is run on it).
3. **naive:** in the first router release if it can be done. So the `linux_arm64` musl build of our cronet-go fork
   (section 4) moves from "later" into the plan (step 4a), and `niko-naive` stays a package of its own only so that a
   router short of flash can leave it out.
4. **VPN-like mode by default:** everything that goes to the Internet goes through the VPN — every LAN client and the
   router's own traffic. Exceptions (clients or destinations left out) are settings on top of that default.
6. **OpenWrt release:** 25.12.6 is the base (apk); 24.10 is not supported.
7. **BBRv3 on the router:** studied on the physical device, when it is there; no kernel work before that.
8. **The Rust code** lives in a repository of its own, not in this one. It takes `shared/proto` and the golden fixtures
   from this repository by a pinned commit, as niko-desktop does.
9. **Access and root:** settled in practice on the device. What needs root on the router, the router's owner does
   himself; a session does not.

Still open:

2. **The flash budget's unit.** Proposed reading: 32–40 MB of flash actually taken (the client takes ~13 MB in our
   image, ~21 MB installed on a stock one, naive +3.5 to +6 MB), not the files' raw size (47.1 MB).
5. **Where the settings live.** Proposed: profiles, subscriptions, nodes and routing rules stay in `nikod`'s store
   under `/etc/niko` (the desktop's format; changed with the `niko` command and later the LuCI page; kept over
   `sysupgrade` by `keep.d` and included in its backup). `/etc/config/niko` (UCI) holds only what OpenWrt itself
   switches: started at boot or not, the mode (VPN or proxy), which LAN interfaces and clients go through the VPN.
   The alternative — every profile as a UCI section, editable with `uci set` and LuCI's standard forms — means
   translating between UCI and the store both ways, and the profiles' keys in `/etc/config` as plain text.
