# TC002 Dual-Boot Platform: Finalized Design

**Status:** Finalized Target Design (Decisions 1–4 Resolved + Red-Team Hardened)  
**Scope:** Dual-boot platform only (`L0` ENV hook, `L1` `stage1` boot selector, `L2` `tc002-softboot` loader, USB stick layout, device tool, and cross-platform host tool). The custom kernel (`L3` payload) is treated as a separate project that interfaces strictly through the `manifest.txt` + softboot loader contract.  
**Goals:** Clean, reliable, repeatable, adaptable across stock Ulanzi builds, installable/upgradeable/reversible from Windows, macOS, or Linux, and decoupled from any specific payload kernel version.

This finalized specification builds on and incorporates every finding from the 2026-12-03 pre-design session review artifacts (`tc002-adversarial-review.md`: `C1`–`C3`, `H1`–`H4`, `M1`–`M10`, and Low; `tc002-dualboot-design-review.md`: `D1`–`D12`, summarized in §2 below — those standalone session artifacts live outside the repository) plus the 2026-12-03 adversarial plan red-team review.

---

## 1. Resolved Architecture Decisions (1–4)

### Decision 1 — Host Tool: Single-Binary Go CLI Now, GUI-Ready Architecture
- **Choice:** Single static **Go** binary for Windows (`amd64`/`arm64`), macOS (`arm64`/`amd64`), and Linux (`amd64`/`arm64`), with zero runtime prerequisites for end users (no Python, `bash`, `nc`, `shasum`, `zig`, Docker, or Android `platform-tools` install).
- **GUI-ready package layout:** All device orchestration lives in Go library packages so a future desktop GUI reuses 100% of the tested logic without duplicating state machines:
  - `internal/adb`: pure-Go ADB-over-TCP (`:5555`) client negotiating `min(local, peer)` `maxdata` (supporting `0x01000000` / 4 KiB legacy `adbd`), probing `exec:` with automatic bounded 512 KiB `dd` + `sync:RECV` fallback (no `/tmp` tmpfs OOM or CRLF mangling), plus `shell:` and `sync:` (`SEND`/`RECV`).
  - `internal/installer`: typed state machine (`Status`, `Plan`, `Backup`, `Install`, `UpgradeStage1`, `RamUnlock`, `Uninstall`, `RestoreBlock4`, `RamlogDump`) emitting structured progress events, diffs, and actionable errors.
  - `internal/assets`: `//go:embed` of CI-built static ARMv7 musl `tc002-dualboot` and `stage1` binaries (built with a pinned `zig` version in CI and verified by SHA-256).
  - `cmd/tc002-tool`: thin CLI frontend (shipped first). Note: stock factory firmware exposes Wi-Fi ADB (`:5555`) on the LAN; units already running AWTRIX NG disable `:5555` at boot. When TCP `:5555` connection fails/refuses, `tc002-tool` prints a clear warning explaining this and advises the user either to connect via USB or add/enable Dropbear SSH for easier future Wi-Fi updates (native SSH transport tracked as a follow-up).
  - `cmd/tc002-gui` (future): thin desktop frontend using **Wails** (single native-webview binary) or **Fyne** (pure-Go native UI), which can also host a built-in one-click USB image writer later.

### Decision 2 — Boot Modes & Fallback: Clean 2-Mode Dual-Boot (Drop Hybrid "Stock Kernel + USB Rootfs")
- **Choice:** Drop the implicit third mode ("stock `#1624` kernel + USB rootfs + RW factory NOR `/data`") and always fall back to **pure factory** when USB OS cannot boot.
- **Dual-boot and USB rootfs are fully retained:**
  - **Mode A — USB OS (Dual-Boot):** USB stick inserted + valid `manifest.txt` + compatible loader → `stage1` softboots the custom kernel (`L2`) → payload `initramfs` mounts the USB rootfs (overlay over read-only NOR `mtdblock2`) and USB `ext4` `/data` (`p2`), keeping NOR strictly read-only.
  - **Mode B — Pure Factory:** USB unplugged, OR `stage1` fails validation/loader compatibility, OR custom kernel fails health confirmation after `max_attempts` → stock kernel boots stock NOR `/sbin/init` with untouched factory NOR `/data`.
- **Why removing the hybrid 3rd mode makes dual-boot cleaner:** It eliminates `D7` (silent pollution of factory NOR `/data` via `MS_MOVE`), `D11` (`pivot_root`/OTA logic bloated inside NOR-resident `stage1`), and `M8` (custom modules loaded under the stock kernel with identical vermagic).
- **Diagnostics in Factory Mode remain accessible:** Every fallback after stick discovery writes a structured reason to `tc002boot/logs/stage1.log` and `tc002boot/state.txt` on FAT32 (readable on any PC), and Factory Mode keeps Wi-Fi ADB active so `tc002-dualboot ramlog-dump` can inspect crashed custom-kernel logs.

### Decision 3 — Factory RAM Unlock (+16 MB): Optional Tool Switch, OFF by Default
- **Choice:** Keep factory-mode `mma_heap` **untouched by default** (`--unlock-ram` off by default), and expose it as an explicit option in both the CLI and future GUI.
- **How both modes behave:**
  - **Factory Mode (default):** 100% pure factory (`mma_heap=mma_heap_name0,miu=0,sz=0x1800000` unchanged). Installs never abort just because a different unit/firmware uses a different `mma_heap` string (`D8`).
  - **USB OS Mode (always unlocked):** The payload's `manifest.txt` cmdline specifies `mma_heap=mma_heap_name0,miu=0,sz=0x800000`, so USB OS **always** gets the +16 MB RAM unlock automatically without touching U-Boot ENV.
  - **Optional Factory Unlock:** Users who also want +16 MB in Factory Mode can pass `--unlock-ram` during `install` (handled inside the same single block-4 write) or toggle it later via `tc002-tool ram-unlock --enable|--disable` (a checkbox in the future GUI). Toggling validates the live `mma_heap` fragment structurally and requires the `C3` block-4 erase acknowledgement.
- **Required verification:** Confirm in live hardware testing that stock `#1624` with `mma_heap=0x1800000` (~32.4 MB Linux lowmem) has sufficient non-overlapping high pages (excluding all `kernel`/`dtb`/`initrd`/`ATAG` destination intervals) to stage the payload without source-vs-destination collisions.

