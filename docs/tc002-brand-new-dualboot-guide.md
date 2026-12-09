# Ulanzi TC002 Brand-New Dual-Boot Setup Guide

Turn a **brand-new, sealed Ulanzi TC002** (SigmaStar SSD210 / `pioneer3`, Wi-Fi model) into a clean, reversible **2-mode dual-boot** device from Windows, macOS, or Linux **without opening the enclosure, soldering UART, or flashing `KERNEL`/`rootfs`/`res`**:

- **Mode B — Built-In Stock OS (USB unplugged, or fallback):** The U-Boot ENV hook runs `/data/tc002/stage1`, sees no USB boot target, and hands off to the built-in stock Ulanzi NOR OS (`mtd1`–`mtd5` untouched, stock UI & settings intact, `:8088` boot switcher available; `mma_heap` preserved by default unless `--unlock-ram` is enabled). Running `uninstall` restores your backed-up `mtd0` block 4 and removes `/data/tc002/` for a true 100% factory restore.
- **Mode A — USB OS (USB drive plugged into dock):** Soft-boots custom Linux `4.9.84` (`zImage` + appended DTB + `initramfs`), mounts a project-only `overlay.tar.gz` over strictly read-only NOR (`mtdblock2`, `/config`, `/res`), auto-provisions full-drive `TC002DATA` (`ext4`) on first boot seeded from read-only NOR `mtd:data`, unlocks +16 MB RAM (`~49 MB` `MemTotal`) + 16 MiB LZ4 `zram0` swap, and starts bundled Dropbear SSH (`:22`) + AWTRIX NG (when installed on `/data/awtrix-ng/release`).

*(Legacy developer prototype scripts such as `build-tc002-env-dev.py`, `tc002-usb-init.c`, and `tc002-dualboot-install-legacy.sh` are archived for reference only under [scripts/dev/](../scripts/dev/README.md).)*

---

## Easiest way to set up (TC002 Setup desktop app)

Use the **TC002 Setup** desktop app (`tc002-gui`) to guide a stock clock through **Install dual-boot**, **Prepare USB drive**, and **Choose USB apps** (AWTRIX NG, Atomicstack, or both side by side, plus optional Wi-Fi, SSH keys, and persistent rootfs), or to manage backups, `nshbox` command-line tools, boot switcher passwords, recovery, and the experimental internal `res` builder:

1. Open **TC002 Setup** using the package for your computer. [Desktop app guide & downloads](tc002-setup-desktop.md)
2. Select **Start setup** to connect to your clock over Wi-Fi ADB (`:5555`), take a verified backup, and install the dual-boot hook — or jump straight to **Choose USB apps** once your `TC002BOOT` USB drive is flashed and mounted.
3. Eject the drive cleanly, plug it into the dock-powered TC002, and power on to boot Mode A (USB OS).

Every step below can also be performed directly from the terminal using the single-binary `tc002-tool` CLI.

---

## Hardware & Host Prerequisites

1. **Ulanzi TC002 on original Charging Dock (`I008_ZJB_V2.0`):**
   - **Important:** Keep the clock on reliable mains/dock power whenever writing `mtd0` block 4.
   - A direct USB-C flash drive plugged into the TC002 side USB-C port or a **passive (unpowered)** USB-C hub is recommended so the drive is powered straight from the docked clock. Self-powered / PD USB hubs can require temporary external power to initialize and operate properly.
2. **USB Flash Drive (`>= 8 GB` recommended; tested: SanDisk Ultra USB 3.0 `0781:5595`):**
   - No manual Linux `fdisk`, raw SquashFS `dd`, or `mke2fs` steps are required — flash `tc002-usb-boot.img.xz` with Raspberry Pi Imager, Balena Etcher, Rufus, or `dd`.
3. **Host CLI — [`tc002-tool`](../host/tc002-tool/README.md) (Windows, macOS, Linux):**
   - Single static Go binary with **zero runtime prerequisites** (pure-Go ADB-over-TCP `:5555`; no Python, `bash`, `nc`, `shasum`, `zig`, Docker, or Android `platform-tools` install required for end users).

---

## Step 1 — Connect Your TC002 to Wi-Fi & Check Reachability

