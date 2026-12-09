# USB provisioning contract `tc002-provision/6`

This contract connects the host stager in `host/tc002-tool` with the USB OS in `platform/usb-image`. The host writes only to the TC002BOOT FAT32 partition. The USB initramfs applies the request on ext4 TC002DATA. Stage1's boot path and the stock hook are unchanged; the boot switcher web page gains the USB app choice.

## Revision 6 (2026-12-07): persistent root filesystem

Revision 6 lets a user keep changes to `/` on the USB OS. Clean stays the default. Where this section conflicts with the sections below it, this section wins. The device script is covered by `platform/usb-image/tests/test-rootfs.sh`; verified on hardware (power-cut and full-ext4 behavior remain open).

**Capability marker.** `etc/tc002-provision` lists `/2` to `/6`. The host writes `/6` and requires that line. The device still applies `/2` to `/5` requests.

**Request key (`/6`).** As `/5`, plus `rootfs=keep|clean|persistent` (default `keep`; refused in `/2` to `/5`). A request that changes only this key is processed (`status=staged`); with `keep` and nothing else it is `noop`.
- **`clean` or `persistent`:** `tc002-provision` writes the word to `/data/tc002/rootfs/mode` (directory `0700`, tmp + sync + rename). It changes nothing else. `tc002-rootfs` acts on the mode later in the same boot.
- **`keep`:** the mode file is not touched.
- **Persistent to clean:** an existing `upper/` stays on disk, unused, until a reset.

**Result tokens.** Lines of a request that carried `rootfs=clean|persistent` end with `rootfs_mode=clean|persistent|failed` (after `mcu=` when both apply). The new reason is `rootfs_failed`, used only when the mode write failed on a request that installs no app and had no other failure.

**ext4 layout** (`/data/tc002/rootfs/`, `0700`; the code owns the details in `platform/usb-image/initramfs/tc002-rootfs`):

```
mode                 persistent|clean   (absent = clean)
upper/  work/        overlay upper layer and workdir (persistent mode only)
pending              present from the boot that used upper/ until a confirmed healthy boot
held                 "unconfirmed_boot": written when pending is found; every boot is safe (reason held) until it is cleared
status               last boot line: rootfs=... rootfs_reason=... rootfs_shadowed=<n>
shadowed/<n>/        root/<path> user entries moved off project paths, and list ("moved /p" or "opaque /p")
trash/               a reset or retired layer awaiting deletion
/data/etc/rc.local.d/   user startup scripts
```

**FAT markers.** `tc002boot/rootfs.reset`, `tc002boot/rootfs.safe` and `tc002boot/rootfs.resume` (any content, any PC). `tc002-rootfs` consumes them (reads, then deletes) at boot. The initramfs mounts p1 read-write in a dedicated mount right before the overlay mount, then unmounts it. Note on mount ordering: shadowing needs the final project layer, and the result needs the shadow count. The step runs only with `softboot=1`.

**Boot algorithm (`tc002-rootfs boot`).** It prints `<upperdir> <workdir>` for the overlay mount and never fails the boot. Any problem selects the tmpfs upper (`/mnt/rw/upper`, `/mnt/rw/work`) for that boot.
1. Read the markers. Read `mode` (anything but `persistent` or `clean` means clean with `rootfs_reason=bad_mode`) and the previous `status`.
2. **Reset marker:** delete the marker first. If it cannot be removed, do not reset (`reset_failed`), so a stuck marker never discards every later layer. Then move `upper/` and `work/` into `trash/` (one rename each) and delete `pending`. If a rename fails, keep `pending`, re-create the marker so the reset is retried, and use `reset_failed`.
3. **Safe marker:** delete the marker. **Resume marker:** delete the marker, then, only if it is gone, `held` and a stale `pending` (left by a held boot that never confirmed); it counts as a used marker for the result line.
4. **Choose**, in this order, for `mode=persistent`:
   1. `reset_failed`: safe;
   2. safe marker: safe, `safe_marker`;
   3. `held` exists: safe, `held`;
   4. `pending` exists: safe, `unconfirmed_boot` (the previous persistent boot never confirmed), and write `held` (tmp + rename; a failed write is logged and the boot is still safe);
   5. `.tc002data-ready` missing or `upper/` and `work/` cannot be prepared and written: safe, `data_unusable`;
   6. shadowing fails, or the project layer has more entries than the cap: safe, `shadow_failed`;
   7. writing `pending` fails: safe, `pending_failed`;
   8. otherwise persistent, `ok`.

   A confirmed safe boot deletes `pending` but never `held`, so a broken layer is not mounted again on its own. The hold is cleared by `rootfs.resume`, by a successful reset, by a request that sets `rootfs=persistent` (`tc002-provision`), or by deleting the file over SSH. Clean mode and `rootfs=clean` leave it, and `demote` never creates it.

   Clean mode uses tmpfs and removes a stale `pending`. Safe mode keeps the changes on disk and only skips them for that boot.
