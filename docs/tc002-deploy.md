# Ulanzi TC002 Deployment & Device Analysis Runbook

This runbook documents how to connect to a Ulanzi TC002 across **Dual-Boot Mode A (USB OS)**, **Pure Factory Mode B**, and **internal-NOR AWTRIX NG** setups, recover from the macOS Apple Silicon USB ADB `0xe00002ed` stall, deploy the Rust weather server (`service-rs/`) and [Beautiful-Weather-AU.ax](../scripts/Beautiful-Weather-AU.ax), and manage dual-boot / RAM unlock / recovery with [`tc002-tool`](../host/tc002-tool/README.md).

## Device & Runtime Profile

| Property | Internal-NOR AWTRIX NG | Dual-Boot Mode A (USB OS) |
| --- | --- | --- |
| SoC / Arch | SigmaStar SSD210 (`armv7l`, dual Cortex-A7) | SigmaStar SSD210 (`armv7l`, dual Cortex-A7, custom `4.9.84`) |
| Persistent `/data` | NOR `mtd:data` (`jffs2`, `8192` KB) | USB `p2` `TC002DATA` (`ext4`, full remaining USB drive capacity; NOR `mtd:data` RO at `/mnt/nor-data`) |
| Rootfs (`/`) | Stock NOR `mtdblock2` | Project-only `overlay.tar.gz` (`tmpfs`) over RO NOR `mtdblock2` (`/config`, `/res` RO) |
| Usable RAM (`MemTotal`) | `33,168` KB (or `~49,552` KB if `ram-unlock` enabled) | `~49,552` KB (always unlocked via `manifest.txt`) + `16` MiB LZ4 `zram0` swap |
| Network ADB (`:5555`) | **Disabled on boot by AWTRIX NG** | **Disabled** (`/dev/android_adb` stub keeps `adbd` idle) |
| Wi-Fi SSH (`:22`) | Optional manual Dropbear install (`/data/bin/sshd.sh`) | **Bundled out of the box** (`/usr/local/sbin/dropbear -D /data/etc/dropbear` on `:22`) |
| LAN / HTTP | `awtrixng.local` (`:80` AWTRIX, `:8081` weather) | `awtrixng.local` (`:80` AWTRIX when installed, `:8081` weather) |

> [!IMPORTANT]
> **Wi-Fi ADB (`:5555`) vs. AWTRIX NG & USB OS:**
> - **Stock factory firmware (Mode B)** exposes Wi-Fi ADB on TCP **`:5555`**, which [`tc002-tool`](../host/tc002-tool/README.md) uses directly over LAN.
> - **AWTRIX NG** disables TCP `:5555` at boot (`wifi: adb: usb only, no tcp listener`). If you run `tc002-tool` against a clock currently booted into AWTRIX NG, `:5555` will refuse connection — either **unplug the USB stick to boot Pure Factory Mode B**, **connect the clock via USB** for initial provisioning, or use **Dropbear SSH on `:22`** (`-D /data/etc/dropbear` bundled in Mode A USB OS, or `/data/bin/sshd.sh` on internal-NOR AWTRIX NG) for Wi-Fi deployments and updates.

---

## macOS Apple Silicon USB ADB Recovery (`0xe00002ed`)

On macOS Apple Silicon (tracked upstream in `Blueforcer/awtrix-ng#155`), macOS enumerates the TC002 (`VID 0x18d1`, `PID 0xd002`, serial `0123456789ABCDEF`) in `ioreg`, but `adb devices -l` stays empty and `ADB_TRACE=usb,transport` logs:

```text
usb_osx.cpp:593 usb_write failed with status: e00002ed
```

(`kIOReturnNotResponding` / `LIBUSB_ERROR_IO`). Switching ports or power-cycling alone does not always clear the stalled USB pipe on the host.

### Recovery procedure

1. **Close conflicting USB clients** (quit `AWTRIX NG TC002 Installer.app` and close any Chrome WebUSB tab holding `Zkswe`).
2. **Stop `adb`** so nothing holds the USB interface:
   ```sh
   adb kill-server
   ```
3. **Reset the USB device and verify `CNXN` via [tc002-usb-reset.c](../scripts/tc002-usb-reset.c)** (requires Homebrew `libusb`):
   ```sh
   clang -O2 -I"$(brew --prefix libusb)/include/libusb-1.0" \
     scripts/tc002-usb-reset.c \
     -L"$(brew --prefix libusb)/lib" -Wl,-rpath,"$(brew --prefix libusb)/lib" -lusb-1.0 \
     -o /tmp/tc002-usb-reset
   /tmp/tc002-usb-reset
   ```
   This calls `libusb_reset_device()`, re-opens `0x18d1:0xd002`, runs `libusb_clear_halt()` on endpoints `0x01` (OUT) and `0x82` (IN), and confirms an ADB `CNXN` handshake (`Phase 2 SUCCEEDED!`).