1. Power on the stock TC002 (**no USB drive attached**) and pair it to your home Wi-Fi using the official Ulanzi app.
2. Find the clock's LAN IP (`<TC002_IP>`) from your router or the app, and run a non-destructive status & dry-run plan check with `tc002-tool`:
   ```sh
   curl -s http://<TC002_IP>/getBase
   tc002-tool status --host <TC002_IP>
   tc002-tool plan --host <TC002_IP>
   ```

> [!IMPORTANT]
> **Stock Factory Wi-Fi ADB (`:5555`) vs. AWTRIX NG:**
> - **Stock factory firmware** exposes ADB over Wi-Fi on TCP port **`:5555`**, which `tc002-tool` connects to directly.
> - **Units already running AWTRIX NG** disable TCP `:5555` at boot (`wifi: adb: usb only, no tcp listener`). If `:5555` refuses or times out on an existing AWTRIX NG clock, connect the clock to your computer via **USB** (see [tc002-deploy.md](tc002-deploy.md) for USB ADB setup) or install/enable **Dropbear SSH** (`:22`) for Wi-Fi management. Once booted into Dual-Boot Mode A (USB OS), Dropbear SSH (`-D /data/etc/dropbear` on `:22`) is bundled and enabled automatically for Wi-Fi updates.

---

## Step 2 — Install the Dual-Boot Hook with `tc002-tool`

With **no USB drive plugged in** and the TC002 sitting on reliable dock/mains power, run:

```sh
tc002-tool install --host <TC002_IP> --i-accept-uboot-erase-window
```

*(Optional: pass `--unlock-ram` during `install` — or toggle anytime later with `tc002-tool ram-unlock --host <TC002_IP> --enable|--disable --i-accept-uboot-erase-window` — if you also want the +16 MB RAM unlock in Pure Factory Mode B. Mode A USB OS **always** unlocks +16 MB RAM automatically via `manifest.txt` without needing `--unlock-ram`.)*

