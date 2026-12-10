# `tc002-tool`

Single-binary, cross-platform Go host tool for the Ulanzi TC002 dual-boot platform (Windows, macOS, Linux) with a built-in ADB client. Offline password setup checks the local volume using OS storage utilities on Linux and macOS.

The `tc002-dualboot-setup` (**TC002 Dual-boot Setup**) desktop app (`cmd/tc002-gui`) shares the CLI's installer engine, USB setup orchestration, and verification code. Use it to check and install dual-boot, stage USB apps, set the switcher password, manage backups or internal `res` images, and add software to the clock (**Software on the clock**). [TC002 Dual-boot Setup desktop app](../../docs/tc002-setup-desktop.md)

## Architecture

- `internal/adb`: Pure-Go ADB-over-TCP (`:5555`) client negotiating `min(localMaxData, peerMaxData)` (including legacy 4 KiB `adbd`), probing `exec:` with automatic bounded 512 KiB `dd` + `sync:RECV` fallback, plus `shell:` (`; echo; echo RC=$?`) and `sync:` (`SEND`/`RECV`).
- `internal/backup`: OS-native user-data backup manager (`mtd0`–`mtd5` size verification against `/proc/mtd` + `SHA256SUMS.txt`).
- `internal/installer`: Headless engine for clock and USB operations. `internal/setupflow` coordinates USB setup for both frontends.
- `internal/lanscan`: Finds hosts with TCP 5555 open on this computer's private IPv4 networks (RFC 1918, at most the /24 around each interface address, 400 ms per dial, 64 at a time), so the engine can find a clock whose DHCP lease changed across a restart.
- `internal/assets`: Fail-closed `//go:embed` loader for static ARMv7 `tc002-dualboot` and `stage1` binaries verified against embedded SHA-256 digests. Development placeholders fail closed at runtime until real ARMv7 binaries are embedded via `make embed-assets` or CI.
- `cmd/tc002-tool`: Thin CLI frontend.

## Wi-Fi ADB (`:5555`) vs. AWTRIX NG

- **Stock factory firmware** exposes ADB over Wi-Fi on TCP port **`:5555`**.
- **AWTRIX NG** disables TCP `:5555` at boot. If `tc002-tool` cannot reach `:5555`, it emits a warning advising you either to **connect the clock to your computer via USB** or to **install/enable Dropbear SSH** on the clock for easier future Wi-Fi updates.

## Per-Unit Backup Locations

Backups are stored outside the repository in your OS user-data directory:

