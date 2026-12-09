# Ulanzi TC002 Custom Linux 4.9.84 Kernel & Fail-Safe 2-Mode USB Dual-Boot

This document describes the finalized **4-layer (`L0`–`L3`) dual-boot platform**, custom `pioneer3` Linux `4.9.84` payload, and engineering lessons learned for the Ulanzi TC002 (SigmaStar `pioneer3` / SSD210, dual Cortex-A7, 64 MB DDR, 32 MB SPI NOR) **without replacing U-Boot (`mtd0[0x00000..0x4DFFF]`) or touching NOR `KERNEL`/`rootfs`/`res` (`mtd1`–`mtd5`)**.

*(Historical prototype scripts such as `tc002-usb-init.c`, `build-tc002-env-dev.py`, `tc002-mtd-write-block.c`, and `build-tc002-usb-phase1.sh` are archived for reference only under [scripts/dev/](../scripts/dev/README.md).)*

---

## 1. Finalized Four-Layer Architecture (`L0`–`L3`)

The platform implements a strict **2-mode dual-boot** model (retiring the legacy hybrid "stock kernel + USB rootfs" fallback so NOR `/data` can never be polluted by USB workloads):

- **Mode A — USB OS:** `TC002BOOT` USB stick inserted + valid `tc002boot/manifest.txt` (`format=1`) + verbatim `loader.compat` match -> `stage1` soft-boots the payload kernel (`zImage` + appended DTB + `initrd.cpio.gz`) with `softboot=1 mtdparts=…ro panic=5` and unlocked RAM (`mma_heap=mma_heap_name0,miu=0,sz=0x800000`).
- **Mode B — Pure Factory:** USB stick unplugged, OR validation/`loader.compat` fails, OR the payload fails health confirmation across `max_attempts` (`last=giveup`) -> stock kernel boots untouched NOR `/sbin/init` with untouched factory NOR `/data` (factory RAM unlock **OFF by default**; optional via `--unlock-ram` / `ram-unlock`).

### 1.1 Host CLI (`tc002-tool`), Device Flasher (`L0`), and `stage1` Selector (`L1`)
- **Go Host CLI ([host/tc002-tool](../host/tc002-tool/README.md)):** Single static cross-platform binary (`status`, `plan`, `backup`, `install`, `upgrade-stage1`, `ram-unlock --enable|--disable`, `uninstall`, `restore-block4`, `ramlog-dump`) with pure-Go ADB-over-TCP (`:5555`), `exec:` streaming + bounded 512 KiB `dd` + `sync:RECV` fallback, `/tmp/` staging with on-device SHA-256 verification, and `--i-accept-uboot-erase-window` safety gating.
  - **AWTRIX NG `:5555` note:** Stock factory firmware exposes Wi-Fi ADB on `:5555`, whereas AWTRIX NG disables `:5555` at boot — connect via USB if starting from an AWTRIX NG clock, or use the bundled Dropbear SSH (`-D /data/etc/dropbear` on `:22`) for Wi-Fi updates in Mode A.
  - **USB provisioning & desktop app:** `tc002-tool setup` and the **TC002 Setup** desktop app ([tc002-setup-desktop.md](tc002-setup-desktop.md), `cmd/tc002-gui`) download, verify, and stage AWTRIX NG and/or Atomicstack, optional Wi-Fi/SSH credentials, and clean/persistent rootfs modes onto `TC002BOOT`.