What `tc002-tool install` executes safely:
1. **Pre-flight (`status`):** Confirms the unit is running stock NOR (`state == "factory"` or idempotent `"installed"`, `softboot == false`) and confirms mains/dock power.
2. **Verified Per-Unit Backup (`backup`):** Streams `mtd0`–`mtd5` via pure-Go ADB (`exec:` with automatic bounded 512 KiB `dd` + `sync:RECV` fallback so `/tmp` never OOMs or mangles CRLF), verifies exact byte lengths against `/proc/mtd`, and writes `SHA256SUMS.txt` into your OS user-data directory:
   - **Windows:** `%APPDATA%\tc002-tool\backups\<device_id>-<timestamp>\`
   - **macOS:** `~/Library/Application Support/tc002-tool/backups/<device_id>-<timestamp>/`
   - **Linux:** `~/.local/share/tc002-tool/backups/<device_id>-<timestamp>/`
   *(Keep unit backups private — they contain device-specific calibration and Wi-Fi credentials.)*
3. **Atomic `stage1` Install:** Stages static ARMv7 `tc002-dualboot` and `stage1` into `/tmp/` (never straight onto JFFS2 `/data`), verifies SHA-256 on-device, writes `/data/tc002/stage1.new`, runs `/data/tc002/stage1.new --probe` as a child process **before** `rename()` to `/data/tc002/stage1`, and `fsync`s `/data/tc002`.
4. **Structural Block-4 Patch (`mtd0`):** Patches U-Boot redundant ENV (`0x4E000`/`0x4F000`) structurally (`init=/sbin/init` -> `init=/bin/sh` in-place + split-placement `-- -c` hook at the very end of `bootargs`), preserving `mtd0[0x00000..0x4DFFF]` (`BOOT0` + `U-Boot`) byte-for-byte with in-process `mlock()` rollback on write failure (plus `restore-block4` recovery).
5. **Post-Reboot Verification:** Reboots into Pure Factory Mode B and confirms `tc002-tool status --host <TC002_IP>` reports `state: installed`.

### Full `tc002-tool` Command Summary

```sh
tc002-tool status         --host <TC002_IP> [--json]
tc002-tool plan           --host <TC002_IP> [--unlock-ram | --keep-ram] [--json]
tc002-tool backup         --host <TC002_IP> [--backup-dir <dir>]
tc002-tool install        --host <TC002_IP> [--unlock-ram] --i-accept-uboot-erase-window
tc002-tool upgrade-stage1 --host <TC002_IP>
tc002-tool ram-unlock     --host <TC002_IP> --enable|--disable --i-accept-uboot-erase-window
tc002-tool uninstall      --host <TC002_IP> --backup <path/to/mtd0-BOOT0.bin> --i-accept-uboot-erase-window
tc002-tool restore-block4 --host <TC002_IP> --backup <path/to/mtd0-BOOT0.bin> --i-accept-uboot-erase-window
tc002-tool ramlog-dump    --host <TC002_IP>
```

---

## Step 3 — Flash `tc002-usb-boot.img.xz` to Your USB Drive

1. Obtain `tc002-usb-boot.img.xz` from project releases (or build locally from source with [platform/usb-image/build-usb-image.sh](../platform/usb-image/build-usb-image.sh)).
2. Flash `tc002-usb-boot.img.xz` directly onto your USB drive (`>= 8 GB`) using **Raspberry Pi Imager** (*Choose OS -> Use custom*), **Balena Etcher**, **Rufus**, or `xzcat tc002-usb-boot.img.xz | sudo dd of=/dev/sdX bs=4M conv=fsync`.

### What Is Inside `tc002-usb-boot.img.xz` & What Happens on Boot #1

| Partition | Size | Format & Label | Contents / Provisioning |
| :--- | :--- | :--- | :--- |
| `p1` | `512 MiB` | `FAT32` (`TC002BOOT`) | Pre-populated `tc002boot/` tree: `manifest.txt` (`format=1`), `state.txt`, `loader/tc002-softboot-1624.ko` + `loader.compat`, and `payload/<name>/` (`zImage` with appended DTB, `initrd.cpio.gz`, and project-only `overlay.tar.gz`). Readable on Windows/macOS/Linux. |
| `p2` | Remaining drive capacity (up to 2 TiB) | `ext4` (`TC002DATA`) | **Auto-created on Boot #1** by payload `initramfs` (`0xDA` staging type -> 4.9.84-safe `ext4` format -> read-only NOR `mtd:data` Wi-Fi/settings seed -> `.tc002data-ready` -> `0x83` finalize). |

> [!WARNING]
> **Do not manually format the entire USB stick as a single full-disk FAT32 partition.**
> If a stick is manually formatted with FAT32 spanning 100% of the disk (leaving `< 256 MiB` unallocated tail space for `p2`), Boot #1 fails cleanly back to Factory Mode with `NO_DATA_PARTITION` (`CONFIG_BLK_DEV_LOOP` is intentionally disabled so stock `loop.ko` stays ABI-compatible). Always flash `tc002-usb-boot.img.xz` so `p1` is 512 MiB and `p2` claims the rest of the drive. GPT (`0xEE`) disks and unrecognized foreign `p2` partitions (`FOREIGN_P2_PRESENT`) are also refused cleanly without wiping user data.

### Optional: Adding SSH Keys & AWTRIX NG on USB

- **Wi-Fi & SSH keys (seeded automatically on Boot #1):** On first boot, `initramfs` mounts internal NOR `mtd:data` strictly read-only (`MS_RDONLY`) and copies `wpa_supplicant.conf`, `property/`, `setting.ini`, and any existing `authorized_keys` into `TC002DATA` (`/data/etc/dropbear/authorized_keys`). Bundled Dropbear runs on TCP **`:22`** (`-D /data/etc/dropbear`) and auto-generates host keys under `/data/etc/dropbear/` on first boot.
- **Installing AWTRIX NG onto USB `/data`:** On first boot (before AWTRIX NG is placed at `/data/awtrix-ng/release`), [tc002-usb-awtrix.sh](../platform/usb-image/overlay/usr/local/bin/tc002-usb-awtrix.sh) falls back cleanly to stock `/bin/zkgui` while Dropbear SSH (`:22`) is live. Once you extract an AWTRIX NG release into `/data/awtrix-ng/release` over `scp -O` / SSH (so `/data/awtrix-ng/release/bin/awtrix-tc002d` is executable) and reboot, USB OS launches self-contained AWTRIX NG with zero writes to internal NOR `mtd3`.

### Updating AWTRIX from its web UI (USB drive)

Off by default. Enable it with the setup command (needs the current USB boot image):

```sh
tc002-tool setup --usb-apps awtrix --awtrix-web-update on --experimental --usb-volume /Volumes/TC002BOOT
```

> [!WARNING]
> `.awup` files are unsigned and this project does not review them. With LAN login off, anyone on your network can install a release that runs as root.

1. Open AWTRIX System, then update. Upload an `.awup` or use the online update.
2. The clock reboots once. The new release boots as a trial and is kept when it is healthy. AWTRIX then shows the update as confirmed.
3. A release that fails its health check is rolled back to the previous one, and the web UI shows the update as failed.

- **Downgrades:** AWTRIX refuses them. Use `tc002-tool setup --awtrix-version vX.Y.Z` instead.
- **Settings:** kept. Rolling back from 1.3.0 to 1.2.3 drops only the 1.3.0-only script host pairing and the voice wake cutoff, and only if 1.2.3 saves its settings.
- **Safety:** the internal flash and the microphone MCU are never touched.
- **Turn off:** `--awtrix-web-update off`.

### Microphone: updating the clock's microphone chip (permanent)

AWTRIX needs an updated microphone chip (MCU) for microphone snapshot and streaming. Many clocks already have one. Setup reads the chip state from the drive. The clock writes it to `tc002boot/mcu.status` after each healthy AWTRIX boot from a current USB image. The setup preview then says one of:
- **already supported:** nothing to do;
- **can be updated:** a stock `V1.0.17` chip;
- **not possible:** the reason is shown.

> [!CAUTION]
> The update is **permanent**. The chip is shared by both boot modes, and its new firmware stays after you remove the USB drive, roll back the USB app or restore stock. There is no way back to the vendor firmware. Flashing is **not power-loss safe**. Whether the Ulanzi app still works with the updated chip has not been verified upstream.

To approve it for one clock:

```bash
tc002-tool setup --usb-volume /Volumes/TC002BOOT --toolbox neither --mcu-update --mcu-clock <clock-id>
```

`<clock-id>` is the id the preview shows (the clock's Wi-Fi MAC without colons). Guided setup asks twice and names the clock the second time.

What happens next:

1. On the next USB boot the clock stores the approval. Nothing is flashed yet.
2. AWTRIX gets the update only when it runs a **confirmed** setup, never a trial, and only on the named clock. Keep the clock **on its dock** with network access. AWTRIX fetches the vendor original, flashes the chip, and the clock restarts by itself.
3. After the next healthy boot, the preview reports the chip as already supported, and the approval is removed automatically.

### Root filesystem: clean or persistent

> [!NOTE]
> Persistent mode needs the current USB boot image (request schema `tc002-provision/6`). Verified on a clock on 2026-12-07: edits survive reboots, project files win, automatic and FAT safe boot, and FAT reset. Power-cut and full-disk behavior is not yet verified on hardware.

The USB OS root (`/`) is the stock read-only system plus a project layer, with a writable layer on top.
- **Clean (default):** the writable layer is RAM. Changes to `/` are lost at every reboot, as before.
- **Persistent:** the writable layer lives on TC002DATA, so changes to `/` survive reboots. The stock files underneath are never modified.

Choose in guided setup ("How should the USB system treat changes to its root filesystem?") or with `--rootfs keep|clean|persistent`. `keep` (the default) leaves the drive's current mode, which is Clean on a new drive:

```sh
tc002-tool setup --usb-volume /Volumes/TC002BOOT --toolbox neither --rootfs persistent
```

**What persists and where.**
- **Your changes to `/`:** an overlay layer in `/data/tc002/rootfs/upper`. Never edit it directly while the USB OS runs; overlayfs does not support that. Change files through `/`.
- **Project-owned files always win.** A path that the project layer provides (for example `/etc/init.rc`, `/bin/ssd_init.sh`) is restored every boot. Your copy is moved to `/data/tc002/rootfs/shadowed/<n>/`, with a `list` of what moved. The newest 3 sets are kept. This keeps a user edit from disabling SSH, the watchdog confirm or the app launcher.
- **Startup changes:** put executable scripts in `/data/etc/rc.local.d/`. They run in name order, in the background, after the project services. A failing script never fails the boot. They are skipped in safe mode. The log is `/tmp/log/rc.local.d.log`.
- **Still read-only:** `/config`, `/res` and `/mnt/nor-data`.
- **Switching back to Clean** keeps the persistent layer on disk, unused, until a reset.

**Where to read the result.** After a boot where a marker was used or the state line changed from the previous boot, `tc002boot/provision/result.txt` gets a line `rootfs=clean|persistent|safe rootfs_reason=<reason> rootfs_shadowed=<n>`. A setup request also adds `rootfs_mode=` to its result line. On the clock, the last line is in `/data/tc002/rootfs/status`. The reason words are defined in [the provisioning contract](tc002-usb-provision-contract.md#revision-6-2026-12-07-persistent-root-filesystem).

Use **Change USB apps** in TC002 Setup or run `tc002-tool setup` to stage packages on a mounted `TC002BOOT` drive. The clock applies them on its next USB boot. [CLI setup options](../host/tc002-tool/README.md#options)

---

## Step 4 — Daily 2-Mode Operation & Fail-Safe Recovery

1. **Mode A — USB OS:** Seat the TC002 on its powered charging dock with the `TC002BOOT` USB drive plugged in and power on:
   - Stock `#1624` runs `/data/tc002/stage1`, verifies `manifest.txt`, `loader.compat`, and SHA-256 digests, increments `tc002boot/state.txt` (`attempts=N`, `last=booting`), remounts `TC002BOOT` read-only, prepends `softboot=1 mtdparts=…ro panic=5`, arms a **45 s hardware WDT**, and soft-boots `zImage` + `initrd.cpio.gz`.
   - Payload `initramfs` provisions/mounts `TC002DATA` (`p2`) at `/data`, mounts `overlay.tar.gz` (`tmpfs`) over read-only NOR `mtdblock2` (with `/config`, `/res`, and `/mnt/nor-data` all read-only), enables 16 MiB LZ4 `zram0` swap, and starts Dropbear SSH (`:22`).
   - [tc002-softboot-confirm.sh](../platform/usb-image/overlay/usr/local/bin/tc002-softboot-confirm.sh) verifies `/data` (`ext4` + `.tc002data-ready`), Dropbear SSH, and AWTRIX NG `:80/api/v1/device` (when installed), disarms the hardware WDT (`L==0 && H==0` verified), and resets `tc002boot/state.txt` to `attempts=0`, `last=ok`.
