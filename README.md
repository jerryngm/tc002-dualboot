<div align="center">

<br>

<img src="docs/assets/tc002-led-marquee.svg" alt="Ulanzi TC002 52x16 LED display scrolling TC002 Dualboot - AWTRIX NG, Stock, Atomicstack" width="540">

# TC002 Dualboot

Dual-boot Linux from a USB drive on the **[Ulanzi TC002 Pixbar](https://www.ulanzi.com/products/tc002-pixbar-smart-pixel-clock-ii)** — run **AWTRIX NG** or **Atomicstack** from USB, or unplug the drive to boot the built-in Ulanzi OS.

<p>
  <a href="https://github.com/jerryngm/tc002-dualboot/releases"><img src="https://img.shields.io/github/v/release/jerryngm/tc002-dualboot?include_prereleases&label=release&style=flat-square&color=45d98a" height="20" alt="Latest Release"></a>
  <a href="https://github.com/jerryngm/tc002-dualboot/actions/workflows/tc002-dualboot-ci.yml"><img src="https://github.com/jerryngm/tc002-dualboot/actions/workflows/tc002-dualboot-ci.yml/badge.svg" height="20" alt="CI"></a>
  <a href="#getting-started"><img src="https://img.shields.io/badge/host-Windows%20%7C%20macOS%20%7C%20Linux-1f6feb?style=flat-square" height="20" alt="Host: Windows | macOS | Linux"></a>
  <a href="#what-you-need"><img src="https://img.shields.io/badge/device-Ulanzi%20TC002%20Pixbar-ff6130?style=flat-square" height="20" alt="Device: Ulanzi TC002 Pixbar"></a>
  <a href="#license"><img src="https://img.shields.io/badge/license-MIT%20%2F%20GPL--2.0-647084?style=flat-square" height="20" alt="License: MIT / GPL-2.0"></a>
</p>

<p>
  <a href="#why-usb-dual-boot">Why USB Dual-Boot</a> ·
  <a href="#how-it-works">How It Works</a> ·
  <a href="#desktop-setup-app">Desktop App</a> ·
  <a href="#boot-switcher">Boot Switcher</a> ·
  <a href="#getting-started">Getting Started</a> ·
  <a href="#documentation">Docs</a> ·
  <a href="#credits">Credits</a>
</p>

<br>

<img src="docs/assets/tc002-hero-banner.jpg" alt="Ulanzi U-Clock TC002 Pixbar on its clear charging dock with a passive USB-C hub and USB flash drive connected to the left-side USB-C port" width="100%">

</div>

<br>

## Why USB Dual-Boot?

The stock Ulanzi TC002 only leaves **8 MB of writable internal flash** and **~33 MB of free RAM**. Running custom firmware directly off internal flash replaces the stock software and puts constant write wear on the soldered flash chip.

`tc002-dualboot` installs over Wi-Fi without opening the clock or soldering, shifting your apps and daily writes onto a standard USB flash drive:

| | Stock Firmware | Internal Flash Mod | **tc002-dualboot** |
| :--- | :--- | :--- | :--- |
| **Clock Software** | Ulanzi OS only | One flashed runtime | **[AWTRIX NG](https://github.com/Blueforcer/awtrix-ng), [Atomicstack](https://github.com/atomicstack/tc002-customisation), or both + Stock** |
| **Space for Apps, Icons & Sounds** | 8 MB internal | 8 MB internal | **Remaining USB drive capacity** ¹ |
| **Usable Memory** | ~33 MB RAM | ~33 MB RAM | **~50 MB RAM + 16 MB compressed swap** |
| **Internal Flash Wear** | Normal writes | Constant writes | **Significantly reduced (app data & logs on USB)** |
| **Linux & SSH Customisation** | None | Manual setup | **SSH key setup + optional persistent `/` root** |
| **Update & Boot Safety** | Manual USB recovery | Risk of boot loop | **Trial boot, auto-rollback & hardware watchdog** |
| **Stock OS & Factory Restore** | — | Reflash required | **Unplug USB for stock OS · uninstall back to factory** |

> [!NOTE]
> **¹ Extra storage for AWTRIX NG:** USB mode mounts the rest of your flash drive at `/data`, giving plenty of room for side-by-side runtimes, custom scripts, and **AWTRIX NG apps, icons, animations, and sounds** *(using the extra space inside AWTRIX NG's built-in storage limits is pending an upstream AWTRIX NG update or custom mod).*

---

## How It Works

<p align="center">
  <img src="docs/assets/tc002-dualboot-modes.svg" alt="USB Drive Plugged In (USB Linux Mode) vs USB Drive Unplugged (Built-In Stock Mode)" width="100%">
</p>

- **What installation changes on the clock:** Setup does not overwrite the stock kernel, root filesystem, or Ulanzi UI partitions. It first saves and verifies a backup of your clock's internal partitions, then adds a small boot-argument hook in U-Boot's settings and a boot selector (`/data/tc002/stage1`).
- **With the USB drive plugged in:** The selector boots a custom Linux `4.9.84` kernel from USB with **AWTRIX NG** and/or **Atomicstack**, ~50 MB RAM, USB storage, and SSH (once you add an SSH key). You can switch between installed USB apps and Stock from `http://<clock-ip>:8088` without unplugging the drive, and optionally enable **persistent root (`/`)** if you want changes to the Linux root filesystem to survive reboots.
- **With the USB drive unplugged:** The selector hands off to the built-in Ulanzi OS, keeping your stock interface and the official Ulanzi mobile app working. Running **Uninstall** restores your backed-up boot settings and deletes `/data/tc002` to return the clock to factory state.
- **Recovery if something breaks:** Staged app updates run as a one-boot trial first and roll back automatically if they fail their health check. If a USB boot hangs, a 45-second hardware watchdog resets the board and falls back to the built-in stock OS after two failed attempts.

---

## Desktop Setup App

**TC002 Dual-boot Setup** (`tc002-dualboot-setup`) runs on **Windows, macOS, and Linux** and uses the same installer engine as the CLI.

<p align="center">
  <img src="docs/assets/tc002-setup-desktop.png" alt="TC002 Dual-boot Setup desktop app" width="96%">
</p>

- **First-time setup (`1 → 2 → 3`):** Connects to the clock over Wi-Fi, takes a verified backup, installs dual-boot, helps prepare the USB drive, and stages **AWTRIX NG**, **Atomicstack**, or **both**.
- **USB options:** Pre-fill Wi-Fi credentials, stage an SSH public key (or generate a drive-stored key), and choose between a **Clean** (resets on reboot) or **Persistent** Linux root filesystem.
- **Maintenance & recovery:** Verify backups, set or reset the `:8088` boot switcher password, install standalone `nshbox` CLI tools, or remove dual-boot using your clock's backup.

---

## Boot Switcher

Once dual-boot is installed, the clock hosts a built-in web UI at `http://<clock-ip>:8088` in both USB and stock modes.

<p align="center">
  <img src="docs/assets/tc002-boot-switcher.jpg" alt="TC002 Boot Switcher web UI showing current runtime, next boot target buttons, LED panel control, and live device status" width="640">
</p>

- **One-click boot switching:** Switch between **Stock**, **AWTRIX NG**, and **Atomicstack**, or restart the clock without unplugging the USB drive.
- **LED panel sleep *(experimental)*:** Turn the LED matrix off immediately with an optional auto-wake timer (in hours) or keep it off until re-enabled.
- **Live device status:** Inspect kernel version, uptime, free RAM, load average, SoC temperature (with throttling threshold), `TC002BOOT` free space, active boot mode, and softboot health.

---

## Getting Started

### What You Need

1. **Ulanzi U-Clock TC002 Pixbar** (Wi-Fi model) on its **original clear charging dock** connected to mains power and paired to your Wi-Fi network.
2. **USB flash drive (`8 GB` or larger)** plugged into the **left-side USB-C port** — either a direct USB-C drive, or a **passive (unpowered) USB-C hub** with a USB drive.

> [!TIP]
> **USB hub recommendation:** A **passive (unpowered) USB-C hub** (or a direct USB-C flash drive) is recommended so it runs off the docked clock with no extra power cable. Self-powered / PD USB hubs typically need temporary external power to initialize and operate properly.

### Option A — Desktop App

1. Download and open **TC002 Dual-boot Setup** for Windows, macOS, or Linux from **[GitHub Releases](https://github.com/jerryngm/tc002-dualboot/releases)** ([launch notes](docs/tc002-setup-desktop.md)).
2. Open **Install dual-boot**, enter your clock's IP address, and confirm (an automatic backup is saved first).
3. Write `tc002-usb-boot.img.xz` to your USB drive with Raspberry Pi Imager (*Use custom*), Balena Etcher, or Rufus, then open **Choose USB apps** to stage **AWTRIX NG** and/or **Atomicstack**.
4. Eject the USB drive, plug it into the docked TC002's side USB-C port, and power on. First boot formats the data partition and unpacks your apps automatically.

### Option B — Command Line (`tc002-tool`)

```sh
# 1. Back up the clock and install dual-boot over Wi-Fi (no USB drive plugged into clock)
tc002-tool install --host 192.168.1.50 --i-accept-uboot-erase-window

# 2. Flash tc002-usb-boot.img.xz to your USB drive, then stage apps & your SSH public key
tc002-tool setup --usb-volume /Volumes/TC002BOOT \
  --usb-apps awtrix,atomicstack \
  --usb-default awtrix \
  --ssh-key ~/.ssh/id_ed25519.pub

# 3. Eject the drive, plug it into the docked clock's side USB-C port, and power on
```

<details>
<summary><b>Additional CLI & build commands</b></summary>

<br>

```sh
# Check clock status or preview the bootargs change without writing flash
tc002-tool status --host 192.168.1.50
tc002-tool plan   --host 192.168.1.50

# Run the interactive USB setup prompts (apps, Wi-Fi, SSH key, clean/persistent rootfs)
tc002-tool setup --usb-volume /Volumes/TC002BOOT

# Restore factory boot settings and remove dual-boot using your unit's backup
tc002-tool uninstall --host 192.168.1.50 \
  --backup "/path/to/backups/<device_id>-<timestamp>/mtd0-BOOT0.bin" \
  --i-accept-uboot-erase-window

# Run unit tests (C device binaries + Go host tool)
make -C platform/tc002-dualboot all test
make -C platform/tc002-stage1   all test
make -C host/tc002-tool         docker-test
```

See the [CLI Reference](host/tc002-tool/README.md) and [CI workflow](.github/workflows/tc002-dualboot-ci.yml) for cross-build targets.

</details>

---

## Documentation

- **[TC002 Dual-boot Setup Desktop Guide](docs/tc002-setup-desktop.md)** — Downloads, OS launch instructions, maintenance, recovery, and experimental internal `res` builds.
- **[Dual-Boot Setup Guide](docs/tc002-brand-new-dualboot-guide.md)** — Full walkthrough, AWTRIX web updates, microphone MCU consent, persistent rootfs, and recovery.
- **[`tc002-tool` CLI Reference](host/tc002-tool/README.md)** — Subcommands, flags, per-OS backup paths, and build targets.
- **[Platform Design](docs/tc002-dualboot-platform-design.md)** & **[USB Provisioning Contract](docs/tc002-usb-provision-contract.md)** — Boot architecture, safety checks, and host-to-device staging schema.
- **[Custom Linux `4.9.84` Kernel](docs/tc002-custom-kernel-dualboot.md)** & **[Operations Runbook](docs/tc002-deploy.md)** — Kernel drivers, SSH usage, and macOS USB ADB troubleshooting.

---

## Credits

This repository does not redistribute proprietary Ulanzi firmware or third-party app binaries — optional runtimes are downloaded from their upstream GitHub releases on your computer and checked against SHA-256 digests:

- **[AWTRIX NG (`Blueforcer/awtrix-ng`)](https://github.com/Blueforcer/awtrix-ng)** — Custom TC002 firmware/runtime, web UI, app platform, and microphone MCU workflow by Steffen (Blueforcer) and contributors.
- **[Atomicstack (`atomicstack/tc002-customisation`)](https://github.com/atomicstack/tc002-customisation)** — TC002 hardware teardown, kernel/firmware documentation, and the Atomicstack runtime.
- **[TC002 Tools (`Daniel-Nashed/tc002-tools`)](https://github.com/Daniel-Nashed/tc002-tools)** — Standalone ARM32 `nshbox` and `dropbearmulti` builds for the TC002 by Daniel Nashed.
- **Linux `4.9.84`**, **BusyBox**, **Dropbear SSH**, **`e2fsprogs`**, **[`ulikunitz/xz`](https://github.com/ulikunitz/xz)**, **Zig**, **[Silkscreen](https://github.com/googlefonts/silkscreen)**, and **[IBM Plex](https://github.com/IBM/plex)** — full attribution in **[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)**.

---

## License

- **Host CLI & desktop app, boot selector, device flasher, and documentation:** [MIT License](LICENSE)
- **Linux kernel softboot module & kernel drivers (`scripts/tc002-softboot/`, `scripts/tc002-kernel/`):** [GPL-2.0](LICENSE-GPL-2.0.txt)

*Keep the clock on stable dock power during flash writes and store your per-unit backups privately. Modifying bootloader settings or flash partitions is done at your own risk.*
