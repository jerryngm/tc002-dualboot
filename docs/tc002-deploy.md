# Ulanzi TC002 Deployment & Device Analysis Runbook

This runbook documents how to connect to an **AWTRIX NG** Ulanzi TC002 from macOS (including recovering from the macOS Apple Silicon USB ADB `0xe00002ed` stall), deploy the Rust weather server (`service-rs/`) and `Beautiful-Weather-AU.ax`, and install an AWTRIX-safe Dropbear SSH + `nshbox` environment from `Daniel-Nashed/tc002-tools` for reliable Wi-Fi access and diagnostics.

## Device & Runtime Profile

| Property | Value (observed on TC002 running AWTRIX NG 1.3.0) |
| --- | --- |
| SoC / Arch | SigmaStar SSD210 (`armv7l`, dual-core Cortex-A7) |
| Persistent flash (`/data`) | `mtd:data` (`jffs2`), `8192` KB total |
| Volatile RAM disk (`/tmp`) | `tmpfs`, `16504` KB total |
| Usable RAM (`MemTotal`) | `33168` KB (`~8–13` MB `MemAvailable` with AWTRIX NG + weather + Dropbear) |
| USB ADB identity | `Zkswe` (`VID 0x18d1`, `PID 0xd002`, serial `0123456789ABCDEF`) |
| Network ADB (`5555`) | **Disabled on boot by AWTRIX NG** (`wifi: adb: usb only, no tcp listener`) |
| LAN / mDNS | `awtrixng.local` (HTTP API on port `80`, weather service on port `8081`) |

> [!NOTE]
> Because AWTRIX NG disables TCP ADB (`5555`) at startup, `tc002-tools`'s default Wi-Fi `adb connect <IP>:5555` workflow does not work on AWTRIX NG clocks. Initial provisioning must go over USB ADB (or once Dropbear SSH is installed, all subsequent deploys and diagnostics run over Wi-Fi SSH/`scp -O`).

---

## macOS Apple Silicon USB ADB Recovery (`0xe00002ed`)

On macOS (observed on macOS 27.0.1 Apple Silicon; tracked upstream in `Blueforcer/awtrix-ng#155`), macOS enumerates the TC002 (`0x18d1:0xd002`) in `ioreg`, but `adb devices -l` stays empty and `ADB_TRACE=usb,transport` logs:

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

- **Always pass `-s 0123456789ABCDEF`** to `adb` (all TC002 units share the same USB serial; attach one at a time).
- **Never `adb push` directly into `/data/...`**: pushing straight to JFFS2 wedges USB. Always stage **one file at a time** into `/tmp/`, then `cp`, `chmod`, `rm`, and `sync`:
  ```sh
  adb -s 0123456789ABCDEF push local-file /tmp/stage-file
  adb -s 0123456789ABCDEF shell "cp /tmp/stage-file /data/target && chmod 755 /data/target && rm -f /tmp/stage-file && sync; echo RC=\$?"
  ```
- **Stock `adbd` exit codes are unreliable**: append `; echo RC=$?` to remote shell commands and verify `RC=0`.
- **Minimal stock BusyBox**: stock firmware lacks `df -h`, `grep`, `head`, `tr`, and `sleep` (use `df /data /tmp`, and filter output on macOS until `nshbox` is installed).
- **USB OTG sysfs nodes**: only read `/sys/bus/platform/devices/soc:usbotg/otg_role` — reading the sibling `usb_device`, `usb_host`, or `usb_null` nodes triggers side effects on read.

---

## On-Device Layout & AWTRIX Autostart

AWTRIX NG (`awtrix-tc002d`) natively supervises one executable at `/data/awtrix-ng/state/autostart`:
- Must be a **regular file** (not a symlink), owned by `root` (`0:0`), mode `700` (not writable by group/others).
- Must start with `#!/bin/sh` and keep the primary process in the foreground (`exec`), otherwise `awtrix-tc002d` restarts it with backoff and stops after 5 consecutive failures.
- Stdout/stderr are captured to `/tmp/awtrix-tc002d/daemon.log` as `autostart:` lines.

### Weather server layout (`/data/weather/`)

- `/data/weather/weather` (`chmod 755`): static ARMv7 musl Rust binary built from `service-rs/` (embeds Mozilla root CAs via `webpki-roots`; no `/etc/ssl` or `/etc/passwd` dependency).
- `/data/weather/localities-au.csv` (`chmod 644`): locality lookup table from [localities-au.csv](../service-rs/data/localities-au.csv).
- `/data/weather/settings.json`: persisted automatically when saving a postcode/station at `http://awtrixng.local:8081/`.