- **Structural `L0` ENV Engine ([platform/tc002-dualboot](../platform/tc002-dualboot/main.c)):** Validates U-Boot redundant ENV copies (`0x4E000`/`0x4F000`, rolling `0..255` serial counter), replaces `init=/sbin/init` -> `init=/bin/sh` in-place, appends the frozen `-- -c` hook strictly at the end of `bootargs` (preserving `mtdparts=` before `--` and `mtd0[0x00000..0x4DFFF]` byte-for-byte), and protects block-4 writes with in-process `mlock()` rollback + `restore-block4` recovery.
- **Minimal `L1` Boot Selector ([platform/tc002-stage1](../platform/tc002-stage1/main.c), `/data/tc002/stage1`):**
  1. Fails closed immediately if `/proc/cmdline` is unreadable or contains space-tokenized `softboot=1` (1 s WDT reboot; zero NOR writes).
  2. Scans `/sys/block/sd*` for FAT32 label `TC002BOOT` (never hardcodes `sda`).
  3. Parses `tc002boot/manifest.txt` (`format=1`, strict `[A-Za-z0-9._/-]` relative paths), checks `uname -v` verbatim against `tc002boot/loader/loader.compat` (preserving leading `#`), and verifies SHA-256 of `loader`, `kernel`, optional `dtb`, and optional `initrd`.
  4. Updates `tc002boot/state.txt` (`attempts=N+1`, `last=booting`; or consumes single-shot `boot.once`), `fsync`s, unmounts, and **immediately remounts `TC002BOOT` `MS_RDONLY`** before `SYS_init_module`.
  5. Dynamically converts stock `mtdparts=` so every NOR partition has `ro`, writes `softboot=1 <mtdparts…ro> panic=5 tc002.attempt=N <manifest cmdline>` to `/tmp/stage1.cmdline`, clamps `wdt_sec` to `10..45` (default `45`), and invokes `SYS_init_module`.

### 1.2 Softboot Loader v2 (`L2`: `tc002-softboot-<build>.ko`)
Implemented in [tc002_softboot.c](../scripts/tc002-softboot/tc002_softboot.c), [tc002_libfdt.c](../scripts/tc002-softboot/tc002_libfdt.c), and [softboot_tramp.S](../scripts/tc002-softboot/softboot_tramp.S), paired with [loader.compat](../scripts/tc002-softboot/loader.compat):
- **Boot formats:** Supports compressed ARM **`zImage`** (`0x016F2818` at `+0x24`; reference `4.9.84` payload ships `zImage` + appended DTB + `initrd.cpio.gz` via `ATAG_INITRD2`, halving staging RAM so softboot succeeds cleanly even when factory U-Boot keeps `mma_heap=0x1800000`) as well as uncompressed `Image` and external `board.dtb` patched via `libfdt`.
- **Non-overlapping staging & TOCTOU closure:** Rejects any `alloc_page()` physical page overlapping `[kernel_addr, kernel_end)`, `[dtb_addr, dtb_end)`, `[initrd_addr, initrd_end)`, or `[ATAG_LOAD_PA, ATAG_END)`; coalesces contiguous physical runs (`ATAG_OFF=0xE000`, up to 4,096 descriptors guarded by `BUILD_BUG_ON`); and re-verifies SHA-256 over the staged RAM pages before shutting down.
- **Hardened reset path:** Refuses `init_module` with `-EPERM` under `softboot=1`, arms the 12 MHz SoC WDT (`10..45` s) **before** `kernel_restart_prepare()`, parks CPU1 cleanly (spinning into a 1 s WDT reset on timeout rather than jumping into unparked memory), and jumps through the identity-mapped trampoline into the payload kernel.

### 1.3 Custom `pioneer3` Linux `4.9.84` Kernel + Cleanroom Drivers (`L3`)
Built in Docker ([Dockerfile.tc002-kbuild](../scripts/Dockerfile.tc002-kbuild)) using [apply-patches.sh](../scripts/tc002-kernel/apply-patches.sh) and [pioneer3-tc002-custom.config](../scripts/tc002-kernel/pioneer3-tc002-custom.config):
- **Enabled features:** `CONFIG_BLK_DEV_INITRD=y`, `CONFIG_RD_GZIP=y`, `ext4` (`ext3`/`ext2`), `overlayfs`, `zram` + LZ4 + swap, `IPv6`, `CONFIG_SS_MSPI` + `CONFIG_SPI_SPIDEV` (`/dev/spidev0.0`), and stripped loadable modules (`/lib/modules/4.9.84/`). `CONFIG_BLK_DEV_LOOP` stays unset to preserve stock `loop.ko` compatibility.
- **Cleanroom drivers & Review 1 hardening:**
  - [zkswe_net_pm.c](../scripts/tc002-kernel/zkswe_net_pm.c): Wi-Fi/BT power sequencing & SDIO rescan with mutex-synchronized `wifi_state`.
  - [zkswe_oflash.c](../scripts/tc002-kernel/zkswe_oflash.c): `/dev/oflash` OTP/UniqueID/MD5/sbox parity with `ctx->lock` across `read`/`write`/`llseek`, `-EINVAL` oversize guard, `-ENODEV` `mmap`, and QSPI bus synchronization with `mtd_serflash`.
  - [zkswe_ssd_knob.c](../scripts/tc002-kernel/zkswe_ssd_knob.c): Rotary encoder (`0xdead:0xbeef`) preserving repeated same-direction detents across IRQ/polling modes.
  - [zkswe_otg_stub.c](../scripts/tc002-kernel/zkswe_otg_stub.c): `otg_role` sysfs stub + interruptibly-blocking `/dev/android_adb` miscdevice so stock `adbd` sleeps at 0% CPU without binding TCP `0.0.0.0:5555`.
