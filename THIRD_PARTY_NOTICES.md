# Third-Party Notices & Credits

`tc002-dualboot` builds upon, integrates with, or credits the following open-source projects, community hardware research, libraries, and typefaces. No proprietary Ulanzi firmware images or third-party runtime archives are redistributed in this repository; optional clock runtimes are downloaded directly from their upstream releases and verified by SHA-256 on the user's computer.

---

## 1. TC002 Runtimes, Tooling & Community Research

### AWTRIX NG (`Blueforcer/awtrix-ng`)
- **Project:** <https://github.com/Blueforcer/awtrix-ng>
- **Author:** Steffen ("Blueforcer") and contributors
- **Role:** Primary custom pixel-clock runtime (`usb-awtrix-ng-tc002.zip` and `.awup` updates) staged onto `TC002DATA` by `tc002-tool setup` / **TC002 Setup**, microphone MCU update workflow, and upstream documentation of the macOS Apple Silicon USB ADB stall (`Blueforcer/awtrix-ng#155`).

### Atomicstack TC002 Customisation (`atomicstack/tc002-customisation`)
- **Project:** <https://github.com/atomicstack/tc002-customisation>
- **Author:** Atomicstack
- **Role:** Community SigmaStar SSD210 / Ulanzi TC002 hardware teardown, kernel/firmware/MCU research (`TEARDOWN.md`, `KERNEL.md`, `FIRMWARE.md`, `DEVICE.md`, `RUNTIME.md`), alternative TC002 runtime (`tc002-runtime-v0.3.8.tar.gz`) staged on demand by `tc002-tool setup`, and the internal `res` bootstrap layout compatible with `tc002-tool internal build` and `platform/tc002-res/build-res-image.sh`.

### TC002 Tools (`Daniel-Nashed/tc002-tools`)
- **Project:** <https://github.com/Daniel-Nashed/tc002-tools>
- **Author:** Daniel Nashed
- **Role:** Standalone static ARM32 `nshbox` (`v0.9.1`) and `dropbearmulti` (`v0.9.1`) builds for the Ulanzi TC002. `nshbox` is downloaded on demand and verified against its reviewed SHA-256 by `tc002-tool toolbox install` and `tc002-tool setup`.

---

## 2. Linux Kernel, Softboot Loader & USB Image Packages

### Linux Kernel `4.9.84` / SigmaStar `pioneer3` BSP & `libfdt`
- **License:** GNU General Public License v2.0 (`GPL-2.0`, see [LICENSE-GPL-2.0.txt](LICENSE-GPL-2.0.txt))
- **Scope:** `scripts/tc002-softboot/` (`tc002-softboot-<build>.ko` softboot kernel module and FDT helpers adapted from Linux kernel `lib/fdt*.c`) and `scripts/tc002-kernel/` (SigmaStar `pioneer3` `4.9.84` kernel patch series and cleanroom GPL-2.0 drivers `zkswe_net_pm.c`, `zkswe_oflash.c`, `zkswe_ssd_knob.c`, `zkswe_otg_stub.c`).

### USB Boot Image Userspace (`platform/usb-image/Dockerfile.imgbuild`)
When building `tc002-usb-boot.img.xz` from source, the builder image packages the following open-source ARMv7 musl components from Alpine Linux:
- **BusyBox** (<https://busybox.net/>) — Licensed under **GPL-2.0** (`nandwrite` applet omitted for NOR flash safety).
- **Dropbear SSH** (<https://matt.ucc.asn.au/dropbear/dropbear.html>, by Matt Johnston) — Licensed under **MIT-style license**.
- **e2fsprogs / `mke2fs`** (<https://e2fsprogs.sourceforge.net/>, by Theodore Ts'o and contributors) — Licensed under **GPL-2.0**.
- **musl libc** (<https://musl.libc.org/>, by Rich Felker and contributors) — Licensed under **MIT**.

---

## 3. Host Go Dependencies (`host/tc002-tool/go.mod`)

- **[`github.com/ulikunitz/xz`](https://github.com/ulikunitz/xz)** — Copyright (c) 2015–2024 Ulrich Kunitz — **BSD-3-Clause License**. Used for pure-Go `.img.xz` decompression and SquashFS 4.0 XZ decompression/compression.
- **[`golang.org/x/crypto`](https://pkg.go.dev/golang.org/x/crypto), [`golang.org/x/sys`](https://pkg.go.dev/golang.org/x/sys), [`golang.org/x/term`](https://pkg.go.dev/golang.org/x/term)** — Copyright (c) 2009 The Go Authors — **BSD-3-Clause License**.

---

## 4. Embedded Typefaces (`host/tc002-tool/internal/gui/web/fonts/`)

- **Silkscreen** (<https://github.com/googlefonts/silkscreen>) — Copyright (c) 2001 Jason Kottke / The Silkscreen Project Authors — **SIL Open Font License 1.1** ([LICENSE-fonts.txt](host/tc002-tool/internal/gui/web/LICENSE-fonts.txt)).
- **IBM Plex Sans & IBM Plex Mono** (<https://github.com/IBM/plex>) — Copyright (c) 2017 IBM Corp. — **SIL Open Font License 1.1** ([LICENSE-PlexSans.txt](host/tc002-tool/internal/gui/web/fonts/LICENSE-PlexSans.txt), [LICENSE-PlexMono.txt](host/tc002-tool/internal/gui/web/fonts/LICENSE-PlexMono.txt)).

---

## 5. Build Toolchain

- **Zig (`zig cc`)** (<https://ziglang.org/>) — **MIT License**. Used in CI and local builds to cross-compile deterministic static ARMv7 musl device binaries (`tc002-dualboot`, `tc002-stage1`, `mbr-add-p2`, `tc002-ovl-opaque`, `tc002-ramlog-tool`).