### AWTRIX-safe Dropbear SSH + `nshbox` (`tc002-tools` v0.9.1)

> [!WARNING]
> **Do not install or run `tc002-tools`'s `setup_etc.sh` on an AWTRIX NG clock.** `setup_etc.sh` bind-mounts `/data/etc` over all of `/etc`, shadowing AWTRIX NG's DHCP-managed `/etc/resolv.conf` (`BoundResolvConf`). `dropbearmulti` already includes a compiled-in synthetic `root` passwd fallback pointing to `/data/home` and `DEFAULT_ROOT_PATH=/data/bin:/usr/sbin:/usr/bin:/sbin:/bin`.

Download and verify the two static ARM32 binaries from `Daniel-Nashed/tc002-tools` `v0.9.1`:

- `dropbearmulti-0.9.1-arm32` (`461,260` bytes, SHA-256 `04967252a7606057a8fefc3619e8acb1b829f094ef26490a9d5891c5c5486baa`)
- `nshbox-0.9.1-arm32` (`660,704` bytes, SHA-256 `445f5c390f224e45e43521c53d9ee6d162d72dc921c8fe099e8709e84f7da0c5`)

On-device permissions and layout:
- `/data` stays `0771` (`etc-init.rc` runs `chmod 0771 /data` on every boot so `system`/`wifi`/`dhcp` UIDs can traverse `/data/misc/*`); Dropbear's `checkpubkeyperms()` checks `$HOME` (`/data/home`, `0755`), `/data/home/.ssh` (`0700`), and `/data/home/.ssh/authorized_keys` (`0600`), not `/data`.
- `/data/bin` (`0755`): `dropbearmulti` (`0755`) + symlinks (`dropbear`, `scp`, `dropbearkey`, `dbclient`, `dropbearconvert`), `nshbox` (`0755`) + `/data/bin/nshbox install -fq` applets, and `sshd.sh` (`0755`).
- `/data/home` (`0755`), `/data/home/.ssh` (`0700`), `/data/home/.ssh/authorized_keys` (`0600`), `/data/home/dropbear_ed25519_host_key` (`0600`, generated on first start).

#### `/data/bin/sshd.sh` (`chmod 755`)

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

#### `/data/awtrix-ng/state/autostart` (`chmod 700`)

```sh
#!/bin/sh
PATH="/data/bin:/usr/sbin:/usr/bin:/sbin:/bin"
export PATH
if [ -x /data/bin/sshd.sh ]; then
  /data/bin/sshd.sh
fi
export PORT=8081
export SETTINGS_PATH=/data/weather/settings.json
export CSV_PATH=/data/weather/localities-au.csv
exec /data/weather/weather
```

Apply and start immediately without rebooting:

```sh
adb -s 0123456789ABCDEF shell "/tmp/awtrix-release/bin/awtrix-tc002d ctl restart-autostart; echo RC=\$?"
```

---

## Ongoing Access, Updates & Diagnostics over Wi-Fi SSH

Once Dropbear is running, USB ADB is no longer needed for routine inspection or binary updates.

```sh
# Interactive shell or one-off command:
ssh -i ~/.ssh/mk20_dev_ed25519 root@awtrixng.local

# File transfer (Dropbear supports legacy SCP, not SFTP — always pass -O):
scp -O -i ~/.ssh/mk20_dev_ed25519 local-file root@awtrixng.local:/tmp/
```

Optional `~/.ssh/config` entry for `ssh tc002`:

