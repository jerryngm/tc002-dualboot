# Ulanzi TC002 Brand-New Dual-Boot Setup Guide

Turn a **brand-new, sealed Ulanzi TC002** (SigmaStar SSD210 / `pioneer3`, Wi-Fi model) into a clean dual-boot device **without opening the enclosure, soldering UART, or flashing `KERNEL`/`rootfs`/`res`**:

- **USB unplugged -> Pure Factory Ulanzi Firmware** (untouched `mtd1`..`mtd7`, no AWTRIX files, no boot indicator, plus +16 MB RAM unlocked in U-Boot ENV).
- **USB drive plugged into dock -> Custom Linux `4.9.84` + Self-Contained AWTRIX NG 1.3.0** (`13.7 GB` `ext4` `/data`, 16 MiB LZ4 zram swap, IPv6, USB serial/net/audio modules, Dropbear SSH, and read-only `/mnt/nor-data`).

---

## Hardware & Host Prerequisites

1. **Ulanzi TC002 on original Charging Dock (`I008_ZJB_V2.0`):**
   - **Important:** The USB drive **must be powered by the dock** (either a USB-C flash drive plugged straight into the TC002 USB-C port while sitting on the dock, or a **passive** USB 2.0 hub). Externally powering an active USB hub/PD hub causes a hang at the Ulanzi logo because the dock wires 5V straight to the Type-C `VBUS` rail and the SoC lacks a Type-C CC/PD controller.
2. **USB Flash Drive (tested: SanDisk Ultra USB 3.0 `0781:5595`, >= 8 GB):**
   - Formatted with 3 MBR partitions (`sda1` FAT32 boot, `sda2` 64 MB raw SquashFS rootfs, `sda3` `ext4` data).
3. **Host tools (macOS / Linux):** `adb` (Android Platform Tools), `python3`, `zig` (only if compiling static ARMv7 helpers from source), and Docker (for `build-tc002-usb-phase1.sh` / custom kernel builds).

---

## Step 1 — Connect Your Brand-New TC002 to Wi-Fi

1. Power on the stock TC002 (no USB drive attached) and pair it to your home Wi-Fi using the official Ulanzi app.
2. Find the clock's LAN IP (`<TC002_IP>`) from your router or the app, and confirm its HTTP info & Wi-Fi ADB port (`5555`) are reachable:
   ```sh
   curl -s http://<TC002_IP>/getBase
   adb connect <TC002_IP>:5555
   adb -s <TC002_IP>:5555 shell "cat /proc/version; echo RC=\$?"
   ```
   > [!TIP]
   > On macOS, if `adb connect <TC002_IP>:5555` says `No route to host` even though `ping` succeeds, run `adb kill-server && adb connect <TC002_IP>:5555`.

---

## Step 2 — Run the Automated Dual-Boot Installer (`mtd0` ENV + 55 KB Hook)

With **no USB drive plugged in**, run:

```sh
./scripts/tc002-dualboot-install.sh <TC002_IP>
```