### Decision 4 — USB OS Data Storage: Full Drive Capacity via Auto-Provisioned `p2` + Flashable 1-Partition `.img`
- **Choice:** Utilize 100% of the user's USB drive without requiring Linux tools or imposing a 4 GiB file-size cap.
- **Primary user workflow (zero partitioning/formatting CLI steps):**
  1. Releases publish a compact flashable MBR disk image (`tc002-usb-boot.img.xz`, ~512 MiB uncompressed, ~30–60 MiB compressed) containing **only Partition 1 (`p1`: 512 MiB FAT32 labeled `TC002BOOT`)** with the release payload, loader, and `manifest.txt` pre-populated, and the remainder of the drive left unallocated.
  2. Users write the image on Windows, macOS, or Linux using Raspberry Pi Imager ("Use custom"), Balena Etcher, Rufus, or the future Go GUI. This bypasses Windows's 32 GB FAT32 formatter limit (`D12`), eliminates `dd` onto raw squashfs partitions (`D3`), and avoids host `mke2fs` version incompatibilities. `p1` remains readable/editable as a normal FAT32 drive on any OS.
  3. On first USB OS boot, the payload's `initramfs` automatically creates and formats **Partition 2 (`p2`: `TC002DATA`)** across all remaining space (up to the 2 TiB 32-bit `sector_t` limit).
- **First-boot `p2` provisioning protocol (safe against `BLKRRPART` busy errors, foreign disks, mid-format power cuts & WDT resets):**
  1. Locate the boot disk by scanning `/sys/block/sd*` for the FAT volume label `TC002BOOT` (never hardcode `sda`).
  2. If a `p2` (`type=0x83`) partition labeled `TC002DATA` with `.tc002data-ready` already exists, mount it directly and skip provisioning.
  3. Before modifying the partition table, verify MBR safety preconditions: valid `0x55AA` signature, slot 1 is FAT32 (`0x0B`/`0x0C`, **never** GPT Protective MBR `0xEE`), and slots 3–4 are all zero.
     - If slot 2 is all zero and unallocated tail `>= 256 MiB` exists, OR if slot 2 holds our staging type `0xDA` (interrupted prior `mke2fs` retry):
       - Copy `overlay.tar.gz` and provisioning helpers into `tmpfs` (if not already in `initramfs`), and **unmount `p1`** so the kernel releases the disk and `BLKRRPART` will not fail with `-EBUSY`.
       - Write MBR partition 2 aligned to 1 MiB (`start_lba = align_up(p1_end + 1, 2048)`), capped at `end_lba = min(disk_sectors - 1, 0xFFFFFFFEULL)` (so `start_lba + num_sectors <= 0xFFFFFFFF` never overflows 32-bit `sector_t`), initially marked with staging type `0xDA`.
       - `fsync` the block device and invoke `BLKRRPART` (with `BLKPG_ADD_PARTITION` fallback), then wait for `p2` in sysfs.
       - Format `p2` using the payload's own `mke2fs` with kernel-compatible flags (for `4.9.84`: `-t ext4 -L TC002DATA -O ^huge_file,^orphan_file,^metadata_csum,^metadata_csum_seed,^64bit -E nodiscard,lazy_itable_init=1,lazy_journal_init=1`), completing in ~1–3 s even on large drives.
       - Mount `p2`, seed initial `/data` configuration from read-only NOR `mtd:data` (`MS_RDONLY`: Wi-Fi `wpa_supplicant.conf`, `property`, `setting.ini`, optional `authorized_keys`; zero NOR writes) + `/data` skeleton, write `.tc002data-ready`, flip MBR slot 2 type from `0xDA` to `0x83` (`fsync`), and pet (`WDT_CLR=1`, never disarm) the hardware WDT before/after formatting so the 45 s safety net stays armed until `confirm` succeeds.
     - If slot 2 holds an unrecognized/foreign partition without `.tc002data-ready`, refuse to wipe it and fail cleanly (`FOREIGN_P2_PRESENT`).
- **Fallback for manual FAT32-only sticks:** If a user manually formatted the entire drive as a single FAT32 `TC002BOOT` partition and unzipped files onto it (leaving zero unallocated space and no `p2`), the payload fails cleanly to Factory Mode with an explicit `NO_DATA_PARTITION` error in `stage1.log`/ramlog pointing the user to flash `tc002-usb-boot.img.xz`. `CONFIG_BLK_DEV_LOOP` remains permanently disabled in the custom kernel to avoid conflicting with stock `loop.ko`.

---

## 2. Traceability Matrix: All Findings from Reviews 1 & 2

Every finding from the 2026-12-03 pre-design session reviews (`C1`–`C3`, `H1`–`H4`, `M1`–`M10`, Low; `D1`–`D12`) is assigned an owner and resolution below.