```sshconfig
Host tc002
  HostName awtrixng.local
  User root
  IdentityFile ~/.ssh/mk20_dev_ed25519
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
# Supervisor, autostart, memory, flash, DNS, and logs over SSH:
ssh -i ~/.ssh/mk20_dev_ed25519 root@awtrixng.local '
  /tmp/awtrix-release/bin/awtrix-tc002d ctl status;
  echo "---DF---"; df /data /tmp;
  echo "---FREE---"; free;
  echo "---RESOLV---"; cat /etc/resolv.conf;
  echo "---DROPBEAR---"; cat /tmp/log/dropbear.log;
  echo "---DAEMON---"; tail -n 40 /tmp/awtrix-tc002d/daemon.log
'

# HTTP API & weather service checks from host:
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

## Rollback / Uninstall

To disable autostarted services (`weather` and `sshd.sh`) on the TC002 over SSH (or USB ADB):

```sh
rm -f /data/awtrix-ng/state/autostart
/tmp/awtrix-release/bin/awtrix-tc002d ctl restart-autostart
```

To also reclaim flash space after stopping autostart, remove `/data/weather`, `/data/bin`, and `/data/home`.

---

## RAM Unlock, Linux USB Rootfs Pivot & Visual Boot Indicator

### Active Configuration (`linux-usb-pivot`)

- **U-Boot `ENV` / `ENV1` (`mtd0` block 4)**:
  - Reclaims **+16 MB DRAM** for Linux (`mma_heap=mma_heap_name0,miu=0,sz=0x800000` instead of `sz=0x1800000` -> `MemTotal: 49,552 kB`).
  - Keeps fast stock NOR `bootcmd` (`~2.3 s` U-Boot handoff).
  - Sets `init=/bin/sh -- -c "(/bin/mount -t jffs2 mtd:data /data || /bin/mount -t jffs2 /dev/mtdblock6 /data); [ -x /data/bin/tc002-usb-init ] && exec /data/bin/tc002-usb-init; /bin/umount /data; exec /sbin/init"`.
  - Verified `/dev/mtd/mtd0` SHA-256: `f70fd9a85eb943ca8f38e0f3e7558c597f031a71a817106ff42ab6dd4d530b8f` (built by [build-tc002-env.py](../scripts/build-tc002-env.py) `--profile linux-usb-pivot`).
- **Early PID 1 USB Pivot ([tc002-usb-init.c](../scripts/tc002-usb-init.c) → `/data/bin/tc002-usb-init`)**:
  - Switches `soc:usbotg` to `usb_host` (`host_chose finished!`), polls up to `2.5 s` for USB device attachment (`1-1` / `sda2`) and up to `6.0 s` for `/sys/block/sda/sda2/dev` (`8:2`, works with direct SanDisk USB-C drive or USB 2.0 hub on the powered dock).
  - Mounts `sda2` SquashFS onto `/mnt/usb1`, verifies `/sbin/init`, `/etc/usb-booted`, `/etc/otg_role_usb_device`, and `/mnt/usbotg`, unmounts temporary early filesystems cleanly, runs `pivot_root . mnt/usbotg`, detaches NOR root, and `exec`s USB `/sbin/init`.
  - Falls back cleanly to NOR `/sbin/init` after `~2.5 s` if no USB drive is present. Early log is saved to `/data/usb-init.log`.
- **Visual Boot Indicator ([tc002-boot-indicator.sh](../scripts/tc002-boot-indicator.sh) → `/data/bin/boot-indicator.sh`)**:
  - Launched once per boot in the background by `/data/bin/sshd.sh` (`/tmp/boot-indicator.done` prevents repeats).
  - Waits for `awtrix-linux` HTTP API (`127.0.0.1:80/api/v1/device`), then checks `[ -f /etc/usb-booted ]`:
    - **USB rootfs**: sets **Indicator 3** ON in **cyan (`#00D0FF`)** and displays a **`USB`** cyan notification.
    - **NOR rootfs**: ensures **Indicator 3** is OFF and displays an amber (**`#FF9900`**) **`NOR`** notification.

### Reverting `mtd0` to RAM-Unlock-Only (`phase3a`) or Stock

Never reboot after writing `mtd0` unless readback SHA-256 matches `expected` byte-for-byte. Example revert to `phase3a-block4.bin` (`49,552 kB` RAM, standard `init=/sbin/init`):

```sh
scp -O -i ~/.ssh/mk20_dev_ed25519 \
  build/tc002-usb/phase3a-block4.bin build/tc002-usb/tc002-mtd-write-block \
  root@192.168.1.163:/tmp/

ssh -i ~/.ssh/mk20_dev_ed25519 root@192.168.1.163 '
  /tmp/tc002-mtd-write-block --mtd /dev/mtd/mtd0 --block-index 4 \
    --image /tmp/phase3a-block4.bin \
    --expect-old-sha256 f70fd9a85eb943ca8f38e0f3e7558c597f031a71a817106ff42ab6dd4d530b8f \
    --expect-new-sha256 6499896f448780ecd380c3c624001470c30d5dd235292ce4f5092975d67d6b3b \
    --write
'
```