- **Compile-time ABI guards (`BUILD_BUG_ON`):** Enforces exact struct layout compatibility (`sizeof(struct sk_buff) == 168`, `struct net_device` offsets, `offsetof(struct request_queue, queuedata) == 0x2e8`, `sizeof(sector_t) == 4`) for all 13 stock proprietary `.ko` modules (`mhal`, `mi_*`, `fbdev`, `loop`, `awtrix_pcm`, `aic8800_*`).

### 1.4 Flashable `tc002-usb-boot.img.xz`, Auto-`p2` `initramfs`, RO Overlay & WDT Confirm
Built by [build-usb-image.sh](../platform/usb-image/build-usb-image.sh):
- **Compact 1-partition image:** `tc002-usb-boot.img.xz` ships a single **512 MiB FAT32 partition (`TC002BOOT`, `p1`)** with `p2`–`p4` empty.
- **Boot #1 `initramfs` auto-`p2` ([init](../platform/usb-image/initramfs/init), [mbr-add-p2.c](../platform/usb-image/initramfs/mbr-add-p2.c)):**
  1. Scans `/sys/block/sd*` for `TC002BOOT`, mounts `p1` read-only, unpacks project-only `overlay.tar.gz` into `tmpfs` (`/mnt/ovl`), and **unmounts `p1`** before touching MBR (`BLKRRPART` never hits `-EBUSY`).
  2. Verifies MBR safety (`0x55AA`, FAT32 `p1`, refuses GPT `0xEE` with `GPT_DETECTED` and foreign `p2` with `FOREIGN_P2_PRESENT`; full-disk manual FAT32 sticks with `< 256 MiB` free tail fail cleanly with `NO_DATA_PARTITION`).
  3. Stages `p2` across remaining sectors (1 MiB aligned, capped at `end_lba <= 0xFFFFFFFE`) with type **`0xDA`** (safe retry across power cuts), formats `TC002DATA` `ext4` (`-O ^huge_file,^orphan_file,^metadata_csum,^metadata_csum_seed,^64bit -E nodiscard,lazy_itable_init=1,lazy_journal_init=1`) while petting WDT, seeds initial Wi-Fi/config (`wpa_supplicant.conf`, `property/`, `setting.ini`, `authorized_keys`) from strictly read-only NOR `mtd:data` (`MS_RDONLY`), writes `/data/.tc002data-ready`, and flips `p2` type **`0xDA` -> `0x83`**.
- **Zero-proprietary overlay rootfs ([rc.patch.awk](../platform/usb-image/overlay/usr/local/share/tc002/rc.patch.awk)):** Mounts NOR `/dev/mtdblock2` read-only, patches `init.rc` and `ssd_init.sh` in `tmpfs` (enforcing read-only `/config`, `/res`, and `/mnt/nor-data`, activating 16 MiB LZ4 `zram0` swap, starting bundled Dropbear SSH `-D /data/etc/dropbear` on `:22`, and wiring `service zkswe` to [tc002-usb-awtrix.sh](../platform/usb-image/overlay/usr/local/bin/tc002-usb-awtrix.sh)), and switches root into `overlayfs` (`lowerdir=/mnt/ovl:/mnt/mtd2,upperdir=/mnt/rw/upper,workdir=/mnt/rw/work`, no `nandwrite` applet included).
- **Verified WDT disarm & `vold`-safe state update ([tc002-softboot-confirm.sh](../platform/usb-image/overlay/usr/local/bin/tc002-softboot-confirm.sh), [tc002_ramlog_tool.c](../scripts/tc002-kernel/tc002_ramlog_tool.c)):** Confirms `/data` (`ext4` + `.tc002data-ready`), Dropbear SSH, and `awtrix-tc002d` `:80/api/v1/device` (if installed on `/data/awtrix-ng/release`), disarms WDT in strict glitch-free order (`WDT_CLR=1` -> `L=0` -> `H=0` -> readback `L==0 && H==0`), and **only then** resets `tc002boot/state.txt` (`attempts=0`, `last=ok`), reusing `vold`'s `/proc/mounts` mountpoint when present.

