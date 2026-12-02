# Ulanzi TC002 Custom Linux 4.9.84 Kernel & Fail-Safe USB Dual-Boot

This document captures the completed Path B architecture, live verification results, and engineering lessons learned for running a custom-built `4.9.84` kernel and isolated USB rootfs/`/data` stack on the Ulanzi TC002 (SigmaStar `pioneer3` / SSD210, dual Cortex-A7, 64 MB DDR, 32 MB SPI NOR) **without modifying U-Boot (`mtd0`) or the stock NOR `KERNEL` (`mtd1`)**.

---

## 1. What Was Achieved

### 1.1 Zero-MTD-Write Path B Softboot (`tc002-softboot.ko`)
- U-Boot executes unmodified from SPI NOR `mtd0` and boots the stock LZMA `KERNEL` (`mtd1`, `#1624`) into the stock NOR `/data` entry hook `/data/bin/tc002-usb-init`.
- [scripts/tc002-usb-init.c](../scripts/tc002-usb-init.c) checks `/mnt/usb1` (`sda1` FAT32) for `softboot.once` or `softboot.auto` (guarded by `softboot.fail`) and loads [scripts/tc002-softboot/tc002_softboot.c](../scripts/tc002-softboot/tc002_softboot.c) + [softboot_tramp.S](../scripts/tc002-softboot/softboot_tramp.S).
- `tc002-softboot.ko` reads `Image.next` (custom uncompressed `Image` with appended DTB) and `softboot.cmdline`, parks CPU1 cleanly via hotplug, copies the payload into SDRAM via the ID-mapped trampoline in SRAM/DDR, and boots straight into the custom kernel with `softboot=1`.
- Neither `mtd0` (`BOOT0`/`ENV`) nor `mtd1` (`KERNEL`) is ever written (`mtd0` SHA-256 unchanged at `f70fd9a85eb943ca8f38e0f3e7558c597f031a71a817106ff42ab6dd4d530b8f`).

### 1.2 Custom `pioneer3` Linux `4.9.84` Kernel + Cleanroom Drivers
Built inside Docker (`tc002-kbuild:bookworm`, GCC 12.2 ARMv7 hard-float) on an `ext4` volume (`tc002-kernel-src`) using [scripts/tc002-kernel/apply-patches.sh](../scripts/tc002-kernel/apply-patches.sh):
- **Enabled features:** `ext4` (with `ext3`/`ext2`), `overlayfs`, `zram` + LZ4 + swap, `IPv6`, `CONFIG_SS_MSPI` + `CONFIG_SPI_SPIDEV` (`/dev/spidev0.0`), and stripped loadable modules (`/lib/modules/4.9.84/`, including `usbserial.ko`, USB network, HID, and audio modules).
- **Cleanroom drivers written from behavioral specs:**
  - [zkswe_net_pm.c](../scripts/tc002-kernel/zkswe_net_pm.c): `zkswe,net-pm` Wi-Fi/BT power sequencing & `sigmastar_mmc_rescan_card()` SDIO rescan.
  - [zkswe_oflash.c](../scripts/tc002-kernel/zkswe_oflash.c): `/dev/oflash` SPI NOR OTP/UniqueID/MD5/sbox ioctl parity (`DRV_SPINOR_ReadOTP`/`DRV_SPINOR_ReadUniqueID`, byte-for-byte identical output vs stock `probe-oflash`).
  - [zkswe_ssd_knob.c](../scripts/tc002-kernel/zkswe_ssd_knob.c): `zkswe,ssd-knob` rotary encoder registering `knob_key` (`EV_ABS`/`ABS_X`, `0xdead:0xbeef`) with IRQ + 1 ms hrtimer polling fallback.
  - [zkswe_otg_stub.c](../scripts/tc002-kernel/zkswe_otg_stub.c): `zkswe,sstar-otg` `otg_role` sysfs stub (`usb_host`) + interruptibly-blocking `/dev/android_adb` miscdevice so stock `adbd` sleeps idle at 0% CPU instead of binding TCP `0.0.0.0:5555`.
- **Full stock module & userland compatibility:** All 13 stock runtime `.ko` modules (`mhal`, `mi_common`, `mi_sys`, `mi_gfx`, `mi_rgn`, `mi_ao`, `mi_panel`, `mi_disp`, `fbdev`, `loop`, `awtrix_pcm`, `aic8800_bsp`, `aic8800_fdrv`), AWTRIX NG 1.3.0 LED matrix display + Wi-Fi (`502wifi`), `weather` service (`:8081/health`), and Dropbear SSH (`:22`/`:::22`) run cleanly.