What [tc002-dualboot-install.sh](../scripts/tc002-dualboot-install.sh) does automatically and safely:
1. Confirms the clock is booted from stock internal NOR (refuses if `softboot=1` or `/etc/usb-booted` is present, regardless of stock kernel build number).
2. Backs up your clock's exact factory `mtd0`..`mtd5` + `/proc/cmdline`, `/proc/mtd`, `/etc/init.rc` to a timestamped `backups/tc002-factory-<timestamp>/` directory with `SHA256SUMS.txt`.
3. Builds a unit-specific U-Boot ENV block (`mtd0` block 4, preserving your device's exact `BOOT0` + `U-Boot` binary `[0x00000..0x4DFFF]`) via [build-tc002-env.py](../scripts/build-tc002-env.py) (`--profile linux-usb-pivot`).
4. Runs `tc002-mtd-write-block --verify-only`, writes **only** `mtd0` block 4 (`--write`), and re-verifies full 320 KiB `mtd0` SHA-256 over `adb pull`.
5. Installs **one** 55 KB static binary on NOR: `/data/bin/tc002-usb-init` (staged via `/tmp/`, never pushed directly onto JFFS2 `/data`).
6. Reboots and verifies **Mode 1 (USB unplugged)**: factory Ulanzi firmware boots cleanly (`http://<TC002_IP>/getBase`), `/proc/meminfo` shows +16 MB RAM unlocked (`~49 MB` `MemTotal`), and `/data/usb-init.log` shows `fallback NOR`.

---

## Step 3 — Prepare the 3-Partition Dual-Boot USB Drive

Partition the USB flash drive with MBR (`fdisk` / `parted` on Linux):

| Partition | Size | Format | Role |
| :--- | :--- | :--- | :--- |
| `sda1` | `~250 MB` | `FAT32` | Softboot payload (`Image.next`, `tc002-softboot.ko`, `softboot.cmdline`, `softboot.auto`, plus stock fallback `uImage`) |
| `sda2` | `64 MB` | Raw `SquashFS` | Custom USB rootfs (`build/tc002-usb/rootfs-usb.sqsh`, built by [build-tc002-usb-phase1.sh](../scripts/build-tc002-usb-phase1.sh)) |
| `sda3` | Remainder | `ext4` (`tc002-data`) | Isolated USB `/data` + self-contained AWTRIX NG 1.3.0 release (`/data/awtrix-ng/release`) |

1. **Write `sda2` (USB RootFS):**
   ```sh
   ./scripts/build-tc002-usb-phase1.sh
   sudo dd if=build/tc002-usb/rootfs-usb.sqsh of=/dev/sdX2 bs=1M conv=fsync
   ```
   *(You can also deliver future rootfs updates over Wi-Fi without unplugging the drive by copying `rootfs-usb.sqsh` + `.sha256` to `/mnt/usb1/rootfs-usb.sqsh.pending{,.sha256}` and rebooting.)*
2. **Format `sda3` as Linux 4.9-compatible `ext4` (disable Linux 5.x/64-bit defaults):**
   ```sh
   sudo mke2fs -t ext4 -F -L tc002-data \
     -O ^huge_file,^orphan_file,^metadata_csum,^metadata_csum_seed,^64bit \
     /dev/sdX3
   ```
   - Linux 4.9 without `CONFIG_LBDAF` rejects `huge_file`, and `e2fsprogs >= 1.47` enables `orphan_file`/`metadata_csum` by default — disabling all five flags keeps block-layer ABI compatibility with stock kernel modules.
3. **Populate `sda1`:**
   - Copy `Image.custom` -> `Image.next`, `tc002-softboot.ko`, `softboot.cmdline`, and `uImage` onto `sda1`.
   - Create `softboot.auto` (`echo auto > softboot.auto`).
4. **Populate `sda3`:**
   - Clone baseline `/data` skeleton (`diy`, `local`, `misc`, `property`, `setting.ini`, `bin/dropbearmulti`, `bin/sshd.sh`, `bin/tc002-ramlog-tool`, `home/.ssh/authorized_keys`, `awtrix-ng/state/autostart`).
   - Extract the self-contained AWTRIX NG 1.3.0 release into `sda3:/awtrix-ng/release` (on the clock this is `/data/awtrix-ng/release`). Note that `service zkswe` in the USB rootfs runs `/usr/local/bin/tc002-usb-awtrix.sh` directly from `/data/awtrix-ng/release`, so **internal NOR `mtd3` never needs to be touched**.

---

## Step 4 — Daily Dual-Boot Operation & Fail-Safe Recovery

1. **USB OS Mode:** Place the TC002 on its charging dock and plug in the USB flash drive. On power-on:
   - Stock `#1624` launches `/data/bin/tc002-usb-init`, creates `/mnt/usb1/softboot.fail`, arms a **45 s hardware WDT**, and soft-boots `Image.next` (custom `Linux 4.9.84 #17` with `softboot=1`).
   - `/etc/usb-data-premount` mounts `sda3` (`ext4`) onto `/data` before `pivot_root` and detaches NOR `mtd:data` with zero NOR writes; `ssd_init.sh` mounts `mtd:data` **read-only** at `/mnt/nor-data`, activates 16 MiB LZ4 swap on `/dev/block/zram0`, and starts `/usr/local/bin/tc002-softboot-confirm.sh` (which disarms WDT once Dropbear SSH is up and clears `softboot.fail` once AWTRIX NG `:80/api/v1/device` responds).
2. **Stock Factory NOR Mode:** Power off, unplug the USB flash drive, and power on. After ~2.5 s U-Boot/USB check, `tc002-usb-init` falls back to pure factory Ulanzi firmware on `mtd2`/`mtd3`/`mtd6`.
3. **Fail-Safe Stock `#1624` Recovery (with USB plugged in):** If a custom kernel fails to confirm health within 45 s (or if you manually run `touch /mnt/usb1/softboot.fail && reboot`), the next boot automatically stays on stock `#1624` (`MS_MOVE` `mtd:data` -> `/data`) with SSH/ADB still accessible. Inspect crash logs with `/data/bin/tc002-ramlog-tool --dump`.

---

## Step 5 — Full Revert to 100% Out-of-Box Factory

1. Ensure you are booted from internal NOR on the stock kernel (unplug USB, or set `softboot.fail`).
2. Extract block 4 (`0x40000..0x4FFFF`) from your backup `mtd0-BOOT0.bin` and flash it back with `tc002-mtd-write-block --verify-only` followed by `--write` (confirming full `mtd0` SHA-256 matches your original `SHA256SUMS.txt`).
3. Remove `/data/bin/tc002-usb-init` and `/data/usb-init.log` (or hold the physical reset button for 5 s to wipe `/data/*`), then reboot.

---

## Reference Docs
- [tc002-custom-kernel-dualboot.md](tc002-custom-kernel-dualboot.md) — Architecture, kernel patches, ABI lessons learned, and live verification details.
- [tc002-deploy.md](tc002-deploy.md) — ADB/Dropbear SSH/weather deployment runbook.