- **Windows:** `%APPDATA%\tc002-tool\backups\<device_id>-<timestamp>\`
- **macOS:** `~/Library/Application Support/tc002-tool/backups/<device_id>-<timestamp>/`
- **Linux:** `~/.local/share/tc002-tool/backups/<device_id>-<timestamp>/` (or `$XDG_DATA_HOME/tc002-tool/backups/...`)

Backups contain unit-specific calibration and Wi-Fi credentials — keep them private and never commit them to git.

## Usage

```sh
tc002-tool status --host 192.168.1.50 [--json]
tc002-tool plan --host 192.168.1.50 [--json] [--unlock-ram | --keep-ram]
tc002-tool backup --host 192.168.1.50 [--backup-dir DIR]
tc002-tool install --host 192.168.1.50 [--unlock-ram] [--switcher-volume /Volumes/TC002BOOT] [--backup-dir DIR] [--skip-reboot] [--i-accept-uboot-erase-window] [--yes]
tc002-tool switcher-password --volume /Volumes/TC002BOOT
tc002-tool upgrade-stage1 --host 192.168.1.50
tc002-tool ram-unlock --host 192.168.1.50 (--enable | --disable) [--i-accept-uboot-erase-window] [--yes]
tc002-tool uninstall --host 192.168.1.50 --backup /path/to/mtd0-BOOT0.bin [--i-accept-uboot-erase-window] [--yes]
tc002-tool restore-block4 --host 192.168.1.50 --backup /path/to/mtd0-BOOT0.bin [--i-accept-uboot-erase-window] [--yes]
tc002-tool ramlog-dump --host 192.168.1.50
tc002-tool setup [--dry-run] [--usb-apps awtrix,atomicstack|none] [--usb-default keep|stock|awtrix|atomicstack] [--atomicstack-timezone ZONE] [--atomicstack-ntp IPV4] [--awtrix-version vX.Y.Z] [--awtrix-web-update on|off [--experimental]] [--rootfs keep|clean|persistent] [--toolbox usb|neither] [--usb-volume /Volumes/TC002BOOT] [--wifi-ssid NAME [--wifi-password-file FILE | --wifi-open] [--wifi-replace]] [--ssh-key ~/.ssh/id_ed25519.pub | --ssh-generate-drive-key] [--debug-log FILE] [--json]
tc002-tool rootfs reset|safe-boot|resume --usb-volume /Volumes/TC002BOOT [--dry-run]
tc002-tool toolbox install|remove|status --host 192.168.1.50 [--yes] [--json]
tc002-tool internal build --out res-atomicstack.bin [--backup <backup-dir> | --stock-backup mtd3-res.bin | --host 192.168.1.50] [--runtime tc002-runtime-v0.3.8.tar.gz]
tc002-tool internal install --host 192.168.1.50 --build [--backup <backup-dir>] [--runtime tc002-runtime-v0.3.8.tar.gz] [--no-mount-check] --experimental [--yes]
tc002-tool internal install --host 192.168.1.50 --image res-atomicstack.bin --stock-backup mtd3-res.bin --experimental [--yes]
tc002-tool internal restore --host 192.168.1.50 --stock-backup mtd3-res.bin [--yes]
```

The device IP may also be given as a positional argument instead of `--host`.

## Options

| Command | Options |
|---|---|
| `status` | `--host`, `--json` |
| `plan` | `--host`, `--json`, `--unlock-ram` or `--keep-ram` (mutually exclusive; dry run, no flash writes) |
| `backup` | `--host`, `--backup-dir` (override the backup output directory) |
| `install` | `--host`, `--unlock-ram` (adds the factory-mode +16 MB RAM unlock; off by default), `--switcher-volume` (set an initial switcher password; prompts twice), `--backup-dir` (override the mtd0–mtd5 backup location), `--skip-reboot` (skip the final reboot and the `installed` state check), `--i-accept-uboot-erase-window`, `--yes`, `--no-scan` |
| `ram-unlock` | exactly one of `--enable` / `--disable`, plus `--host`, `--i-accept-uboot-erase-window`, `--yes`, `--no-scan` |
| `switcher-password` | `--volume` (TC002BOOT mount root) |
| `upgrade-stage1` | `--host`, `--no-scan` (no mtd0 writes) |
| `uninstall` | `--host`, `--backup` (required), `--i-accept-uboot-erase-window`, `--yes`, `--no-scan` |
| `restore-block4` | `--host`, `--backup` (required), `--i-accept-uboot-erase-window`, `--yes` |
| `ramlog-dump` | `--host` |
| `setup` | `--dry-run` previews the plan without writing. Without it, `--usb-volume` (mounted TC002BOOT root) is required: the tool verifies the volume and that the drive's USB image can apply staged packages (otherwise it asks you to write the current `tc002-usb-boot.img.xz`), downloads and verifies the packages, then writes them and finally `tc002boot/provision/request.txt`, all under `tc002boot/provision/`. It refuses while an earlier request is still pending, and refuses drives whose image predates request schema `tc002-provision/6` (older media are refused before any write; write the current USB boot image). USB apps: `--usb-apps` installs AWTRIX NG (latest stable), Atomicstack (pinned v0.3.8) or both (`awtrix,atomicstack`). The default `none` keeps the drive's apps. `--usb-default` picks the app the USB boot starts. It defaults to the installed app, or AWTRIX when both are installed, and otherwise `keep`. `stock` starts the Ulanzi UI. An app already on the drive can be the default without reinstalling it: the tool reads the apps the clock last reported in `tc002boot/usb.apps`. A default change alone is a valid stage. `--usb-app awtrix|atomicstack` is an alias that installs and starts that app; `--usb-app stock` changes nothing, and it cannot be combined with `--usb-apps`. With both apps installed, switch between them in the boot switcher at `http://<clock-ip>:8088`. AWTRIX version: `--awtrix-version vX.Y.Z` installs that AWTRIX release instead of the latest, older ones included. It needs AWTRIX in `--usb-apps`. The preview flags a release this project has not reviewed. Wi-Fi staging is still only for the reviewed v1.3.0. AWTRIX web update: `--awtrix-web-update on|off` lets the AWTRIX web UI install `.awup` releases on the drive (System, update). `on` needs `--experimental`; the default keeps the drive's choice. Warning: `.awup` files are unsigned and this project does not review them; with LAN login off, anyone on the network can install a release that runs as root. The internal flash and the MCU are never written, and a release that fails its health check is rolled back. See the [dual-boot guide](../../docs/tc002-brand-new-dualboot-guide.md#updating-awtrix-from-its-web-ui-usb-drive). USB root filesystem: `--rootfs keep|clean|persistent` (default `keep`, which changes nothing; a new drive is Clean). `clean` resets root filesystem changes every boot. `persistent` keeps changes to `/` in an overlay on TC002DATA, and project-owned files always win. A mode change alone is a valid stage, and guided setup asks the question. See the [dual-boot guide](../../docs/tc002-brand-new-dualboot-guide.md#root-filesystem-clean-or-persistent). The USB OS applies the mode on the next USB boot, and `tc002boot/provision/result.txt` reports `rootfs_mode=`. Atomicstack is checked on this computer: the tarball digest, then every runtime file against the release's `MANIFEST.sha256`. Its first settings use `--atomicstack-timezone` (an IANA name or POSIX rule; it defaults to this computer's zone, with none on Windows) and `--atomicstack-ntp` (IPv4, default `162.159.200.123`), and existing Atomicstack settings are kept. Eject the drive and boot the clock from USB; each new app is tried once and kept only if healthy. `setup` only writes the USB drive: `--toolbox stock|both` and `--internal-app atomicstack` are refused before anything runs. Use `tc002-tool toolbox install` and `tc002-tool internal install` for the clock's internal storage. AWTRIX microphone chip: the preview shows the chip state that the clock writes to `tc002boot/mcu.status` after a healthy AWTRIX boot (already supported, can be updated, or not possible with the reason). `--mcu-update --mcu-clock <id>` approves the **permanent** MCU update for that one clock, which must report a stock `V1.0.17` chip. AWTRIX on the drive (installed or being installed) is required. The `<id>` must match the drive's report, otherwise nothing is written. The clock stores the approval. AWTRIX flashes the chip only on a confirmed (never a trial) generation on that clock, and the approval is removed once the chip is verified. The update survives drive removal, rollback and stock restore, has no way back and is not power-loss safe. See the [dual-boot guide](../../docs/tc002-brand-new-dualboot-guide.md#microphone-updating-the-clocks-microphone-chip-permanent). Optional Wi-Fi (any USB app; with AWTRIX, only its reviewed release v1.3.0): `--wifi-ssid NAME` stages the clock's Wi-Fi for the selected apps so it joins on first boot. The password is never a flag: it is read without echo from the terminal, from the first line of `--wifi-password-file`, or from `TC002_WIFI_PASSWORD`; `--wifi-open` is required for an empty password. The tool derives the key on the host and writes only a credential record (mode 0600) to `pkg/<id>.wifi`; the clock deletes it after the first boot. An existing network on the clock is kept unless `--wifi-replace` is given (guided mode replaces). The record lets anyone join that network, so keep the drive private until the first boot. The debug log records only `wifi=set` or `wifi=none`. Optional SSH login (any app choice): `--ssh-key PATH` stages an OpenSSH public key that the USB system adds to root's Dropbear `authorized_keys` on the next USB boot; existing keys are kept. Accepted types are ed25519, ECDSA P-256/384/521 and RSA of 2048 bits or more. Key options such as `command=` are refused, and a comment that is not plain ASCII is dropped. `~/` is expanded. If PATH is a private key, the tool uses the `.pub` file next to it and never copies the private key. Guided setup lists the keys in `~/.ssh` and preselects the first (ed25519 first). With no key there, it suggests `ssh-keygen -t ed25519`. A key alone is a valid stage: `tc002-tool setup --usb-volume /Volumes/TC002BOOT --toolbox neither --ssh-key ~/.ssh/id_ed25519.pub` (`--toolbox` defaults to `usb`). The preview shows only the key type and SHA256 fingerprint. After staging, the tool prints the login command (`ssh -i ~/.ssh/id_ed25519 root@<clock-ip>`), and `tc002boot/provision/result.txt` reports `ssh=added` (or `present`) after the boot. The debug log records only the key type. `--ssh-generate-drive-key` (needs `--usb-volume`; also offered, never preselected, in guided setup) instead creates a clock-only ed25519 key and saves it with a README in `tc002boot/ssh/` when staging goes ahead, so any computer holding the drive can log in: anyone with the drive can log in as root. An existing key pair there is reused; half a pair is refused. Only the fingerprint is shown. |
| `toolbox` | `install`, `remove` or `status` (first argument), `--host`, `--yes` (skip the confirmation for install and remove), `--json`. Manages the nshbox command-line tools on the clock's internal `/data` from stock mode over ADB; the clock must not be running the USB system. `install` downloads the reviewed nshbox release, checks its SHA-256, uploads it to a temporary name in `/data/bin`, verifies it on the clock, then renames it to `/data/bin/nshbox` (an older nshbox file there is replaced; a link is refused). It never runs `nshbox install` or creates BusyBox links: run applets as `nshbox <applet>`. `remove` deletes `/data/bin/nshbox` only when it is that reviewed release; a link or another file is left alone. `status` changes nothing. |
| `rootfs` | `reset`, `safe-boot` or `resume` (first argument), `--usb-volume` (mounted TC002BOOT root, required), `--dry-run` (lists the files and writes nothing). Writes only control files under `tc002boot/` of the mounted drive: `reset` writes `rootfs.reset`; `safe-boot` writes `rootfs.safe` and `boot.once`; `resume` writes `rootfs.resume`, which releases the hold that a failed persistent boot left (see the guide). It checks the volume and refuses drives whose image predates `tc002-provision/6` before any write. The USB OS consumes the markers on its next USB boot and reports a `rootfs=` line in `tc002boot/provision/result.txt`. See the [dual-boot guide](../../docs/tc002-brand-new-dualboot-guide.md#root-filesystem-clean-or-persistent). |

Notes:

- Without `--yes`, `install` asks for a power confirmation and then for the mtd0 block-4 erase window (type `yes` each time). `--yes` is non-interactive and must be combined with `--i-accept-uboot-erase-window`.
- `install` refuses to run in softboot, or when the device state is anything other than `factory` or `installed` (for example `foreign-env` or `unknown`).
- `--unlock-ram` only affects Pure Factory Mode B. The USB OS (Mode A) always gets the +16 MB through `manifest.txt`.
- `install` sets up only the dual-boot hook and `stage1`. USB apps (AWTRIX NG, Atomicstack) are installed with `setup`, which stages them on the USB drive; the USB OS unpacks them into `TC002DATA` on the next USB boot. Without an app, the USB OS falls back to the stock `/bin/zkgui`.
- `internal` (experimental) replaces the clock's internal res partition (mtd3) from stock mode over ADB. It installs Atomicstack, so the clock starts it without the drive, or restores this clock's stock res backup. The tool builds the Atomicstack image itself, in memory and with no Docker: `internal build` writes it to `--out`, and `internal install --build` builds and then writes it. The input is this clock's stock res from `--backup <dir>` (its `mtd3-res.bin` must match `SHA256SUMS.txt`) or `--stock-backup <file>` (not verifiable). Without either, the tool asks the clock for its device ID and uses the newest backup of that clock in the backup folder whose res verifies and is stock. The Atomicstack runtime is the pinned v0.3.8 tarball, downloaded and checked against its reviewed SHA-256; `--runtime` uses a local copy instead, which must have that digest. The build follows `platform/tc002-res/build-res-image.sh`; `platform/tc002-res/check-res-parity.sh <mtd3-res.bin> <runtime.tar.gz>` compares the two (Docker). Before writing a built image, `install --build` pushes it to `/tmp` and has the clock's kernel loop-mount it read-only. If free memory, loop devices or a loop-capable `mount` are missing, the check is skipped with a note. `--no-mount-check` skips it. Never share a built image, because it contains your unit's own UI. Both image and backup are checked structurally: SquashFS, `lib/libzkgui.so`, and `EasyUI.cfg`. The structural checks cannot prove the backup is your factory image. Stopping the stock UI also turns the clock's Wi-Fi off, so after staging the image the tool starts one detached `tc002-dualboot write-res --detach` on the clock and lets the link go. On the clock it stops the UI's watchdog first (otherwise its recovery deletes `/data`), then the UI, writes 64 KiB blocks with readback, logs a result line to `/data/tc002-res-write.log` and always restarts the clock. The tool waits for the clock to come back (up to 10 minutes), reads that log, and checks a fresh SHA-256 of the whole partition (`tc002-dualboot res-digest`). A refused or rolled-back write leaves res unchanged. If a write fails part-way, run `internal restore` before anything else. Once the write has started, Ctrl-C only stops the tool from waiting; the clock finishes and restarts on its own. `--no-reboot` is no longer accepted. The boot switcher and the USB apps are unaffected; "Boot stock" starts whatever internal res holds.
- ADB timeouts and reboot wait times are fixed defaults and have no CLI flags.
- A new address after a restart: the clock, Atomicstack and the USB system run their own DHCP clients, so the clock may come back at another IP. While `install` and `internal install`/`restore` wait for it, the tool polls the old address; after 20 s it also scans the private local networks for TCP 5555 (`internal/lanscan`, at most every 15 s) and continues only where the clock reports the `device_id` it had before the restart (read from `/sys/class/net/wlan0/address` and the other `tc002-dualboot` sources, else from `status --json`). A device with another ID is never used. The new address is printed (`Use --host <new> from now on`). `--no-scan` waits at `--host` only. `ram-unlock`, `uninstall` and `upgrade-stage1` accept `--no-scan` but do not restart the clock themselves.

## Switcher password

Mount the prepared TC002BOOT FAT partition on the computer and pass its mount root (for example `/Volumes/TC002BOOT`, `/media/<user>/TC002BOOT` or `E:\`). Linux uses `findmnt` to confirm the mount and label. Eject the drive before returning it to the clock.

During installation, `--switcher-volume` enrolls an unclaimed image after flash confirmation and before the flash write. If enrollment succeeds and flashing subsequently fails, retry the installation without `--switcher-volume`. The drive retains its password and rejects a second enrollment attempt. On an unclaimed drive, omitting this option leaves enrollment available in the browser. Use `switcher-password` with physical access to enroll or replace an existing password. Both commands read the new password twice with terminal echo disabled and store a fresh salted verifier. Missing or damaged credential records require recovery.

## Building & Testing

```sh
# Run unit tests in the Go container pinned in the Makefile
make docker-test

# Embed real Phase 1 & Phase 2 static ARMv7 binaries before release builds
make embed-assets DUALBOOT_BIN=../../platform/tc002-dualboot/build/tc002-dualboot \
                  STAGE1_BIN=../../platform/tc002-stage1/tc002-stage1

# Build the CLI and desktop packages for all six targets
make docker-cross
```

Use `make cross` with Go and Python 3 installed to build without Docker. The desktop packages and their checksum manifest are documented in the [TC002 Setup desktop app guide](../../docs/tc002-setup-desktop.md#get-and-open-the-app).