### 1.3 Zero-UART Persistent `ramlog` + Fail-Safe `softboot.auto`
- Kernel `printk` mirrors into U-Boot-untouched SDRAM at PA `0x23FE2000` (VA `0xF9802000`, mapped in `arch/arm/mach-sstar/pioneer3/soc.c`), inspected after watchdog resets via [tc002_ramlog_tool.c](../scripts/tc002-kernel/tc002_ramlog_tool.c) (`/data/bin/tc002-ramlog-tool --dump`).
- Every `softboot.auto` boot creates `/mnt/usb1/softboot.fail` before `init_module` and arms the SoC 12 MHz hardware watchdog for **45 s** (`wdt_sec=45`).
- `/usr/local/bin/tc002-softboot-confirm.sh` (baked into `rootfs-usb.sqsh` via [scripts/build-tc002-usb-phase1.sh](../scripts/build-tc002-usb-phase1.sh)):
  1. Waits up to 30 s for Dropbear (`kill -0` on `/tmp/dropbear.pid`) and immediately disarms the WDT via `/data/bin/tc002-ramlog-tool --disarm-wdt`.
  2. Waits up to 30 s for `http://127.0.0.1/api/v1/device` (AWTRIX NG live) and `/mnt/usb1` mounted.
  3. Only then deletes `/mnt/usb1/softboot.fail` + `sync`. If anything stalls or fails, either the 45 s WDT resets the board or `softboot.fail` keeps the next reboot on stock `#1624`.

### 1.4 Complete NOR vs USB `/data` Isolation (`sda3` `ext4`) & Auto-Zram
- **USB `/dev/block/sda3` (13.7 GB):** Formatted as Linux 4.9-compatible `ext4` (`-L tc002-data -O ^huge_file,^orphan_file,^metadata_csum,^metadata_csum_seed,^64bit`) and populated from NOR `/data`.
- **`/etc/usb-data-premount` pre-mount in `tc002-usb-init`:** Before `pivot_root`, `tc002-usb-init` checks `/proc/filesystems` for `ext4`:
  - **Custom kernel (`softboot=1`):** Mounts `sda3` (`ext4`) directly onto the new rootfs `/data`, verifies `awtrix-ng` + `bin/sshd.sh`, writes `/tmp/usb-init.log` to `/mnt/usb1/data/usb-init.log`, and `umount2("/data", MNT_DETACH)` detaches NOR `mtd:data` with **zero NOR writes**.
  - **Stock kernel fallback (`#1624`, no `ext4`):** Falls back cleanly via `MS_MOVE` (`mtd:data`) to `/mnt/usb1/data` so recovery SSH & AWTRIX keep working.
- **Read-only NOR inspection:** `ssd_init.sh` mounts `mtd:data` read-only at `/mnt/nor-data` (`jffs2, ro`) when `/data` is `ext4`. Writing to `/mnt/nor-data` fails with `Read-only file system`, and `/mnt/nor-data/usb-init.log` SHA-256 stayed identical (`47ba250e96dc158fd06dc3561fab1dcf0e3fc46edc3656bf283d8a12a904b41b`) across two consecutive reboots.
- **Auto-zram:** `ssd_init.sh` initializes `/dev/block/zram0` with **16 MiB LZ4** compressed swap (`cat /proc/swaps`) on every USB boot.

---

## 2. Verification Summary (Two Consecutive Unattended Reboots)

Verified end-to-end across **Reboot #1** (OTA `rootfs-usb.sqsh.pending` apply + `softboot.auto` + `sda3` switch) and **Reboot #2** (unattended `softboot.auto` steady-state), captured in `build/tc002-kernel/priority3-verify.txt`:
- **Kernel & CPUs:** `Linux awtrixng 4.9.84 #17 SMP PREEMPT Wed Dec 2 12:10:14 UTC 2026 armv7l`, `softboot=1`, `cpus_online: 0-1`, `/etc/usb-booted = tc002-usb-rootfs phase4-dualboot`.
- **Fail-safe confirmation:** `WDT_DISARMED` + `SOFTBOOT_CONFIRMED`, `/mnt/usb1/softboot.fail` removed automatically, uptime exceeded 55 s without WDT reset.
- **`/data` isolation:** `/data` mounted `ext4 rw` (13.7 GB); `/mnt/nor-data` mounted `mtd:data jffs2 ro` (`Read-only file system`); `/data/.usb-data-sentinel` persisted from Reboot #1 -> Reboot #2 without appearing in `/mnt/nor-data/`; NOR `usb-init.log` SHA-256 remained `47ba250e...` (0 NOR writes).
- **Memory & modules:** `/dev/block/zram0` `16380 kB` `[lz4]` swap active; `/usr/local/bin/busybox modprobe usbserial && modprobe -r usbserial` succeeded; all 13 stock runtime modules + IPv6 (`lo`, `wlan0`) loaded; `:80/api/v1/device` and `:8081/health` returned OK; `netstat -lnt` had no TCP `:5555`; `mtd0` SHA-256 unchanged.

---

## 3. What We Learned (Engineering Notes & Pitfalls)