2. **Mode B — Built-In Stock OS:** Power off, unplug the USB drive, and power on. `stage1` sees no `TC002BOOT` volume, unmounts `/data` (after starting the `:8088` switcher when configured), and `exec`s stock `/sbin/init` — booting the built-in stock Ulanzi OS with untouched `KERNEL`/`rootfs`/`res` partitions.
3. **Automatic Fail-Safe Fallback:** If a USB payload panics, hangs, fails `loader.compat` (`LOADER_INCOMPATIBLE`), or fails to confirm health within 45 s across `max_attempts` (default `2`), `stage1` marks `last=giveup` in `tc002boot/state.txt` and boots **Pure Factory Mode B** automatically (never mounting USB rootfs on the stock kernel or polluting factory NOR `/data`). From Factory Mode, inspect crash logs over Wi-Fi with:
   ```sh
   tc002-tool ramlog-dump --host <TC002_IP>
   ```
   *(You can also inspect `tc002boot/state.txt` and `tc002boot/logs/stage1.log` directly on the FAT32 `TC002BOOT` partition from any computer, or create `tc002boot/boot.once` for a single trial boot without incrementing `attempts`. If a USB app update failed and the clock fell back to stock (`last=giveup`), that one trial boots the last working version of the app and, once it is healthy, resets `attempts` to 0.)*