5. **Project files always win.** For every path in the project layer `/mnt/ovl` that also exists in `upper/`: a file, symlink, whiteout or other non-directory entry is moved to `shadowed/<n>/root/<path>`; an upper directory over a project directory keeps its content and only has its opaque flag cleared (`/bin/tc002-ovl-opaque`). Each is recorded in `shadowed/<n>/list`. Only the newest 3 sets are kept; older ones move to `trash/`. At most 20000 project entries are examined, and the watchdog is petted during the walk. A user edit to `/etc/init.rc` or `/bin/ssd_init.sh` therefore never hides a project fix.
6. Write `status` (tmp + rename).
7. **Overlay fallback (`tc002-rootfs demote <reason>`).** p1 stays mounted until the overlay is up. If the selected persistent layer is missing (`layer_missing`) or its overlay mount fails (`overlay_mount_failed`), init mounts the tmpfs upper, and `demote` records `rootfs=safe` with that reason, deletes `pending` and reports it.

**Result line (`result.txt`).** `rootfs=clean|persistent|safe rootfs_reason=<ok|safe_marker|held|unconfirmed_boot|data_unusable|shadow_failed|pending_failed|reset_failed|bad_mode|layer_missing|overlay_mount_failed> rootfs_shadowed=<n>`. Boot appends it when a marker was used or when the whole line differs from the previous `status` line, so a repeating state costs one line rather than one per boot. With no previous `status`, a `rootfs=clean rootfs_reason=ok rootfs_shadowed=0` line is not appended. A plain clean install writes nothing. The file keeps its last 20 lines.

**Confirm.** After the watchdog disarm succeeds, `tc002-softboot-confirm.sh` deletes `pending` (not `held`) and starts a background delete of `trash/`.

**Panel notice.** When AWTRIX is the running app, confirm starts `/usr/local/bin/tc002-rootfs-notice` in the background. It reads `status` and, for `rootfs=safe` (any reason) or `rootfs=persistent rootfs_reason=ok` with `rootfs_shadowed=N>0`, waits up to 60 x 2 s for `/api/v1/device` and then sends `POST /api/v1/apps/pushed/tc002rootfs` with `X-HTTP-Method-Override: PUT` and a JSON body: `SAFE BOOT - ROOT CHANGES OFF` (red) or `ROOTFS: N FILES RESTORED` (amber). Clean mode shows nothing. It never fails the boot; `result.txt` and `status` remain the record.

**User startup hook.** `rc.patch.awk` adds a step to `ssd_init.sh` that runs the executable regular files in `/data/etc/rc.local.d/` in name order, one after another in a background subshell, logged to `/tmp/log/rc.local.d.log`. A failing or hanging script never fails the boot. It is skipped when the last status line starts with `rootfs=safe `.

**Recovery.** One unconfirmed persistent boot puts the next boot and every later one in safe mode until the hold is cleared, which fits Stage1's two attempts. After `last=giveup`, create `rootfs.safe` and `boot.once`. If an app trial is also pending, the app rollback and the safe mode both apply on the same boot, so the cause is ambiguous by design; retry one at a time. `tc002-tool rootfs reset|safe-boot|resume` writes these markers.

**Boot switcher writer.** Signed in on a USB boot, the `:8088` switcher (`platform/tc002-stage1/web.c`, the copy in the USB image) offers the same changes and writes only FAT files: `rootfs.resume`; `rootfs.safe` with an empty `boot.once` (persistent mode only; refused with 409 in clean mode); `rootfs.reset` after the user types `RESET`; or a `provision/request.txt` of `schema=tc002-provision/6`, a fresh 16-hex `id`, `apps=`, `default_app=keep`, `toolbox=keep`, `rootfs=clean|persistent`. A **Restart clock** action (any boot mode) only logs `restart` to `switcher.log` and restarts. It refuses the request while `provision/request.txt` exists, logs `rootfs <action>` to `switcher.log` first, and then restarts the clock. It reads `/data/tc002/rootfs/{mode,status,held,shadowed/<n>/list}` and FAT `provision/result.txt`, `state.txt` and `mcu.status` for display only, escaped, and never writes TC002DATA. `/api/status` does not include any of it.

## Revision 5 (2026-12-07): AWTRIX microphone MCU update with per-clock consent

Revision 5 lets a user approve the AWTRIX microphone MCU update for one clock. AWTRIX flashes the MCU by itself whenever `<root>/share/mcu/manifest.json` exists. The change persists in every boot mode, has no rollback, and is not power-loss safe. So `share/mcu` stays withheld in every generation, as before. The launcher lays it over the generation only for a valid consent. Where this section conflicts with the sections below it, this section wins.

**Capability marker.** `etc/tc002-provision` lists `/2`, `/3`, `/4` and `/5`. The host writes `/5` and requires that line. The device still applies `/2`, `/3` and `/4` requests.