1. **Struct ABI layout is fragile with proprietary binary `.ko` blobs:**
   Even on the exact same `4.9.84` source tree, stock prebuilt modules (`mhal.ko`, `mi_*.ko`, `loop.ko`, `aic8800_fdrv.ko`) dereference hardcoded kernel struct offsets:
   - `CONFIG_XFRM=y` grew `struct sk_buff` from `168` to `176` B and crashed `skb_release_head_state`.
   - `CONFIG_IPV6=y` inserted `ndisc_ops` mid-`struct net_device` -> fixed cleanly by moving `#if IS_ENABLED(CONFIG_IPV6) const struct ndisc_ops *ndisc_ops; #endif` to the end of `struct net_device` in `include/linux/netdevice.h`.
   - `CONFIG_CFG80211_WEXT=y` shifted `struct wiphy` (`vendor_commands`) and bloated `struct wireless_dev`, causing a NULL deref inside `nl80211_send_wiphy` under `hostapd`. Keeping only `CONFIG_WIRELESS_EXT=y` matches stock.
   - `CONFIG_DEBUG_FS=y` (plus `ZSMALLOC_STAT` / `CMA_DEBUGFS`) added 8 B to `struct backing_dev_info`, shifting `request_queue->queuedata` (`0x2e8` -> `0x2f0`) and breaking stock `loop.ko` (`I/O error, dev loop0, sector 0`).
   - `CONFIG_LBDAF` widens `sector_t` from 32-bit to 64-bit; keep it off and instead format `<2 TB` partitions with `mke2fs -O ^huge_file`.
2. **Legacy SigmaStar SoC config traps:** Enabling unused stock platform drivers (`CONFIG_MS_RTC`, `MS_EMAC`, `MS_SW_I2C`, `MS_I2C`, `MS_WATCHDOG`) hung early probe during boot. Only enable peripherals wired on the TC002 board.
3. **GCC 12 + Linux 4.9 kbuild quirks:** Build with `HOSTCFLAGS="-fcommon" KCFLAGS="-Wno-error"`, fix `-march=armv5t` fallback in `arch/arm/Makefile`, and run `make Image` and `make modules` sequentially (combining both targets in one parallel `make` races `zImage`/symbol steps). Always `INSTALL_MOD_STRIP=1` to fit all modules in ~870 KB.
4. **AWTRIX loader & `adbd` behavioral contracts:**
   - `libawtrix-loader.so` expects `erasesize = 64 KiB` (`u32_BlkBytesCnt`) in `/proc/mtd`, matching stock flash layout (mainline `mtd_serflash.c` defaulted to 4 KiB `u16_SectorByteCnt`), plus active-low polarity from vendor DT `gpio-key,level` in `gpio_keys_polled.c`.
   - When `/dev/android_adb` is absent, stock `adbd` falls back to `0.0.0.0:5555`, causing `awtrix-tc002d` to refuse Wi-Fi startup (`adb: tcp-listening tcp 5555`). An interruptibly blocking stub `/dev/android_adb` satisfies `adbd` cleanly.
5. **External MCU ~60 s watchdog vs SoC WDT:** An external MCU on `ttyS1` cold-resets the board after ~60 s if a hung kernel doesn't pet it, wiping SDRAM (including `ramlog` at `0x23FE2000`). Keep `softboot.wdt <= 45 s` so the SoC's internal WDT resets cleanly while keeping `ramlog` intact.
6. **Android `ueventd` paths & minimal SSH environment:**
   - Block devices live at `/dev/block/zram0` and `/dev/block/sda3` (not `/dev/zram0`).
   - Changing `zram0/comp_algorithm` requires `echo 1 > /sys/block/zram0/reset` first.
   - Non-interactive Dropbear SSH sessions lack `/usr/local/bin` and `printf`; invoke `/usr/local/bin/busybox <applet>`.
7. **Modern `e2fsprogs` vs Linux `4.9`:** `e2fsprogs` 1.47 defaults (`orphan_file`, `metadata_csum`, `metadata_csum_seed`, `64bit`, `huge_file`) prevent mounting on Linux `4.9` without `CONFIG_LBDAF`; explicitly disable all five flags in `mke2fs`.
8. **Avoid live NOR JFFS2 writes from custom kernel:** Even with `erasesize = 65536`, `jffs2` logged `Erase at ... failed immediately: errno -22` (`serflash_erase()` alignment check against `mtd->erasesize`). Isolating `/data` on `sda3` (`ext4`) + RAM-buffering `usb-init.log` + mounting `/mnt/nor-data` read-only avoids all NOR flash wear and erase issues when USB-booted.

---

## 4. Operations & Recovery Quick Reference

- **Boot completely stock (zero USB rootfs/kernel):** Unplug the USB flash drive and power-cycle. Stock NOR `mtd0`..`mtd6` runs untouched with original `/data`.
- **Inspect stock NOR `/data` from custom kernel:** Read-only at `/mnt/nor-data`.
- **Force one-boot fallback to stock `#1624` (with USB plugged in):** `touch /mnt/usb1/softboot.fail && reboot`. Remove `/mnt/usb1/softboot.fail` to re-enable `softboot.auto`.
- **Read crash/panic logs after a WDT reset:** `/data/bin/tc002-ramlog-tool --dump` (or inspect `/mnt/usb1/softboot-init.log` / `/data/usb-init.log`).
- **Load extra kernel modules (custom kernel):** `/usr/local/bin/busybox modprobe <name>` (stripped modules installed at `/lib/modules/4.9.84/`).