4. **Root filesystem recovery (persistent mode):**
   - **Automatic safe mode:** if a persistent boot never confirms healthy, the next boot uses the clean RAM layer for that boot (`rootfs=safe rootfs_reason=unconfirmed_boot`) and the layer is **held**: every following boot is safe too (`rootfs_reason=held`), so a broken change does not hang the clock again on its own. Your changes stay on disk. On the panel, AWTRIX shows `SAFE BOOT - ROOT CHANGES OFF` in red. Fix the files over SSH, then release the hold. A power cut during a persistent boot also holds the layer.
   - **Release the hold:** `tc002-tool rootfs resume --usb-volume <TC002BOOT root>` (writes `tc002boot/rootfs.resume`), a setup request with `--rootfs persistent`, a reset, or over SSH `rm /data/tc002/rootfs/held`. Setting `--rootfs clean` keeps the hold.
   - **From any PC, with only the FAT partition:** `tc002-tool rootfs reset --usb-volume <TC002BOOT root>` discards the persistent layer on the next USB boot (it is moved aside and deleted after a healthy boot). `tc002-tool rootfs safe-boot --usb-volume <TC002BOOT root>` boots once without it. These write marker files; you can create them by hand: `tc002boot/rootfs.reset`, `tc002boot/rootfs.safe`, `tc002boot/rootfs.resume` (any content). After `last=giveup`, also create `tc002boot/boot.once`; `safe-boot` writes it for you.
   - **One at a time:** if an app trial is also pending, the app rollback and safe mode both apply on the same boot, so the cause is ambiguous by design. Retry one change at a time.
   - **Result:** read the `rootfs=` line in `tc002boot/provision/result.txt`.
   - **From the boot switcher (USB boot, no PC tool):** sign in at `http://<clock-ip>:8088`. The **Root filesystem** section shows the mode, the last boot line, whether the layer is held, the most recent list of restored project files, the latest `result.txt` lines, `state.txt` and the microphone chip summary. Its buttons write the same FAT files as `tc002-tool` and restart the clock: switch to clean or persistent (a provisioning request, refused while another request is waiting), **Resume persistent root** (shown while held), **Safe boot once** (`rootfs.safe` and `boot.once`; persistent mode only, since clean mode already ignores saved changes), and **Discard root changes** (type `RESET`). Hover a button to see what it does. **Restart clock**, shown next to the boot buttons whenever you are signed in, restarts in the same boot mode and changes nothing else; after **Safe boot once**, use it to return to your saved changes. The switcher never writes TC002DATA. The section comes with the USB image. In stock mode the switcher runs from the Stage1 copy in NOR; after `upgrade-stage1` it shows the FAT results there, and the controls stay USB-only.