**Chip report (`tc002boot/mcu.status`).** After a healthy AWTRIX boot, the device writes this file from `awtrix-tc002d ctl status`. It runs after commit, inside the daemon's mount namespace (`tc002-mcu-report.sh`). It holds facts only, one `key=value` per line, `schema=1` first:
- `read=ok|failed`;
- `uid` = the `wlan0` MAC as 12 lowercase hex digits;
- `version` (vendor text, e.g. `V1.0.17`), `installed`, `build_tag`, `features`, `attempts` (empty when the chip has no AWTRIX identity);
- `pcm`, `stream`, `awaiting` as `0|1`;
- `firmware` (the daemon's status token);
- `consent=none|approved|published|done`.

The device writes it only when `boot-active` is `app=awtrix`.

**Eligibility (host).**
- **Capable:** `installed >= 13`, or both `pcm` and `stream`. Nothing is staged.
- **Eligible:** no AWTRIX identity, `version=V1.0.17`, and a `uid` is present.
- **Anything else:** blocked or unknown, with the reason shown.

**Request keys (`/5`).** As `/4`, plus `awtrix_mcu=keep|approve` (default `keep`; refused in `/2`–`/4`). With `approve`, these are required: `awtrix_mcu_file=pkg/<16-64 hex>.mcu`, `awtrix_mcu_sha256`, `awtrix_mcu_size` (100–512). With `keep`, they must be absent. A request that changes only this key is processed (`status=staged`).

**Consent record** (`pkg/<id>.mcu`, exactly these six lines in this order, LF):
```
schema=1
uid=<12 lowercase hex>
vendor=V1.0.17
target=13
manifest_sha256=<64 hex>
extension_sha256=<64 hex>
```
The host writes it only for an eligible chip, and only when the user named that chip's `uid` (`--mcu-clock`, or the guided confirmation). The digests are the reviewed `share/mcu` payload, byte-identical in AWTRIX v1.2.3 and v1.3.0: `manifest.json` `fd3630ce…ae6be` and `extension.bin` `f49bea97…288ac`.

**Device step (request).** The device verifies the record's size and digest and checks every line. It then copies the record to `/data/tc002/apps/awtrix-mcu-consent` (tmp + sync + rename). The result line gains `mcu=approved|failed`. A failure on a request that installs no app gives `status=failed reason=mcu_failed`. The provisioner never publishes `share/mcu` itself.

**Launcher.** It publishes `share/mcu` when all of these hold:
- `boot-active` is `app=awtrix` with a generation other than `legacy`;
- `awtrix_committed` in `state.txt` equals that generation, so a trial is never used;
- the consent file is present with `schema=1`;
- `withheld/share/mcu/{manifest.json,extension.bin,LICENSE.txt}` exist, and the first two match the consent digests;
- the RAM file `/tmp/tc002-mcu-clock-ok` holds the consent `uid`.

The launcher never waits for Wi-Fi. `awtrix-tc002d` loads the Wi-Fi driver itself, so `wlan0` exists only after the daemon starts. A wait before the daemon starts lets stage1's watchdog end the boot: two such boots fell back to stock on 2026-12-07. The clock check therefore runs after health. `tc002-mcu-report.sh` compares the live `wlan0` MAC with the consent `uid`, writes the flag (RAM only, so every boot and every other clock start without it), and restarts the service once (`setprop ctl.restart zkswe`). The launcher then publishes.

It then re-execs into the same private namespace as the web update and copies the three files to `/tmp/tc002-awup/shim/share/mcu/`. It mounts `lowerdir=/tmp/tc002-awup/shim:<root>`, the same overlay as the web update, which may also be active. The shim is rebuilt on every launch. Any failure means no publication and the plain read-only bind.

**One-shot.** After a healthy boot, `tc002-mcu-report.sh` removes the consent and the flag once the chip reports `installed >= 13` and `awaitingVerification=false`. It records `consent=done`. A later release needs a new consent.

**Result tokens.** Result lines may end with `mcu=approved|failed` (lines of a request that carried `awtrix_mcu=approve`). The new reason is `mcu_failed`.

## Revision 4 (2026-12-07): AWTRIX web update on the USB drive

Revision 4 lets USB AWTRIX install an `.awup` from its own web UI (System → update, upload or online). The release becomes a new AWTRIX trial generation under the usual trial, commit and rollback. Internal flash (`res`, mtd3) and the MCU are never written. Where this section conflicts with the sections below it, this section wins.

**Capability marker.** `etc/tc002-provision` lists `tc002-provision/2`, `/3` and `/4`. The host writes `/4` and requires that line. The device still applies `/2` and `/3` requests.

**Request key (`/4`).** As `/3`, plus the optional `awtrix_web_update=keep|on|off` (default `keep`; refused in `/2` and `/3`).
- **`on`:** writes `/data/tc002/apps/awtrix-web-update` (`on\n`, tmp + sync + rename).
- **`off`:** deletes that file.
- **Independent:** applied whatever `apps` holds, and it never affects app state. A request that changes only this key is processed (`status=staged`).

**Every AWTRIX generation holds `runtime/manifest.json`.** This is the image's own root manifest (`release`, `counter`; mode `0644`), listed in the `.files` list like any other file. AWTRIX reads its running release from it, and its update record depends on that.

**Launcher.** It uses web update when all of these hold:
- `boot-active` is `app=awtrix` with a generation other than `legacy`;
- the flag file reads `on`;
- `/usr/local/lib/tc002/awtrix-tc002-flash` is executable.

It then re-execs under `busybox unshare -m --propagation private` and, in that namespace only:
1. mounts an empty tmpfs on `/dev/mtd` that holds a 96-byte `mtd9ro` (SquashFS magic, `bytes_used=96`);
2. binds a one-line `/proc/mtd` (`mtd9: 01000000 00010000 "res"`);
3. mounts `/tmp/awtrix-release` as overlayfs with `lowerdir=/tmp/tc002-awup/shim:<root>`, where the shim's `bin/` holds the stand-in helper.

AWTRIX then reports a release slot of 16 MiB - 128 KiB. Any failure falls back to the plain read-only bind, where AWTRIX keeps web update off. Generations are never modified, and the upstream flasher and `share/mcu` stay withheld.

**Stand-in flash helper** (`awtrix-tc002-flash write-slot <pkg> --offset --length --sha256 --release --counter --mount --result [--reboot]`):
- **Arguments:** validated strictly; the package must be a regular file in `/tmp/awtrix-update`.
- **Image checks:** the image range must start with SquashFS magic, and its SHA-256 must match.
- **Free space:** ext4 must have at least `3 × length + 8 MiB` free.
- **Staging:**
  1. Copy the range to `<apps>/incoming.partial/payload.img` and re-hash it.
  2. Write `incoming.partial/request` with exactly the lines `id=<16 hex> release= counter= sha256= size=`.
  3. Sync, then rename to `<apps>/incoming`.
- **Result:** writes `done: <release>` or `<args|source|verify|space|write>: <error>` to `--result`.
- **Reboot:** reboots in every outcome.
- **No MTD access:** it never opens an MTD device.

**Device algorithm.** A new step 2b runs after the FAT request and before choose:
1. Remove a stale `incoming.partial`.
2. If `incoming/request` exists, parse it strictly, otherwise `failed reason=awup_bad`. If `id == last_request`, the result is `noop duplicate`.
3. Record `last_request=id` durably.
4. Verify the payload's size and SHA-256.
5. Check that ext4 has at least `3 × size + 8 MiB` free (`no_space` otherwise).
6. Run `/bin/tc002-awup-unpack payload.img runtime.tar runtime.files --release R --counter C`, petted and capped like the archive unpack. Exit 3 means `awup_bad`; a timeout means `unpack_timeout`; any other failure means `unpack_failed`. The unpacker derives the list from the image and requires the image's `manifest.json` to name R and C.
7. Stage `<id>-awtrix` through the same checks as a host archive, then record `id gen status reason` as usual.
8. Remove `incoming/` in every outcome. `usb.app` is not changed.

The new result reason token is `awup_bad`.

**Update record.** After the trial passes health and commits, AWTRIX's reconcile sees the running release equal to the candidate and confirms it after 60 s healthy. On a rollback, the committed generation runs, and AWTRIX records "release X runs instead", which the web UI shows as failed.

**Policy.**
- **Unsigned packages are accepted.** AWTRIX `.awup` files are not signed, and any release with the right target, digest and a higher counter is accepted, reviewed by this project or not. The host enables web update only with `--experimental` and prints that warning.
- **Downgrades need setup.** AWTRIX's counter refuses a downgrade from the web UI; `setup --awtrix-version vX.Y.Z` installs any release.

## Revision 3 (2026-12-05): several USB apps side by side

Revision 3 lets the user install AWTRIX, Atomicstack or both on the drive, keep each with its own trial, commit and rollback, and pick which one the USB boot starts. The pick can be changed in setup or in the boot switcher on `:8088`, which then offers **Stock**, **USB · AWTRIX** and **USB · Atomicstack**. The sections below this one describe revision 2; where they conflict, this section wins.

**Capability marker.** The initrd file `etc/tc002-provision` lists every schema the device accepts, one per line: `tc002-provision/2` and `tc002-provision/3`. The host writes `/3` and requires that line. The device still applies `/2` requests: `app=awtrix` means `apps=awtrix default_app=awtrix`, `app=keep` means `apps= default_app=keep`, and `app=atomicstack` is refused as before.

**Request keys (`/3`).** As `/2`, except:

| Key | Values |
|---|---|
| `apps` | comma-separated subset of `awtrix,atomicstack`, each at most once, or empty (required). Each listed app gets a new generation `<id>-<app>` as its trial. |
| `default_app` | `keep` \| `awtrix` \| `atomicstack` \| `stock` (required). Anything other than `keep` is written to FAT `usb.app`. A value other than `keep` or `stock` must be listed in `apps` or already be available on the device; otherwise the request fails with `reason=bad_request`. |
| `<app>_tag`, `<app>_archive`, `<app>_archive_sha256`, `<app>_archive_size`, `<app>_files` | per listed app, same formats as the `/2` `app_*` keys. `app`, `app_tag` and the other `app_*` keys are not valid in `/3`. |
| `atomicstack_timezone` | optional, `[A-Za-z0-9_+:,./<>-]{1,64}`: an IANA zone name or a POSIX TZ rule |
| `atomicstack_ntp` | optional, dotted IPv4 address |
| `wifi` | `set` requires a non-empty `apps`. The one record serves both apps (see below). |

**Generations.** `gens/<id>-<app>/app` holds the app name. The runtime directory contents are:
- **AWTRIX:** as in revision 2.
- **Atomicstack:** `runtime/bin/` holds `busybox tc002-audiod tc002-berryd tc002-netd tc002-ntfy tc002-supervisor tc002d tc002-netup.sh tc002-udhcpc.script`, all `0755`. The host builds that flat ustar archive from the pinned `tc002-runtime-v0.3.8.tar.gz`, but only after checking the tarball digest and checking every file against the tarball's `MANIFEST.sha256`. Usable means `runtime/bin/tc002-supervisor` and `runtime/bin/tc002d` are executable.

**Atomicstack settings and Wi-Fi.**
- **Settings directory:** `/data/tc002/apps/atomicstack-state/` (`0700`), outside the generations, so upgrades and rollbacks keep its settings and API tokens.
- **Time settings:** when the request names `atomicstack_timezone` or `atomicstack_ntp` and `config/config.json` does not exist, the device writes `{"schema":1,"timezone":"<tz>","ntp_server":"<ip>"}` with only the keys given. Directory `0700`, file `0600`. Atomicstack fills every other setting with its defaults (checked on the clock on 2026-12-05). An existing file is never changed.
- **Wi-Fi:** `wifi=set` writes the AWTRIX `wifi.cred` when AWTRIX is in `apps`. When Atomicstack is in `apps`, it also writes `/data/misc/wifi/wpa_supplicant.conf`, which Atomicstack's netup and the stock supplicant read. The device builds that file from the same record, with the SSID and PSK both written as unquoted hex: `ctrl_interface=/dev/socket/`, `update_config=1`, `network={ ssid=<hex> psk=<64 hex> }`, or `key_mgmt=NONE` for an open network. With `wifi_replace=0`, an existing file that already has a `network={` block is kept. The result `wifi=` is `set` if any file was written, `failed` if any write failed, otherwise `skipped`.

**State (`/data/tc002/apps/state.txt`).** One key per line:
- **Per app** (`awtrix`, `atomicstack`): `<app>_committed=<gen|legacy|>`, `<app>_previous=<gen|legacy|>`, `<app>_trial=<gen|>`, `<app>_attempted=0|1`.
- **Global:** `confirmed_app=<awtrix|atomicstack|stock|>`, `pending_app=<app|>`, `last_request=<id|>`.
- **Legacy:** only AWTRIX can be `legacy`.
- **Migrating a revision 2 file:** `committed`, `previous`, `trial` and `trial_attempted` become the `awtrix_*` keys, and `confirmed_app` becomes the `app=` of the existing `boot-active`.

**FAT files in `tc002boot/`.**
- **`usb.app`:** one line, `awtrix|atomicstack|stock`. The user's pick, written by the host (`default_app`), by the switcher, and by the device when it reverts a failed switch.
- **`usb.apps`:** written by the device on every USB boot, never by anyone else. It holds `current=<app>`, `available=<comma list, always including stock>`, an optional `reverted=<app>`, and `schema=1` first. The switcher reads it to offer only installed apps.

**Device algorithm (`boot`).**
1. **Roll back** each app whose trial was attempted and not confirmed. If `pending_app` is set, the last boot switched to that app and never confirmed. The device sets `usb.app` and `pending_app` back to `confirmed_app` (or to `stock` when it is empty), records `reverted=<app>`, and writes the result `status=rolled_back reason=unconfirmed`.
2. **Apply** a pending request: Wi-Fi, SSH and the toolbox as before; each listed app's generation becomes its trial; then `default_app` is written to `usb.app`.
3. **Choose.** The selected app S is `usb.app` when valid and available. Otherwise it is `confirmed_app` if available, then AWTRIX if available, then `stock`.
   - S's generation is its trial (mark `<S>_attempted=1` durably), else its committed generation.
   - If S differs from `confirmed_app`, set `pending_app=S` durably before writing `boot-active`.
   - An app is available when it has a usable trial or committed generation (AWTRIX `legacy` counts when the legacy release exists).
   - `stock` is always available.
4. **Write** `boot-active` (`gen=`, `app=`, `root=`, plus `state=/data/tc002/apps/atomicstack-state` for Atomicstack), then `usb.apps`.

**Commit (after a healthy boot).**
- When `boot-active gen` is the app's trial, promote it as before (per app).
- Set `confirmed_app=<boot-active app>` and `pending_app=` in every case.
- Garbage collection keeps every app's committed, previous and trial generations.

**Launcher and health.**
- **Launcher for `app=atomicstack`:** requires the OTG role bind mount, like AWTRIX. It finds the button device (`soc:gpio_keys_1`) and the knob (`knob_key`) by name under `/sys/class/input/event*/device/name`, then execs `tc002-supervisor`. Arguments: `--bin-dir <root>/bin --dir /tmp/tc002 --state <state> --keys /dev/input/eventN --knob /dev/input/eventM --usb-role keep --netup-dir <root>/bin`. It falls back to `/bin/zkgui` if anything is missing, so the health check fails and the switch rolls back.
- **Health for `app=atomicstack`:** wait up to 30 s for `<state>/credentials/tokens`. Then `GET http://127.0.0.1/api/v1/status` with the control token as a Bearer header must return 200 within 30 s. The token is never logged.

**Decisions made while implementing (2026-12-05).**
- **No `trial_pending` hold in `/3`.** An untried trial of an app that isn't selected might never run, so a new generation for that app replaces it.
- **`usb.app` names only an app that can boot.** It is written only when the `default_app` is staged successfully now or was already installed.
- **Package list names.** The host names each app's `.files` list by its SHA-256 (`pkg/<sha256>.files`), because `pkg/` names must be hex.
- **Fallback app.** When the boot falls back to another app, that app becomes `pending_app` until a healthy boot confirms it.
- **Missing `state.txt`.** When `state.txt` is missing but `boot-active` exists, `confirmed_app` comes from `boot-active`.
- **Wi-Fi record checks.** Building the Atomicstack Wi-Fi file checks the record's full structure and its SHA-1; the AWTRIX path keeps the revision 2 checks.
- **Atomicstack release.** The v0.3.8 release contains macOS `._*` metadata files. The host skips plain `._*` files with safe paths and refuses any other unexpected entry.

**Switcher (`tc002-stage1 --web`).**
- **Choices:** with `usb.apps` present, the page offers Stock plus one USB button per available app other than `stock`. It falls back to a single "Boot USB" button when there is no such app or the file is missing.
- **Saving a USB app:** `mode=usb&app=<app>` writes `usb.app` (tmp + fsync + rename) before `boot.mode`. `mode=stock` leaves `usb.app` alone.
- **Status:** `/api/status` adds `usb_app`, `usb_apps` and `reverted` when known.

## Revision 2 (2026-12-05): unpack on the host

On the first hardware boot, revision 1 staged nshbox. Its in-initramfs `unsquashfs` unpack failed with `reason=unpack_failed`. The safety path worked: the USB OS booted the stock UI and confirmed healthy. A memory cap made the unpack pass under emulation but was never proven on the device. The device's `unsquashfs` 4.7.5 also differs from the test container's 4.5.1. Revision 2 removes SquashFS from the device. The host reads `release.img`, verifies every file and stages a plain ustar archive. The device extracts it with BusyBox `tar`, which streams with little memory. The device still verifies every file against the list before use. The schema and the initrd marker move to `/2`, so the host refuses `/1` media.

## Evidence that shaped revision 1

- The USB kernel has `# CONFIG_BLK_DEV_LOOP is not set` (`scripts/tc002-kernel/pioneer3-tc002-custom.config:980`), so `release.img` cannot be mounted on the clock. Revision 1 unpacked it on the device with a bundled `unsquashfs`; revision 2 unpacks it on the host.
- AWTRIX v1.3.0 `bundle/release.img` is SquashFS 4.0, xz, 128 KiB blocks, 4,120,576 bytes. It contains the 23 manifest files and one root `manifest.json` that is not in the 23-entry list. No symlinks or special files.
- The initramfs can pet the watchdog (`/bin/tc002-ramlog-tool --pet-wdt`); userspace after `switch_root` cannot until `tc002-softboot-confirm.sh` disarms it. Heavy work therefore runs in the initramfs.

## FAT32 layout (TC002BOOT, written by the host)

```
tc002boot/provision/request.txt        written LAST (tmp + fsync + rename); presence = pending request
tc002boot/provision/pkg/<sha256>.tar   AWTRIX runtime files as ustar, built by the host from the verified release.img
tc002boot/provision/pkg/<sha256>.bin   nshbox ARM32 binary
tc002boot/provision/pkg/<id>.files     app file list
tc002boot/provision/pkg/<id>.wifi      AWTRIX Wi-Fi credential record (optional; secret until consumed)
tc002boot/provision/pkg/<id>.pub       SSH public key (optional; one authorized_keys line)
tc002boot/provision/result.txt         written by the USB OS only
```

`request.txt` is `key=value` lines, LF, no quoting, unknown keys rejected, every key at most once:

| Key | Values |
|---|---|
| `schema` | `tc002-provision/2` (required, first line) |
| `id` | 16 lowercase hex chars (required). Also the generation ID. |
| `app` | `keep` \| `awtrix` (required). `atomicstack` is reserved; the device answers `failed reason=unsupported_app`. |
| `app_tag` | release tag, `[A-Za-z0-9._-]{1,40}` (required when `app=awtrix`) |
| `app_archive` / `app_archive_sha256` / `app_archive_size` | `pkg/<sha256>.tar`, 64 lowercase hex, decimal bytes (required when `app=awtrix`) |
| `app_files` | `pkg/<id>.files` (required when `app=awtrix`) |
| `toolbox` | `keep` \| `install` (required) |
| `toolbox_tag` / `toolbox_file` / `toolbox_sha256` / `toolbox_size` | as above, `pkg/<sha256>.bin` (required when `toolbox=install`) |
| `wifi` | `keep` \| `set` (optional, default `keep`). `set` requires `app=awtrix`. |
| `wifi_replace` | `0` \| `1` (optional, default `0`). With `0`, an existing credential is kept. |
| `wifi_file` / `wifi_sha256` / `wifi_size` | `pkg/<id>.wifi`, 64 lowercase hex, decimal bytes 37–120 (required when `wifi=set`) |
| `ssh_key` | `keep` \| `add` (optional, default `keep`). Valid with any `app` and `toolbox` value; it does not require `app=awtrix`. |
| `ssh_key_file` / `ssh_key_sha256` / `ssh_key_size` | `pkg/<16..64 hex>.pub`, 64 lowercase hex, decimal bytes 20–8192 (required when `ssh_key=add`) |

`<id>.files` has one line per runtime file: `<sha256> <size> <octal-mode> <relative-path>`. Paths match `^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`, and no component is `.` or `..`. The host derives the list from `bundle/manifest.json` after `packages.VerifyAwtrixZip`.

The archive is POSIX ustar. It holds the directories and exactly the listed regular files, with no links, devices, absolute paths or `..`. Modes are as listed, and uid/gid are 0. The host builds it only after `packages.VerifyAwtrixZip` and after it has read every listed file from `release.img` and matched size, SHA-256 and mode. The host's SquashFS reader accepts xz compression with regular files and directories only, and rejects anything else.

Every `pkg/...` value must match `^pkg/[a-f0-9]{16,64}\.(tar|bin|files|wifi|pub)$`.

### Wi-Fi credential record

AWTRIX NG v1.3.0 keeps one network in `<data>/network/wifi.cred`. `<data>` is the daemon's `--data`, which is `/data/awtrix-ng`. Sources: `CredentialStore.cpp`, `WifiCrypto.cpp` and `main.cpp` (`stateDir = data + "/network"`) at tag v1.3.0. The host builds the complete record, so the device never derives keys or handles the passphrase:

```
"AWNGWIFI" | version=1 | flags (1=open, else 0) | ssid_len (1..32) | psk_len (0 open, 32 PSK) | 4 zero bytes
| ssid bytes | psk bytes | SHA-1 over everything before it (20 bytes)
```

The PSK is PBKDF2-HMAC-SHA1(passphrase, ssid, 4096, 32) for an 8–63 character passphrase with no control characters. A 64-hex-digit value is the PSK itself, and an empty password means an open network. AWTRIX loads the file only if it is a regular file owned by the daemon's uid (root), mode `0600`, `nlink` 1. Its directory must be mode `0700` and owned by root. The host writes a record only for a reviewed AWTRIX tag (`v1.3.0`) and refuses `wifi=set` for any other tag before writing. The passphrase never reaches the drive, but the record is equivalent to it: it lets anyone join that network. The device deletes the staged record after the request is processed, whatever the outcome. The device rejects any other value.

### SSH public key

A fresh drive has no SSH key, so Dropbear cannot accept a login. Keys are stored in `/data/tc002/ssh/` on ext4 (directory `0700`, files `0600`, root). Dropbear checks every parent directory of `authorized_keys` and refuses group-writable ones, and the TC002DATA root `/data` is `0771`. So on every boot the initramfs copies the store to `/etc/dropbear` in the RAM overlay (`/` and `/etc` are `0755`), and Dropbear runs with `-D /etc/dropbear`. It moves keys found in the older `/data/etc/dropbear` or `/data/home/.ssh` into the store once. `tc002-ssh-keysave` copies host keys that Dropbear generates on first connection back to the store, so the host identity survives reboots. `ssh_key=add` stages one public key. The file must be exactly one line (an optional trailing LF, no CR, no other newline) matching `^(ssh-ed25519|ecdsa-sha2-nistp256|ecdsa-sha2-nistp384|ecdsa-sha2-nistp521|ssh-rsa) [A-Za-z0-9+/]+={0,3}( [ -~]*)?$`. That rejects an options prefix, private key material and anything else that is not a bare public key. The device verifies size and SHA-256 on FAT, then validates the content. It creates `/data/tc002/ssh` as `0700` if missing. If a line in `authorized_keys` already has the same type and base64 blob, it reports `ssh=present` and writes nothing. Otherwise it writes the existing content (ensuring a final newline) plus the key to a temp file in the same directory with `0600`, syncs and renames it over `authorized_keys`, then reports `ssh=added`. Existing keys are never removed. Any failure reports `ssh=failed` and leaves `authorized_keys` unchanged. The step runs after the toolbox, app and Wi-Fi steps and is independent of them. The device deletes the staged `.pub` after the request is processed, whatever the outcome, and never logs the key.

## ext4 layout (TC002DATA, owned by the USB OS)

```
/data/tc002/apps/state.txt          committed=<id|legacy>  previous=<id|legacy|>  trial=<id|>  trial_attempted=0|1  last_request=<id|>
/data/tc002/apps/boot-active        gen=<id|legacy>  app=awtrix|stock  root=<abs path or empty>   (rewritten every USB boot)
/data/tc002/apps/gens/<id>/app      "awtrix"
/data/tc002/apps/gens/<id>/runtime/ the unpacked release minus withheld items
/data/tc002/apps/gens/<id>/withheld/share/mcu/, withheld/bin/awtrix-tc002-flash
/data/tc002/tools/bin/nshbox        installer-owned toolbox (0755)
/data/tc002/ssh/authorized_keys     SSH public keys added by `ssh_key=add` (0600, directory 0700); copied to /etc/dropbear each boot
/data/tc002/ssh/dropbear_*_host_key Dropbear host keys, saved after first generation
/data/awtrix-ng/                    AWTRIX settings (--data); never touched by provisioning
/data/awtrix-ng/release/            legacy/manual install; never modified, moved or deleted
```

All state files are written as tmp + fsync/sync + rename in the same directory. A missing `state.txt` means `committed=legacy`.

`legacy` resolves to `app=awtrix root=/data/awtrix-ng/release` when `/data/awtrix-ng/release/bin/awtrix-tc002d` is executable, else `app=stock root=`.

## Device algorithm (`tc002-provision boot`, initramfs, after `.tc002data-ready` is verified)

Runs only with exact `softboot=1` in `/proc/cmdline`. Every failure is contained: it writes a result and leaves the boot to continue with the previous active state. It never calls `fail_boot`.

1. **Unconfirmed trial → rollback.** If `trial` is set and `trial_attempted=1`, the previous boot started the trial and never confirmed. Set `trial=`, `trial_attempted=0`, write result `status=rolled_back gen=<trial> reason=unconfirmed`. Keep the trial directory for diagnosis until the next successful commit.
2. **Pending request.** If `request.txt` exists:
   - Parse and validate strictly. On error: result `failed reason=bad_request`, rename the request to `request.rejected`.
   - If `id == last_request`, do not apply it again. Rename it to `request.done`.
   - If `trial` is still set after step 1 (an untried trial is pending): result `failed reason=trial_pending`, and leave the request in place.
   - Otherwise record `last_request=<id>` durably **before** any other effect, so a crash never causes repeated application.
   - `wifi=set`: verify size and SHA-256, the `AWNGWIFI` magic and version 1. If `<data>/awtrix-ng/network/wifi.cred` exists and `wifi_replace=0`, skip and report `wifi=skipped`. Otherwise create `network/` as `0700` if missing, write `wifi.cred.tmp` as `0600`, sync and rename it to `wifi.cred`, then report `wifi=set`; failure reports `wifi=failed`. It never affects app state. `/data/awtrix-ng/release` is still never touched.
   - `ssh_key=add`: runs after the toolbox, app and Wi-Fi steps (see "SSH public key"). A failure never affects app or toolbox state.
   - `toolbox=install`: check size and SHA-256 on FAT, copy to `tools/bin/.nshbox.<id>`, re-verify on ext4, `chmod 0755`, sync, rename over `nshbox`. Failure → `toolbox=failed` in the result. It never affects app state or boot health.
   - `app=awtrix`: verify the archive's size and SHA-256 on FAT, and check that ext4 free space ≥ archive size + 8 MiB. Extract into `gens/<id>.partial/runtime` with BusyBox `tar -x -f`, which streams. Run it in the background while petting the WDT every 5 s, with a 180 s cap. Then:
     - reject any non-regular, non-directory entry;
     - require the set of regular files to equal the list exactly;
     - check each listed file's size, SHA-256 and mode;
     - move `share/mcu` and `bin/awtrix-tc002-flash` into `withheld/`;
     - write `app`, sync, rename `.partial` to `gens/<id>`, then set `trial=<id> trial_attempted=0`.
     - On failure, remove `.partial` and record result `failed reason=<token>`; committed state is unchanged.
   - Result `status=staged` (or `failed`), then rename `request.txt` to `request.done` and delete the `pkg/` files that the request named.
3. **Choose active.** If `trial` is set (attempted=0), set `trial_attempted=1` durably **before** writing `boot-active`, and make the trial active. Otherwise the active generation is `committed`. If a committed generation directory is missing or broken, fall back to `legacy` and record `reason=committed_missing`.
4. Write `boot-active`.

Result tokens: `status=staged|committed|rolled_back|failed|noop`, `reason=` one of `ok unconfirmed bad_request duplicate trial_pending digest_mismatch size_mismatch no_space unpack_failed unpack_timeout unexpected_entry file_mismatch unsupported_app committed_missing toolbox_failed ssh_failed`. `ssh_failed` is used only when `app=keep`, the toolbox did not fail and the key failed. A request with `app=keep`, `toolbox=keep` and `ssh_key=add` is processed: `status=staged` when the key was added or present, `status=failed reason=ssh_failed` otherwise. `status=noop` remains for a request that asks for nothing. `result.txt` holds `id gen status reason toolbox wifi ssh` lines only, plus an optional `unpack_rc=<digits>` when `reason=unpack_failed`. It contains no paths, addresses, SSIDs or free text. `toolbox` is `keep|installed|failed`, `wifi` is `keep|set|skipped|failed`, and `ssh` is `keep|added|present|failed`. The `ssh=` token follows `wifi=`. The file accumulates: `commit` appends its line to the lines of the staging boot and does not replace them. It keeps at most the last 20 lines.

## Launcher and health (`tc002-usb-awtrix.sh`, `tc002-softboot-confirm.sh`)

- The launcher reads `boot-active`. For `app=stock`, it execs `/bin/zkgui` even if an AWTRIX directory exists. For `app=awtrix` with a generation other than `legacy`, it requires the OTG role bind mount (`/sys/devices/soc0/soc/soc:usbotg/otg_role` listed in `/proc/mounts`). Without it the launcher execs `/bin/zkgui`, so the health check fails and the trial rolls back. `legacy` keeps today's tolerant behavior, so existing manual installs boot exactly as before. Otherwise it bind-mounts `root` read-only at `/tmp/awtrix-release` and runs the daemon with `--data /data/awtrix-ng`. If `boot-active` is missing, the launcher keeps its current behavior.
- Confirm reads `boot-active` and requires the AWTRIX API only when `app=awtrix`. A missing `boot-active` keeps the current check. After `--disarm-wdt` succeeds and before `state.txt` on FAT is updated, it runs `tc002-provision commit`. When `boot-active gen` equals `trial`, commit sets `previous=committed`, `committed=trial`, `trial=` and `trial_attempted=0`. It then deletes generations that are neither committed nor previous and writes result `status=committed`. A commit failure is logged and does not block `last=ok`.

## Recovery

Stage1 grants `max_attempts=2`, so attempt 1 runs the trial and attempt 2 runs committed after the step 1 rollback. After `last=giveup`, a user creates `tc002boot/boot.once` on FAT from any OS. Stage1 grants one boot, and step 1 has already selected committed. No ext4 access is needed.

## Host capability detection

The host must not trust a user-creatable marker. It reads `tc002boot/manifest.txt` (`initrd=`, `initrd_sha256=`), verifies the initrd digest, gunzips it, parses the newc cpio and requires a regular file `etc/tc002-provision` whose content is LF-terminated `tc002-provision/<n>` lines, one of which is the host's schema line (`tc002-provision/6`). Otherwise it returns `ErrUnsupportedMedia` with the remedy: write the current `tc002-usb-boot.img.xz`. Old media are never written to.

## Out of scope for this slice (refused before any write)

The stock-internal nshbox target and internal Atomicstack through `setup` are refused before any write. The `mcu` extension stays in `withheld/`; revision 5 publishes it only through the launcher's consent gate.