| ID | Sev | Summary | Owner | Resolution in Finalized Design |
|---|---|---|---|---|
| **C1** | Critical | 6 paths in `tc002-usb-init.c` write/mount NOR under `softboot=1` | Platform (`L1`) | Single `fail_safe_exit()` when `softboot=1` is present (space-tokenized, or if `/proc/cmdline` unreadable): logs to `/dev/kmsg`, `sync()`, reboots via WDT 1 s (with `/tmp/mem` `mknod` + `RB_AUTOBOOT` fallback); never touches `/data` or NOR `/sbin/init`. |
| **C2** | Critical | NOR JFFS2 RW-mounted before `usb-init`; cmdline lacks `ro` guards | Platform (`L1`/`L2`) & Payload (`L3`) | Payload `manifest.txt` uses its own `initramfs` (never runs L0 NOR hook). `L1` unconditionally prepends `mtdparts=…ro` on every partition. Vendor-kernel payloads verify `libawtrix-loader.so` does not open `/dev/mtd*` `O_RDWR`; mainline-DT payloads mark MTD `read-only` in DT. |
| **C3** | Critical | `mtd0` block 4 erase (`0x40000..0x4DFFF`) covers live U-Boot code | Platform (`tc002-dualboot`) | Explicit `--i-accept-uboot-erase-window` ack + mains-power prompt; back-to-back erase/write; `L0` hook written once and never changed across `stage1`/payload upgrades; immediate in-process `mlock()` `H1` rollback on partial/corrupt write. |
| **H1** | High | Flasher guards block recovery after partial block-4 write | Platform (`tc002-dualboot`) | `restore-block4` checks blocks 0–3 byte-for-byte against backup, validates backup block-4 ENV/U-Boot tail, enforces `softboot=1` refusal + `--i-accept-uboot-erase-window`, writes `backup[0x40000..0x4FFFF]`, and verifies full 320 KiB SHA-256. In-process `mlock()` rollback runs first on write failure. |
| **H2** | High | Broken `stage1` binary causes PID-1 panic loop | Platform (`L0`/`tc002-dualboot`) | Stage via `/tmp/`, copy to `/data/tc002/stage1.new`, `fsync`, verify SHA-256, `chmod 0755`, run `/data/tc002/stage1.new --probe` **before** `rename()` + `fsync(dir_fd)`, all *before* touching `mtd0`. `L0` hook executes `stage1 --probe` as a child process before `exec`. |
| **H3** | High | `adb_sh` checks `echo`'s exit code (`$?` always 0); `/tmp` backup OOM | Platform (Go Host Tool) | Pure-Go ADB client probes `exec:` streaming (with bounded 512 KiB `dd` + `sync:RECV` fallback so `/tmp` never OOMs), verifies exact byte sizes against `/proc/mtd` + SHA-256, and parses command exit codes accurately. |
| **H4** | High | Confirm script deletes `softboot.fail` when `--disarm-wdt` is missing/fails | Payload (`L3`) | Bundle `tc002-ramlog-tool` inside payload rootfs; `--disarm-wdt` verifies `H==0 && L==0` readback and returns non-zero on failure; only update `state.txt` (`attempts=0`, `last=ok`) after disarm succeeds. |
| **M1** | Medium | Stage-1 OTA risks ENOSPC / corruption inside WDT window | Platform (`L1`) | Remove OTA logic from `stage1` (`D11`). Payload updates are plain file copies on FAT32 `p1` (or handled in payload userspace with A/B manifest switch). |
| **M2** | Medium | WDT bounds inconsistent (`10..120` / `0..300`); `once` defaults to 0 | Platform (`L1`/`L2`) | Clamp WDT to `10..45` s (default `45` s) in both `stage1` and `tc002-softboot.ko`, including `boot.once` trials. |
| **M3** | Medium | Loading `tc002-softboot.ko` under `softboot=1` overwrites staging/ramlog | Platform (`L2`) | `tc002_softboot.c` checks `saved_command_line` (space-tokenized) for `softboot=1` and returns `-EPERM` immediately on `init_module`. |
| **M4** | Medium | CPU1 park timeout carries on; WDT armed too late | Platform (`L2`) | Arm WDT `<= 45 s` *before* `kernel_restart_prepare()`. On CPU1 park timeout, arm WDT for 1 s and spin instead of jumping. Remove duplicate `device_shutdown()`. |
| **M5** | Medium | WDT disarm order (`CLR=0`, `H=0`, `L=0`) risks comparator glitch | Payload (`L3` / tool) | Kick first (`WDT_CLR=1`), then clear `L=0`, then clear `H=0`, then readback verify `L==0 && H==0`. |
| **M6** | Medium | `oflash_write` TOCTOU heap overflow / returns `0` on oversize | Payload (`L3` kernel) | Lock `ctx->lock` across `oflash_write`, `oflash_read`, and `oflash_llseek`; return `-EINVAL` on oversize writes; return `-ENODEV` in unused `oflash_mmap`. |
| **M7** | Medium | No compile-time ABI guards for stock `.ko` files | Payload (`L3` kernel) | Add `BUILD_BUG_ON` assertions for `sizeof(sk_buff)==168`, `offsetof(struct net_device, proto_down)`, `ALIGN(sizeof(struct net_device), 32) <= <stock>`, `offsetof(request_queue, queuedata)==0x2e8`, `sizeof(sector_t)==4`, etc. |
| **M8** | Medium | Stock-kernel fallback shares rootfs with custom `.ko`s | Platform (`L1`) | Closed by Decision 2: hybrid stock+USB mode is removed; fallback is always pure factory NOR. |
| **M9** | Medium | `CONFIG_PANIC_TIMEOUT=0` hangs until WDT/MCU timeout | Platform (`L1`) | `stage1` prepends `panic=5` to enforced payload cmdline args. |
| **M10** | Medium | `zkswe_ssd_knob` IRQ mode drops repeated `ABS_X` detents | Payload (`L3` kernel) | Tracked for custom-kernel project (use polling or relative/toggle reporting in IRQ mode). |
| **Low** | Low | Review 1 Low items (`strstr` token match, `vold`/UDISK, `nandwrite`, `zkswe_net_pm`, `oflash` SPI lock, `alpine:latest`, `--alias-test`/`--reboot-wdt`, dead `RAMLOG_PA` writes) | Platform & Payload | `L1`/`L2` use space-tokenized cmdline matching and drop dead `RAMLOG_PA` ioremap/writes; `L1` enforces `mtdparts …ro` (neutralizing `vold`/`nandwrite`). Custom-kernel project locks `oflash` QSPI OTP/UID with `mtd_serflash`, locks `zkswe_net_pm` `wifi_state`, pins Docker digests, drops `nandwrite` from busybox, and gates dev flags behind `--dev`. |
| **D1** | High | Installer not idempotent, upgradeable, or cleanly uninstallable | Platform (`tc002-dualboot`) | Structural ENV detection (`status`: `factory`, `installed`, `foreign-env`, `unknown`), `upgrade-stage1` (zero `mtd0` write), and automated `uninstall`. |
| **D2** | High | Host tools require macOS/Linux `bash`, `nc -G`, `shasum`, `zig`, Docker | Platform (Go Host Tool) | Single cross-platform Go binary with embedded prebuilt ARMv7 binaries and pure-Go ADB-over-TCP (Decision 1). |
| **D3** | High | Preparing stick requires Linux `fdisk`/`dd`/`mke2fs` | Platform + Payload | Ship 1-partition FAT32 `.img.xz`; payload auto-provisions `p2` ext4 on first boot (Decision 4). |
| **D4** | High | USB rootfs repacks author's proprietary NOR `mtd2` | Payload (`L3`) | Build project-only `overlay.tar.gz` unpacked to `tmpfs`, mounted with `lowerdir=/mnt/ovl:/mnt/mtd2,upperdir=/mnt/rw/upper,workdir=/mnt/rw/work` + runtime `awk` patches in `tmpfs`. |
| **D5** | High | No loader compatibility check since `e04a316` | Platform (`L1`/`L2`) | `stage1` checks `uname -v` verbatim against `loader.compat` before `init_module`; incompatible builds fall back cleanly to Factory Mode with `LOADER_INCOMPATIBLE`. |
| **D6** | High | Hardcoded `sda` and filenames; no manifest or hashes | Platform (`L1`) | Scan `/sys/block/sd*` for FAT label `TC002BOOT`; require `tc002boot/manifest.txt` (`format=1`) with SHA-256 verified by both `stage1` and `tc002-softboot.ko`. |
| **D7** | Medium | Implicit 3rd mode pollutes factory NOR `/data` | Platform (`L1`) | Removed by Decision 2; fallback is strictly Pure Factory. |
| **D8** | Medium | RAM unlock coupled to install & requires exact `sz=0x1800000` | Platform (`tc002-dualboot`) | Decoupled into optional `--unlock-ram` / `ram-unlock` switch, off by default (Decision 3). |
| **D9** | Medium | Hard-to-change L0 ENV hook holds policy (`phase3b`/`4-*` mixed in) | Platform (`L0`) | Freeze minimal policy-free L0 hook; move `phase3b`/`phase4-*` dev profiles to `scripts/dev/`. |
| **D10** | Medium | Conflated `softboot.fail` / `once` / `auto` / `wdt` flags | Platform (`L1`) | Replace with durable `state.txt` (`attempts=`, `last=`) + single-shot `boot.once`. |
| **D11** | Medium | `stage1` contains OTA, premount, `MS_MOVE`, `pivot_root` | Platform (`L1`) | Strip `stage1` down to stick discovery, manifest/hash/compat check, attempt counter, enforced cmdline, and `init_module`. |
| **D12** | Low | Smaller installer issues (weak verify, repo backups, `/tmp` copy, Windows 32 GB FAT32) | Platform & Payload | Verify `status == installed`, store unit backups in OS user app-data dir with privacy warning, stream via `exec:` / bounded `dd`, and use `.img.xz` for any drive size. |