---

## Step 5 — Upgrading `stage1` or Uninstalling Back to 100% Factory

- **Zero-`mtd0`-Write `stage1` Upgrade:** Updating the NOR boot selector later never touches `mtd0` / U-Boot ENV:
  ```sh
  tc002-tool upgrade-stage1 --host <TC002_IP>
  ```
- **Full Factory Uninstall:** Boot into Pure Factory Mode B (unplug the USB drive and power-cycle), then restore your unit's original `mtd0-BOOT0.bin` backup and remove `/data/tc002/`:
  ```sh
  tc002-tool uninstall --host <TC002_IP> \
    --backup "/path/to/backups/<device_id>-<timestamp>/mtd0-BOOT0.bin" \
    --i-accept-uboot-erase-window
  ```
  `tc002-tool uninstall` verifies blocks `0..3` match your unit's `BOOT0`/`U-Boot` byte-for-byte, restores factory block 4, confirms the full 320 KiB `mtd0` SHA-256 matches your original backup, and deletes `/data/tc002/`.

---

## Reference Docs
- [tc002-setup-desktop.md](tc002-setup-desktop.md) — **TC002 Setup** desktop app guide, downloads, and local loopback session security.
- [host/tc002-tool/README.md](../host/tc002-tool/README.md) — `tc002-tool` CLI reference, backup paths, and build instructions.
- [tc002-usb-provision-contract.md](tc002-usb-provision-contract.md) — USB provisioning contract (`tc002-provision/6`: multi-app generations, Wi-Fi/SSH staging, web updates, MCU consent, persistent rootfs).
- [tc002-custom-kernel-dualboot.md](tc002-custom-kernel-dualboot.md) — Four-layer platform architecture, kernel patches, ABI guards, and verification details.
- [tc002-deploy.md](tc002-deploy.md) — Dropbear SSH, macOS Apple Silicon USB ADB recovery, AWTRIX `autostart`, and `tc002-tool` operations runbook.