4. **Start `adb` and verify**:
   ```sh
   adb start-server
   adb devices -l
   adb -s 0123456789ABCDEF shell "echo OK; echo RC=\$?"
   ```

---

## TC002 ADB & Filesystem Traps

- **Always pass `-s 0123456789ABCDEF`** to USB `adb` (all TC002 units share the same USB serial; attach one at a time).
- **Never `adb push` directly into JFFS2 `/data/...`**: pushing straight onto NOR JFFS2 wedges USB. Always stage into `/tmp/` first, verify checksum/size, then copy and `sync` (`tc002-tool` enforces `/tmp/` staging + SHA-256 verification automatically):
  ```sh
  adb -s 0123456789ABCDEF push local-file /tmp/stage-file
  adb -s 0123456789ABCDEF shell "cp /tmp/stage-file /data/target && chmod 755 /data/target && rm -f /tmp/stage-file && sync; echo RC=\$?"
  ```
- **Stock `adbd` exit codes & legacy `maxdata`**: append `; echo RC=$?` when running manual `adb shell` commands (`tc002-tool`'s pure-Go ADB client handles `; echo; echo RC=$?`, 4 KiB legacy `maxdata`, and `exec:` -> bounded 512 KiB `dd` + `sync:RECV` fallback automatically).
- **USB OTG sysfs nodes**: only read `/sys/bus/platform/devices/soc:usbotg/otg_role` — reading the sibling `usb_device`, `usb_host`, or `usb_null` nodes triggers side effects on read.

---

## SSH Access: Dual-Boot Mode A (Bundled) vs. Internal-NOR AWTRIX NG

### Option A — Dual-Boot Mode A (`tc002-usb-boot.img.xz`, Recommended)

Mode A (`overlay.tar.gz` + [rc.patch.awk](../platform/usb-image/overlay/usr/local/share/tc002/rc.patch.awk)) bundles Dropbear SSH out of the box — **no manual `dropbearmulti` download is required**:
- Runs `/usr/local/sbin/dropbear -R -r /data/etc/dropbear/dropbear_ed25519_host_key -r /data/etc/dropbear/dropbear_ecdsa_host_key -D /data/etc/dropbear -P /tmp/dropbear.pid -p 22`.
- Authorized public keys live at **`/data/etc/dropbear/authorized_keys`** (`chmod 0600`; automatically seeded on Boot #1 from read-only NOR `mtd:data` if `/etc/dropbear/authorized_keys` or `/.ssh/authorized_keys` existed, or migrated from `/data/home/.ssh/authorized_keys`).
- Bundled BusyBox applets live at `/usr/local/bin/busybox` (with `nandwrite` intentionally omitted for NOR safety).

### Option B — Internal-NOR AWTRIX NG (`tc002-tools` v0.9.1 Dropbear + `nshbox`)

If you run AWTRIX NG directly on internal NOR without USB dual-boot:

> [!WARNING]
> **Do not install or run `tc002-tools`'s `setup_etc.sh` on an AWTRIX NG clock.** `setup_etc.sh` bind-mounts `/data/etc` over all of `/etc`, shadowing AWTRIX NG's DHCP-managed `/etc/resolv.conf` (`BoundResolvConf`). `dropbearmulti` already includes a compiled-in synthetic `root` passwd fallback pointing to `/data/home` and `DEFAULT_ROOT_PATH=/data/bin:/usr/sbin:/usr/bin:/sbin:/bin`.

Download and verify the two static ARM32 binaries from `Daniel-Nashed/tc002-tools` `v0.9.1`:
- `dropbearmulti-0.9.1-arm32` (`461,260` bytes, SHA-256 `04967252a7606057a8fefc3619e8acb1b829f094ef26490a9d5891c5c5486baa`)
- `nshbox-0.9.1-arm32` (`660,704` bytes, SHA-256 `445f5c390f224e45e43521c53d9ee6d162d72dc921c8fe099e8709e84f7da0c5`)

Install into `/data/bin` (`0755`) with keys in `/data/home/.ssh/authorized_keys` (`0600`, `/data/home/.ssh` `0700`, `/data/home` `0755`; `/data` stays `0771`), and launch via `/data/bin/sshd.sh` (`chmod 755`):

```sh
#!/bin/sh
set -e
PATH="/data/bin:/usr/sbin:/usr/bin:/sbin:/bin"
export PATH

BIN_DIR="/data/bin"
HOST_KEY="/data/home/dropbear_ed25519_host_key"
PID_FILE="/tmp/dropbear.pid"
LOG_DIR="/tmp/log"
LOG_FILE="${LOG_DIR}/dropbear.log"

if [ -x "${BIN_DIR}/dropbearmulti" ]; then
  for name in dropbear scp dropbearkey dbclient dropbearconvert; do
    [ -x "${BIN_DIR}/${name}" ] || ln -sf dropbearmulti "${BIN_DIR}/${name}"
  done
fi

if [ -x "${BIN_DIR}/nshbox" ]; then
  "${BIN_DIR}/nshbox" install -fq || true
fi

if [ -s "$PID_FILE" ] && kill -0 "$(cat "$PID_FILE")" 2>/dev/null; then
  exit 0
fi

[ -d /data/home ] && chmod 755 /data/home
[ -d /data/home/.ssh ] && chmod 700 /data/home/.ssh
[ -f /data/home/.ssh/authorized_keys ] && chmod 600 /data/home/.ssh/authorized_keys

if [ ! -f "$HOST_KEY" ]; then
  "${BIN_DIR}/dropbearkey" -t ed25519 -f "$HOST_KEY" >/dev/null
  chmod 600 "$HOST_KEY"
fi

mkdir -p "$LOG_DIR"
"${BIN_DIR}/dropbear" -E -s -p 22 -r "$HOST_KEY" -P "$PID_FILE" </dev/null >>"$LOG_FILE" 2>&1
```

---

## On-Device Weather Layout & AWTRIX Autostart

AWTRIX NG (`awtrix-tc002d`) natively supervises one executable at `/data/awtrix-ng/state/autostart`:
- Must be a **regular file** (not a symlink), owned by `root` (`0:0`), mode `700` (not writable by group/others).
- Must start with `#!/bin/sh` and keep the primary process in the foreground (`exec`), otherwise `awtrix-tc002d` restarts it with backoff and stops after 5 consecutive failures.
- Stdout/stderr are captured to `/tmp/awtrix-tc002d/daemon.log` as `autostart:` lines.

### Weather server layout (`/data/weather/`)

- `/data/weather/weather` (`chmod 755`): static ARMv7 musl Rust binary built from `service-rs/` (embeds Mozilla root CAs via `webpki-roots`; no `/etc/ssl` or `/etc/passwd` dependency).
- `/data/weather/localities-au.csv` (`chmod 644`): locality lookup table from [localities-au.csv](../service-rs/data/localities-au.csv).
- `/data/weather/settings.json`: persisted automatically when saving a postcode/station at `http://awtrixng.local:8081/`.

#### `/data/awtrix-ng/state/autostart` (`chmod 700`)

```sh
#!/bin/sh
PATH="/usr/local/bin:/usr/local/sbin:/data/bin:/usr/sbin:/usr/bin:/sbin:/bin"
export PATH
if [ ! -f /etc/usb-booted ] && [ -x /data/bin/sshd.sh ]; then
  /data/bin/sshd.sh
fi
export PORT=8081
export SETTINGS_PATH=/data/weather/settings.json
export CSV_PATH=/data/weather/localities-au.csv
exec /data/weather/weather
```

*(Optional: [tc002-boot-indicator.sh](../scripts/tc002-boot-indicator.sh) can also be invoked in the background to show a one-time cyan `USB` / amber `NOR` boot indicator once `:80/api/v1/device` comes up.)*

---

## Ongoing Access, Updates & Diagnostics over Wi-Fi SSH

Once Dropbear is running on `:22`, USB ADB is no longer needed for routine inspection or binary updates:

```sh
# Interactive shell or one-off command:
ssh -i ~/.ssh/mk20_dev_ed25519 root@awtrixng.local

# File transfer (Dropbear supports legacy SCP, not SFTP — always pass -O):
scp -O -i ~/.ssh/mk20_dev_ed25519 local-file root@awtrixng.local:/tmp/
```

### Updating the cross-compiled `weather` binary over Wi-Fi

```sh
scp -O -i ~/.ssh/mk20_dev_ed25519 \
  service-rs/target/armv7-unknown-linux-musleabihf/release/weather \
  root@awtrixng.local:/tmp/weather.new

ssh -i ~/.ssh/mk20_dev_ed25519 root@awtrixng.local '
  chmod 755 /tmp/weather.new &&
  mv /tmp/weather.new /data/weather/weather &&
  sync &&
  /tmp/awtrix-release/bin/awtrix-tc002d ctl restart-autostart
'
```

### Device analysis & health checks

```sh
ssh -i ~/.ssh/mk20_dev_ed25519 root@awtrixng.local '
  /tmp/awtrix-release/bin/awtrix-tc002d ctl status;
  echo "---DF---"; df /data /tmp;
  echo "---FREE---"; free;
  echo "---SWAPS---"; cat /proc/swaps 2>/dev/null || true;
  echo "---DAEMON---"; tail -n 40 /tmp/awtrix-tc002d/daemon.log
'

curl -sf http://awtrixng.local:8081/health
curl -sf http://awtrixng.local:8081/weather
curl -sf http://awtrixng.local/api/v1/apps
curl -sf http://awtrixng.local/api/v1/logs
```

---

## Uploading `Beautiful-Weather-AU.ax` to the Physical TC002

[Beautiful-Weather-AU.ax](../scripts/Beautiful-Weather-AU.ax) defaults its `host` setting to `http://weather:8081` for Docker Compose DNS. Rewrite it in transit to `http://127.0.0.1:8081` when uploading directly to the clock:

```sh
sed 's|http://weather:8081|http://127.0.0.1:8081|g' scripts/Beautiful-Weather-AU.ax | \
  curl -sX PUT "http://awtrixng.local/api/v1/apps/script/Beautiful-Weather-AU" \
    -H 'Content-Type: text/plain' --data-binary @-
```

Verify `"error": null` in the upload response, then pin and inspect the 52 × 16 framebuffer:

```sh
curl -sX PUT "http://awtrixng.local/api/v1/apps/active" \
  -H 'Content-Type: application/json' -d '{"name":"Beautiful-Weather-AU","fast":true}'
curl -s "http://awtrixng.local/api/v1/display/screen"
```

---

## Dual-Boot Management, Factory RAM Unlock & Recovery (`tc002-tool`)

All U-Boot ENV operations, `stage1` updates, optional factory RAM unlocking, crash-log dumps, and factory restoration are handled by the cross-platform Go CLI [`tc002-tool`](../host/tc002-tool/README.md) (see [tc002-brand-new-dualboot-guide.md](tc002-brand-new-dualboot-guide.md) for full end-to-end setup).

*(Obsolete `phase3a`/`phase3b`/`phase4-*`/`linux-usb-pivot` ENV profiles and legacy scripts have been retired to [scripts/dev/](../scripts/dev/README.md); invoking [tc002-dualboot-install.sh](../scripts/tc002-dualboot-install.sh) prints a deprecation notice and exits `1`.)*

### Summary of Platform Architecture

- **Clean 2-Mode Dual-Boot:**
  - **Mode A (USB OS):** Flash 1-partition 512 MiB FAT32 (`TC002BOOT`) `tc002-usb-boot.img.xz` (built via [build-usb-image.sh](../platform/usb-image/build-usb-image.sh)). Boot #1 `initramfs` unpacks `overlay.tar.gz` over read-only NOR `mtdblock2`/`/config`/`/res` and auto-provisions `p2` (`0xDA` -> `0x83`, `TC002DATA` `ext4` + read-only NOR Wi-Fi/config seeding; manual full-disk FAT32 sticks fail cleanly with `NO_DATA_PARTITION`). Always unlocks +16 MB RAM via `manifest.txt`.
  - **Mode B (Pure Factory):** Unplug the USB stick (or exceed `max_attempts` -> `last=giveup`) to boot pure factory NOR firmware with factory RAM unlock **OFF by default**.
- **Planned `tc002-tool` Roadmap Feature:** Interactive USB payload selector/downloader during USB setup (prompting users whether to download & install the latest AWTRIX NG or future OS payloads onto the USB drive).

### Common `tc002-tool` Operations (Run Against Pure Factory Mode B on `:5555`)

```sh
# 1. Inspect live status & preview structural bootargs diff (zero flash writes)
tc002-tool status --host <TC002_IP>
tc002-tool plan   --host <TC002_IP> [--unlock-ram | --keep-ram]

# 2. Take a standalone verified mtd0..mtd5 backup to OS user-data directory
tc002-tool backup --host <TC002_IP>

# 3. Install dual-boot (factory RAM unlock OFF by default; add --unlock-ram to enable)
tc002-tool install --host <TC002_IP> --i-accept-uboot-erase-window

# 4. Upgrade /data/tc002/stage1 atomically (--probe before rename, zero mtd0 writes)
tc002-tool upgrade-stage1 --host <TC002_IP>

# 5. Toggle optional +16 MB RAM unlock in Factory Mode independently
tc002-tool ram-unlock --host <TC002_IP> --enable  --i-accept-uboot-erase-window
tc002-tool ram-unlock --host <TC002_IP> --disable --i-accept-uboot-erase-window

# 6. Dump persistent custom-kernel crash ramlog after a WDT fallback
tc002-tool ramlog-dump --host <TC002_IP>

# 7. H1 block-4 recovery or full factory uninstall using your unit's mtd0 backup
tc002-tool restore-block4 --host <TC002_IP> --backup <path/to/mtd0-BOOT0.bin> --i-accept-uboot-erase-window
tc002-tool uninstall      --host <TC002_IP> --backup <path/to/mtd0-BOOT0.bin> --i-accept-uboot-erase-window
```