---

## 3. Finalized Four-Layer Architecture

Each layer has one owner and one explicit contract. Only `L0`–`L2` (plus the device/host tools) belong to the dual-boot platform.

```mermaid
flowchart TD
    UB["U-Boot (stock, never replaced)"] --> ENV["L0: Frozen ENV Hook (written once)"]
    ENV -->|"stage1 --probe OK"| S1["L1: stage1 Boot Selector (NOR /data/tc002/stage1, stock kernel only)"]
    ENV -->|"missing / probe fails"| FACT["Mode B: Pure Factory (/sbin/init + untouched NOR /data)"]
    S1 -->|"no TC002BOOT / bad manifest or hash / attempts exhausted / loader incompatible"| FACT
    S1 -->|"valid manifest + compat + durable attempt++ + remount RO"| LDR["L2: tc002-softboot-<build>.ko (per stock kernel build)"]
    LDR -->|"WDT <= 45 s armed; softboot=1 + mtdparts ro + panic=5"| PAY["Mode A: L3 Payload (USB only: kernel + initramfs + overlay + p2 ext4)"]
    PAY -->|"healthy: disarm WDT (verify L==H==0), attempts=0"| OK["USB OS Running (NOR strictly read-only)"]
    PAY -->|"hang / panic / no confirm"| WDT["SoC WDT <= 45 s"] --> UB
```

### L0: Frozen ENV Hook (Written Once per Unit)
- **Split-placement invariant (`bootargs`):** On stock TC002, `init=/sbin/init` sits in the **middle** of `bootargs`, before `LX_MEM=`, `mma_heap=`, `cma=`, `mmap_reserved=`, and `mtdparts=`. Because Linux stops parsing kernel parameters at `--`, `env.c` **must**:
  1. Replace `init=/sbin/init` → `init=/bin/sh` **in-place**;
  2. Append the hook script **strictly at the very end** of `bootargs`:
     ```sh
      -- -c "(/bin/mount -t jffs2 mtd:data /data || /bin/mount -t jffs2 /dev/mtdblock6 /data); [ -x /data/tc002/stage1 ] && /data/tc002/stage1 --probe && exec /data/tc002/stage1; /bin/umount /data; exec /sbin/init"
     ```
  3. Assert `mtdparts=` precedes ` -- -c `, zero `=` characters follow ` -- -c `, and total `bootargs` length `< 900` bytes.
- `--probe` runs as a child process: a missing, truncated, or crashing `stage1` returns non-zero without taking down PID 1, so boot falls through cleanly to `/sbin/init` (`H2`).
- RW mount of `/data` in `L0` is safe because `L0` **only ever runs on the stock kernel** (the payload never invokes `L0`).
- **Structural ENV patching (U-Boot `env_import_redund()` semantics):**
  - Validate redundant ENV copies (`0x4E000` and `0x4F000`): succeed if at least one copy passes CRC32 (warning if the secondary copy is stale/corrupt), and select the active copy using U-Boot's rolling 8-bit serial counter (`flag0 == flag1` → copy 0; `255` vs `0` wraparound → copy 1; else higher `uint8_t` flag). Write both copies identically with `flag=0x00`.
  - Validate `bootargs=` appears exactly once, contains `init=/sbin/init` (or a recognized L0 hook vN for idempotency) once, and preserves `mtdparts=`.
  - Verify `mtd0[0x40000..0x4DFFF]` stays byte-identical before and after block-4 write.
  - Factory RAM unlock (`mma_heap` `0x1800000` → `0x800000`) is **only** applied when `--unlock-ram` is explicitly selected (Decision 3).
  - Move `phase3a`/`phase3b`/`phase4-*` profiles out of the user installer into `scripts/dev/`.