---

## 2. Engineering Notes & Pitfalls

1. **Struct ABI layout with proprietary binary `.ko` blobs:**
   Stock prebuilt `4.9.84` modules dereference fixed struct offsets:
   - `CONFIG_XFRM=y` grows `struct sk_buff` (`168` -> `176` B) -> keep off.
   - `CONFIG_IPV6=y` inserts `ndisc_ops` mid-`struct net_device` -> move `ndisc_ops` to the tail of `struct net_device` in `include/linux/netdevice.h`.
   - `CONFIG_CFG80211_WEXT=y` shifts `struct wiphy` -> keep only `CONFIG_WIRELESS_EXT=y`.
   - `CONFIG_DEBUG_FS=y` shifts `request_queue->queuedata` (`0x2e8` -> `0x2f0`), breaking `loop.ko` -> keep off (and keep `CONFIG_BLK_DEV_LOOP` unset).
   - `CONFIG_LBDAF` widens `sector_t` to 64-bit -> keep 32-bit `sector_t`, cap `p2` `end_lba <= 0xFFFFFFFE`, and format `ext4` with `-O ^huge_file,^orphan_file,^metadata_csum,^metadata_csum_seed,^64bit`.
2. **Split-placement `bootargs` invariant in `L0`:** Stock `init=/sbin/init` sits mid-`bootargs` before `LX_MEM=` and `mtdparts=`. Because Linux stops parsing kernel parameters at `--`, `init=/bin/sh` must be substituted in-place while `-- -c "..."` is appended strictly at the very end of `bootargs`.
3. **External MCU ~60 s watchdog vs SoC WDT:** An external MCU on `ttyS1` cold-resets the board after ~60 s on a hard hang, wiping SDRAM `ramlog` (`0x23FE2000`). Clamping `wdt <= 45` s ensures the internal SoC WDT resets cleanly while preserving `ramlog`.
4. **AWTRIX `erasesize` & `:5555` checks:** `libawtrix-loader.so` expects `erasesize = 64 KiB` in `/proc/mtd` and never opens `/dev/mtd*` `O_RDWR` under `mtdparts=…ro`; blocking `/dev/android_adb` prevents stock `adbd` from opening TCP `:5555` (`awtrix-tc002d` refuses Wi-Fi startup if `:5555` is listening).

---

## 3. Operations & Recovery Quick Reference

- **Mode B (Pure Factory):** Unplug the USB drive and power-cycle. Stock NOR `mtd0`–`mtd6` boots untouched.
- **Inspect stock NOR `/data` from Mode A (USB OS):** Mounted strictly read-only at `/mnt/nor-data`.
- **Single-shot trial boot without incrementing `attempts`:** Create an empty `tc002boot/boot.once` file on the `TC002BOOT` FAT32 partition (`stage1` unlinks it before softboot and still enforces the `<= 45` s WDT).
- **Reset `last=giveup` after fixing a broken USB payload:** Edit `tc002boot/state.txt` on `TC002BOOT` back to `attempts=0` and `last=ok`.
- **Dump crash/panic `ramlog`:**
  - From Mode B (Pure Factory over Wi-Fi): `tc002-tool ramlog-dump --host <TC002_IP>`
  - From Mode A (USB OS over Dropbear SSH): `/usr/local/bin/tc002-ramlog-tool --dump`
- **Load extra kernel modules (Mode A):** `/usr/local/bin/busybox modprobe <name>` (`/lib/modules/4.9.84/`).