### L1: `stage1` Boot Selector (`/data/tc002/stage1`, Stock Kernel Only)
`stage1` has zero payload-specific logic and never mounts payload ext4, applies OTAs, or calls `pivot_root`. Sequence:
1. **Early VFS mount & hard `softboot=1` guard (`C1`):** Mount `/proc`, `/sys`, and `/tmp` (`tmpfs`) first (except when `--probe`, which exits `0` immediately). Parse `/proc/cmdline` with exact space-delimited token matching (not `strstr`). **Fail closed:** if `/proc/cmdline` cannot be read OR `softboot=1` is present, call `fail_safe_exit()` immediately (log to `/dev/kmsg` only — do not attempt stick/FAT access yet, `sync()`, arm 1 s WDT via `/dev/mem` with `mknod("/tmp/mem", S_IFCHR|0600, makedev(1,1))` and `reboot(RB_AUTOBOOT)` fallback; never touch `/data` or exec NOR `/sbin/init`).
2. **Stick discovery (`D6`):** Enable USB host if needed (`soc:usbotg/usb_host`), scan `/sys/block/sd*` (partitions `sd*1`..`sd*4` or superfloppy) to find the FAT32 partition whose volume label is `TC002BOOT`, create device nodes in `/tmp/`, and mount `TC002BOOT` at `/mnt/usb1`.
3. **Manifest parsing (`D6`):** Read `tc002boot/manifest.txt`. Require `format=1` and reject unknown `format=` versions or missing required keys. Restrict all manifest relative paths (`kernel`, `dtb`, `initrd`, `loader`) strictly to `[A-Za-z0-9._/-]` relative to `tc002boot/` (rejecting `..`, leading `/`, quotes, whitespace, and NUL).
4. **Loader compatibility (`D5`):** Check running `uname()` (`utsname.version`) against `tc002boot/loader/loader.compat` using **verbatim trimmed-line matching** (do **not** treat `#` as a comment prefix — `#1624 SMP PREEMPT Wed May 27 13:08:02 UTC 2026` starts with `#`). On mismatch, log `LOADER_INCOMPATIBLE` to FAT + `/dev/kmsg` and fall back to Pure Factory.
5. **Integrity verification (`D6`):** Verify SHA-256 of `loader`, `kernel`, optional `dtb`, and optional `initrd` against `manifest.txt` before proceeding.
6. **Durable state machine (`D10`) & RO remount:** Manage `tc002boot/state.txt` (`attempts=`, `last=`) and optional `tc002boot/boot.once`:
   - If `boot.once` exists: `unlink()`, `fsync()` parent dir, and run one trial without incrementing `attempts` (still enforces WDT <= 45 s).
   - Else read `attempts` (default `0`) and `max_attempts` (default `2`):
     - If `attempts >= max_attempts`: write `last=giveup` (`fsync`), unmount FAT, and fall back to Pure Factory.
     - Else increment `attempts`, write `state.txt` (`attempts=N+1`, `last=booting`), `fsync()` file + parent dir, `umount("/mnt/usb1")`, `sync()`, and **immediately remount `TC002BOOT` at `/mnt/usb1` with `MS_RDONLY`** so `tc002-softboot.ko` can read payload files from the VFS cleanly.
7. **Platform-enforced cmdline (`C2`, `M9`):** Reject any `manifest.txt` `cmdline` containing `--`, `cmdlinepart.`, `mtdparts=`, `softboot=`, `panic=`, or control characters. Derive `mtdparts=…` dynamically from the running stock `/proc/cmdline` (failing closed to Factory if missing) and append `ro` idempotently to every partition. **Prepend** enforced tokens before the manifest `cmdline` and write the result to `/tmp/stage1.cmdline`:
   - `softboot=1 <stock mtdparts with ro on every partition> panic=5 tc002.attempt=<N> <manifest cmdline>`
8. **Softboot launch (`M2`):** Clamp `wdt` to `10..45` (default `45`) and invoke `SYS_init_module` on the verified `tc002-softboot-<build>.ko` passing `image_path`, `image_sha256`, `cmdline_path=/tmp/stage1.cmdline`, optional `dtb_path`/`dtb_sha256`, optional `initrd_path`/`initrd_sha256`, `kernel_addr`, `dtb_addr`, `initrd_addr`, and `wdt_sec`.
9. **Clean factory fallback:** On any failure in steps 2–8, write diagnostics to FAT (remounting RW briefly if needed, or via `/dev/kmsg`), unmount `/mnt/usb1`, `/tmp`, `/sys`, `/proc`, and `/data`, and `execv("/sbin/init", ...)`.

### L2: Softboot Loader (`tc002-softboot-<stockbuild>.ko`)
- Built per known stock kernel build (initially `#1624`, matched by `#1624 SMP PREEMPT Wed May 27 13:08:02 UTC 2026`), distributed alongside `loader.compat` in `tc002boot/loader/`.
- **Payload interface contract (kernel-version agnostic):**
  - Accepts uncompressed ARM `Image` **or** compressed `zImage` (magic `0x016F2818` at `+0x24`).
  - Optional `dtb_path`: passes `r2 = <DTB PA>` via staging slot; patches `/chosen` using kernel `lib/fdt*.c` (`CONFIG_LIBFDT=y`, not a hand-rolled FDT mutator) and stages DTBs in safe high pages (avoiding the small ATAG buffer). Otherwise builds ATAGs (`ATAG_CORE`, `ATAG_CMDLINE`, optional `ATAG_INITRD2`).
  - Optional `initrd_path`: injects `ATAG_INITRD2` (ATAG boot) or patches `chosen/linux,initrd-start` & `chosen/linux,initrd-end` (DT boot). The reference 4.9.84 payload standardizes on compressed **`zImage` with appended DTB** (~2 MiB staging footprint + standard ARM `atags_to_fdt()` for `ATAG_INITRD2`, maximizing adaptability across stock TC002 builds), while `L2` retains uncompressed `Image` and external `board.dtb` (`libfdt`) support for future payloads.
  - **Source-vs-destination non-overlap & staging layout:** Exclude **all** active destination intervals (`[kernel_addr, kernel_end)`, `[dtb_addr, dtb_end)`, `[initrd_addr, initrd_end)`, `[ATAG_LOAD_PA, ATAG_END)`) from accepted `alloc_page()` source pages; coalesce contiguous physical page runs into merged `copy_desc` entries; relocate `ATAG_OFF` to `0xE000` (giving `0xC000` bytes = 4,096 descriptors) guarded by `BUILD_BUG_ON`; update `softboot_tramp.S` to read `r2`/`r3` from staging slots (`0x23FE1F0C`/`0x23FE1F10`).
  - **TOCTOU closure:** Pass `image_sha256` (and optional `dtb_sha256`/`initrd_sha256`) from `stage1` so `tc002-softboot.ko` verifies SHA-256 over the exact bytes staged into high pages.
- **Safety fixes from Review 1:**
  - Refuse `init_module` with `-EPERM` if `saved_command_line` contains `softboot=1` (space-tokenized, `M3`).
  - Clamp `wdt_sec` to `10..45` (`M2`) and arm SoC hardware WDT **before** `kernel_restart_prepare()` (`M4`).
  - Remove duplicate `device_shutdown()` call (`M4`) and dead `RAMLOG_PA` ioremap/writes (#5a).
  - On CPU1 park timeout, arm WDT for 1 s and spin instead of jumping into overwritten memory (`M4`).

### L3: Payload Contract (Separate Custom-Kernel Project)
The dual-boot platform requires every payload (`4.9.84`, `5.x`, `6.x`, etc.) to uphold this contract:
1. **Never invoke L0 NOR hook:** Payload `cmdline` specifies its own `root=`/`init=` (recommended: `initramfs` with `CONFIG_BLK_DEV_INITRD=y` and `CONFIG_RD_GZIP=y`).
2. **NOR strictly read-only:**
   - Vendor kernels inherit `mtdparts=…ro` enforced by `L1`. (Verify `libawtrix-loader.so` never opens `/dev/mtd*` `O_RDWR`.)
   - Mainline-DT kernels must declare all SPI-NOR partitions `read-only` in their DTB.
3. **Self-contained overlay rootfs (`D4`):** Unpack project-only `overlay.tar.gz` from `p1` into `tmpfs` before unmounting `p1` (or bundle inside `initrd.cpio.gz`), apply `init.rc`/`ssd_init.sh` edits via `awk`, and mount `overlayfs` with `lowerdir=/mnt/ovl:/mnt/mtd2,upperdir=/mnt/rw/upper,workdir=/mnt/rw/work` on writable `tmpfs` (preserving `/etc/usb-booted`). Ships zero proprietary Ulanzi binaries and avoids `CONFIG_BLK_DEV_LOOP` conflicts with stock `loop.ko`.
4. **Full-capacity storage provisioning & seeding (Decision 4):** On first boot, `initramfs` detects `TC002BOOT`, unpacks `overlay.tar.gz`, unmounts `p1`, safely creates/retries MBR `p2` (`0xDA` → `0x83`, `end_lba <= 0xFFFFFFFE`) across remaining sectors, formats `ext4` while petting WDT, seeds initial Wi-Fi/settings from RO-mounted NOR `mtd:data` (`MS_RDONLY`), writes `.tc002data-ready`, and mounts `p2` onto `/data`.
5. **Verified health confirmation (`H4`, `M5`):** Bundle `tc002-ramlog-tool` and Dropbear inside the overlay/payload rootfs. Health checks validate base first-boot services (`ext4` `/data` + `.tc002data-ready` + Dropbear + `awtrix-tc002d` `/api/v1/device` if installed, else base UI/init):
   - Disarm WDT in strict order: kick (`WDT_CLR=1`) → `L=0` → `H=0` → readback verify `L==0 && H==0`.
   - **Only if readback succeeds**, update `state.txt` (`attempts=0`, `last=ok`, `fsync`): check `/proc/mounts` first and reuse `vold`'s existing `TC002BOOT` mountpoint when present; only mount/unmount privately if unmounted.
6. **Custom-kernel hygiene (Review 1):** Lock `oflash_read`/`oflash_write`/`oflash_llseek` under `ctx->lock` and return `-ENODEV` in unused `oflash_mmap` (`M6`), synchronize `oflash` QSPI OTP/UID reads with `mtd_serflash` (`Low`), lock `zkswe_net_pm` `wifi_state` (`Low`), add valid `BUILD_BUG_ON` stock ABI guards (`M7`), fix `zkswe_ssd_knob` IRQ detent loss (`M10`), pin Docker build image digests, drop `nandwrite` from busybox, and gate `--alias-test`/`--reboot-wdt` behind `--dev`.

### USB Stick Layout & `manifest.txt` / `state.txt` Schema
Primary distribution: flashable `tc002-usb-boot.img.xz` containing **Partition 1 (`p1`, 512 MiB FAT32, label `TC002BOOT`)** + unallocated tail (auto-converted into **`p2` `TC002DATA` `ext4`** on first boot).

```text
TC002BOOT/ (p1: 512 MiB FAT32)
  tc002boot/
    manifest.txt                     # format=1, all paths relative to tc002boot/
    state.txt                        # attempts=0, last=ok|booting|giveup
    boot.once                        # optional one-shot trial flag (deleted before launch)
    loader/
      tc002-softboot-1624.ko
      loader.compat                  # verbatim uname -v match lines (no # comments)
    payload/<name>/
      zImage (or Image)
      initrd.cpio.gz                 # initramfs (recommended)
      board.dtb                      # optional
      overlay.tar.gz                 # project-only overlay unpacked to tmpfs over RO mtdblock2
    logs/
      stage1.log
```

`manifest.txt` (flat `key=value`, parsed by ~200 lines of C in `stage1`):
```ini
format=1
payload=custom-4.9.84-r17
kernel=payload/custom-4.9.84-r17/zImage
kernel_sha256=<hex>
dtb=
dtb_sha256=
initrd=payload/custom-4.9.84-r17/initrd.cpio.gz
initrd_sha256=<hex>
loader=loader/tc002-softboot-1624.ko
loader_sha256=<hex>
kernel_addr=0x20008000
dtb_addr=0x21f00000
initrd_addr=0x22000000
cmdline=console=ttyS0,115200 LX_MEM=0x3FE0000 mma_heap=mma_heap_name0,miu=0,sz=0x800000 cma=2M highres=on mmap_reserved=fb,miu=0,sz=0x300000,max_start_off=0x3300000,max_end_off=0x3600000 loglevel=0
wdt=45
max_attempts=2
```
*(Note: `stage1` rejects `--`/`cmdlinepart.`/`mtdparts=`/`softboot=`/`panic=` in `manifest.txt` and always **prepends** `softboot=1 <stock mtdparts with ro> panic=5 tc002.attempt=N`.)*

---

## 4. Device Tool & Go Host Tool Specification

### Device Binary (`tc002-dualboot`, static ARMv7 musl)
Embedded inside the Go host tool and always staged via `/tmp/tc002-dualboot` (default MTD path `/dev/mtd/mtd0`, fallback `/dev/mtd0`):
- `status [--json]`: outputs machine-readable JSON (`state`, `hook_version`, `softboot`, `ram_unlocked`, `mtd0_sha256`, `uboot_sha256`, `stage1_sha256`, `uname_v`, `device_id`) and human-readable status (`factory`, `installed`, `foreign-env`, `unknown`).
- `plan [--json] [--unlock-ram | --keep-ram]` **(default dry run)**: parses live `mtd0` structurally, outputs `bootargs` diff, verifies `0x40000..0x4DFFF` invariance, and computes target SHA-256 without writing flash.
- `install [--unlock-ram] --i-accept-uboot-erase-window`: writes block 4 once (with immediate in-process `mlock()` rollback if `readback != expected && readback != cur_mtd0`), reads back full `mtd0`, and verifies SHA-256.
- `upgrade-stage1 --src <path> --sha256 <hex>`: copies staged binary to `/data/tc002/stage1.new`, `fsync`s, checks SHA-256, sets `0755`, runs `/data/tc002/stage1.new --probe` **before** `rename()` + `fsync(dir_fd)` with **zero `mtd0` writes** (`D1`, `H2`).
- `ram-unlock --enable|--disable --i-accept-uboot-erase-window`: toggles factory-mode `mma_heap` (`0x1800000` ↔ `0x800000`) independently of dual-boot installation (`D8`, Decision 3), with the same in-process `mlock()` rollback protection.
- `uninstall --backup <backup-mtd0> --i-accept-uboot-erase-window`: restores block 4 byte-for-byte from backup (`restore-block4` validation) and removes `/data/tc002/`.
- `restore-block4 --backup <backup-mtd0> --i-accept-uboot-erase-window`: `H1` recovery mode — refuses `softboot=1`, verifies blocks 0–3 match backup byte-for-byte, validates backup block-4 ENV CRC32/`mtdparts=`/non-empty U-Boot tail, writes `backup[0x40000:0x50000]`, and verifies full 320 KiB SHA-256.
- `ramlog-dump`: reads persistent ramlog buffer for post-crash diagnostics from Factory Mode.

### Safe Install Order (Host → Device)
1. **Pre-flight (`status`):** Refuse if `softboot=1`, `foreign-env`, or `unknown`. Confirm mains/dock power (`C3`).
2. **Verified Per-Unit Backup (`H3`, `D12`):** Stream `mtd0`–`mtd5` via `exec:` (with automatic 512 KiB `dd` + `sync:RECV` fallback on legacy `adbd`; never copying multi-MB partitions into `/tmp` at once). Verify every partition's exact byte count against `/proc/mtd` and write `SHA256SUMS.txt` into the OS user data directory:
   - Windows: `%APPDATA%\tc002-tool\backups\<device-id>-<timestamp>\`
   - macOS: `~/Library/Application Support/tc002-tool/backups/<device-id>-<timestamp>/`
   - Linux: `~/.local/share/tc002-tool/backups/<device-id>-<timestamp>/`
   Warn the user that backups are unit-specific and sensitive.
3. **Stage 1 Atomic Install (`H2`):** Push `tc002-dualboot` and `stage1` to `/tmp/` (never straight onto JFFS2 `/data`), verify SHA-256 on-device, and invoke `/tmp/tc002-dualboot upgrade-stage1 --src /tmp/stage1 --sha256 <hex>` (`--probe` runs before `rename`).
4. **Minimal-Window Block-4 Patch (`C3`, `H1`):** Run `plan`, require `--i-accept-uboot-erase-window` (GUI confirmation dialog), execute `install` (which performs immediate in-process `mlock()` rollback on partial write). If `tc002-dualboot` still exits non-zero with a corrupted flash state while ADB is live, run `restore-block4` from the backed-up `mtd0`.
5. **Post-Reboot Verification (`D12`):** Reboot into Factory Mode, reconnect over ADB, and verify `status` reports `state == "installed"` and `stage1` ran cleanly.

---

## 5. Migration Plan & Cleanup

| Current Artifact / Behaviour | Finalized Action |
|---|---|
| `phase3a`/`3b`/`phase4-*` profiles & hardcoded `STOCK_*` constants in [build-tc002-env.py](../scripts/build-tc002-env.py) | Move to `scripts/dev/`. Replace in user tool with structural ENV validation + patching. |
| OTA, `/data` premount, `MS_MOVE`, `pivot_root`, stock+USB fallback in [tc002-usb-init.c](../scripts/tc002-usb-init.c) | Retire to `scripts/dev/` / remove from active flow. `stage1` + payload `initramfs` take over; fallback is always Pure Factory (Decision 2). |
| `tc002-mtd-write-block.c` hardcoded `STOCK_MTDPARTS` flasher | Superseded by `tc002-dualboot` (`restore-block4` + structural ENV); retire in Phase 6 cleanup. |
| `softboot.once`/`auto`/`fail`/`wdt` files | Replace with `manifest.txt`, `state.txt`, and `boot.once`. |
| `build-tc002-usb-phase1.sh` repacking `mtd2-rootfs.bin` | Replace with project-only `overlay.tar.gz` + runtime `awk` patching over RO `mtdblock2` (`D4`); retire legacy script in Phase 6. |
| 3-partition `fdisk` + `dd` + host `mke2fs` in [tc002-brand-new-dualboot-guide.md](tc002-brand-new-dualboot-guide.md) & [tc002-deploy.md](tc002-deploy.md) | Replace with flashable `tc002-usb-boot.img.xz` (1 FAT32 partition `TC002BOOT`) + first-boot `initramfs` auto-`p2` provisioning (Decision 4). |
| `tc002-dualboot-install.sh` | Replace with Go CLI (`tc002-tool`) + device binary (`tc002-dualboot`); keep bash script only as a thin developer convenience wrapper if needed. |

### Phased Rollout
1. **Phase 1 — Device Tool & Structural ENV Engine (`tc002-dualboot`):** Implement `status`, `plan`, `install`, `upgrade-stage1`, `ram-unlock`, `uninstall`, `restore-block4`, and `ramlog-dump`.
2. **Phase 2 — `stage1` Boot Selector (`tc002-stage1`):** Implement `--probe`, early VFS mounts, hard `softboot=1` guard, `TC002BOOT` label scan, `manifest.txt` + `loader.compat` + SHA-256 verification, durable `state.txt` + RO remount, prepended enforced cmdline args, and WDT clamping.
3. **Phase 3 — Softboot Loader v2 (`tc002-softboot.ko`):** Implement `softboot=1` refusal, early WDT arming, CPU1 timeout reset, source-vs-destination non-overlap + relocated `ATAG_OFF`, SHA-256 verification, `zImage`/`Image` + `libfdt` DTB/initrd support, and `#1624` `loader.compat`.
4. **Phase 4 — Payload `initramfs`, Overlay Rootfs & Flashable `.img`:** Build `tc002-usb-boot.img.xz`, hardened first-boot `p2` auto-provisioning (`0xDA` → `0x83`, RO NOR seeding), `overlay.tar.gz` over RO `mtdblock2`, verified WDT disarm + `vold` coordination, and Review 1 custom-kernel fixes.
5. **Phase 5 — Go Host CLI (`tc002-tool`) & CI Releases:** Implement pure-Go ADB-over-TCP (`exec:` + bounded `dd` fallback), GUI-ready `internal/installer`, embedded ARMv7 assets, and cross-platform CI builds (enabling future `cmd/tc002-gui`).
6. **Phase 6 — Live Hardware Validation, Migration Cleanup & Docs Update:** Execute hardware verification suite on the TC002, retire legacy scripts to `scripts/dev/`, and update [tc002-brand-new-dualboot-guide.md](tc002-brand-new-dualboot-guide.md), [tc002-custom-kernel-dualboot.md](tc002-custom-kernel-dualboot.md), and [tc002-deploy.md](tc002-deploy.md).

### Planned Follow-Ups
- **Interactive USB Payload Selector & Downloader in `tc002-tool`:** During USB preparation/flashing, prompt the user whether to download and install the latest **AWTRIX NG** release (or future OS payload options) directly onto the USB drive's `/data` (`TC002DATA`) partition alongside the base `tc002-usb-boot.img.xz` system image.
- **Native SSH Transport in `tc002-tool` (`cmd/tc002-gui`):** Add Dropbear SSH transport alongside stock `:5555` Wi-Fi ADB so AWTRIX NG users can push USB payload updates over Wi-Fi without plugging in USB.

---

## 6. Verification & CI Test Matrix

- **ENV Patcher Fixtures (Go/device unit tests):**
  - Stock factory `mtd0` (both default factory RAM and `--unlock-ram`), verifying split-placement (`mtdparts=` precedes ` -- -c `, zero `=` in tail, `len < 900`).
  - Already-installed ENV (idempotent no-op / clean `status`).
  - Post-`saveenv` ENV (rolling `0..255` serial flags including wraparound and single-valid-copy recovery).
  - Extra U-Boot environment keys, different `mma_heap` values, missing `init=`, and unknown/foreign U-Boot binaries (must fail closed).
  - `restore-block4` with arbitrarily corrupted block 4 + intact blocks 0–3 (must succeed only with valid backup block 4); corrupted blocks 0–3 or corrupt backup block 4 (must refuse).
- **`stage1` Under ARMv7 Emulation (`TC002_ROOT=` test harness):**
  - Multi-disk enumeration (`sda` wrong disk, `sdb1` labeled `TC002BOOT`).
  - Missing/corrupt `manifest.txt`, unknown `format=2`, disallowed chars/quotes/`..` in paths, `--`/`cmdlinepart.`/`mtdparts=` injection in cmdline, SHA-256 mismatch on kernel/loader/initrd/DTB.
  - Verbatim `loader.compat` match (including leading `#`) vs `LOADER_INCOMPATIBLE` fallback.
  - `state.txt` transitions (`0 -> 1 -> 2 -> giveup`), `boot.once` deletion before boot, WDT clamping (`<10` → `10`, `>45` → `45`, default `45`), and RO remount before `init_module`.
  - `softboot=1` present or `/proc/cmdline` unreadable → `fail_safe_exit()` without touching `/data` (`softboot=10` / `nosoftboot=1` must not trigger).
- **Softboot Loader v2 & Stock `mma_heap` Headroom Tests:**
  - Unit tests verifying source-vs-destination non-overlap across `kernel`/`dtb`/`initrd`/`ATAG`, descriptor coalescing/bounds, `zImage` + `Image` detection, and FDT `/chosen` patching.
  - Hardware test confirming `tc002-softboot.ko` allocates sufficient non-overlapping high pages when factory U-Boot runs with unmodified `mma_heap=0x1800000`.
- **First-Boot `p2` Auto-Provisioning Tests (Linux/ARMv7 + sparse disk images):**
  - 8 GB, 32 GB, and 128 GB sparse disk images flashed with 512 MiB `p1`: verify `p1` unmounts before `BLKRRPART`, `p2` spans 100% of remaining sectors (1 MiB aligned, capped `<= 0xFFFFFFFE`), `mke2fs` succeeds within WDT budget, and `.tc002data-ready` + `0x83` type flip complete.
  - Interrupted `mke2fs` simulation (`0xDA` retry succeeds cleanly) vs pre-existing `.tc002data-ready` (preserved) vs foreign `p2` / GPT `0xEE` (refuses wipe).
  - Full-disk manual FAT32 stick (zero tail space): verify clean `NO_DATA_PARTITION` failure pointing to `tc002-usb-boot.img.xz` (no `data.img` loop fallback).
- **Live Hardware Fault Injection:**
  - Pull USB stick during `stage1` steps, fill FAT partition, corrupt kernel/loader/manifest, trigger payload hang/panic, omit confirm script, cut power during `state.txt` write, and audit `libawtrix-loader.so` under `mtdparts …ro` (`-EACCES` check).
- **Go Host CLI Matrix:**
  - Wi-Fi ADB (`:5555`) tests on Windows 11, macOS (`arm64` & `amd64`), and Ubuntu (`amd64`): verify `exec:` and bounded-`dd` fallback backup byte/SHA fidelity, CRLF handling, `/tmp/` staging, and `restore-block4` recovery.
