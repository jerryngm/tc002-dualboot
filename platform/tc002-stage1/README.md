# `tc002-stage1`

Static ARMv7 PID 1 boot selector and `:8088` boot-switcher web server for the Ulanzi TC002 Pixbar. It is cross-compiled with `zig cc` (`arm-linux-musleabihf`, `-static -Wl,--gc-sections -s`, size budget **≤ 128 KB** / `131072` bytes), embedded into [`tc002-tool`](../../host/tc002-tool/README.md), and installed on the clock at `/data/tc002/stage1`.

## Boot Sequence (PID 1)

When U-Boot boots the stock kernel with the Level-0 `bootargs` hook installed, the init wrapper mounts `/data`, runs `/data/tc002/stage1 --probe`, and `exec`s `/data/tc002/stage1` as PID 1:

1. **Early VFS & fail-closed `softboot=1` guard:** Mounts `/proc`, `/sys`, and `/tmp`, then reads `/proc/cmdline`. If `softboot=1` is present or `/proc/cmdline` is unreadable, it logs only to `/dev/kmsg`, arms a 1-second hardware watchdog reset, and reboots — never touching `/data`, USB, or `/sbin/init`.
2. **USB discovery:** Enables USB host mode (`/sys/bus/platform/devices/soc:usbotg/usb_host`) and scans `/sys/block/sd*` for up to 6 seconds for a FAT partition labeled `TC002BOOT`, mounting it at `/mnt/usb1`. If no `TC002BOOT` drive is found, it unmounts cleanly and `execv("/sbin/init")`s into stock Ulanzi OS.
3. **Stock-mode switcher handoff:** If the boot switcher is set to Stock mode, `stage1` copies itself into an anonymous `memfd_create` image, spawns `--stock-web` on port `8088` (releasing `/data` so stock init can mount it cleanly), and hands off to `/sbin/init`.
4. **Manifest & integrity checks:** Parses `tc002boot/manifest.txt` (`format=1`), matches `uname().version` verbatim against `tc002boot/loader/loader.compat` (preserving leading `#`), and verifies SHA-256 digests of the softboot loader `.ko` (read in-memory, ≤ 2 MiB), kernel, and optional DTB/initrd.
5. **Enforced kernel command line:** Extracts live `mtdparts=` from `/proc/cmdline`, appends `ro` to every partition descriptor, prepends `softboot=1 <mtdparts_ro> panic=5 tc002.attempt=<N>`, and rejects unsafe tokens (`--`, `cmdlinepart.`, `mtdparts=`, `softboot=`, `panic=`) from `manifest.txt`.
6. **Attempt accounting & trial boot:** Atomically consumes `tc002boot/boot.once` if present; otherwise increments `attempts` in `tc002boot/state.txt` up to `max_attempts` (default `2`), writing `giveup` and falling back to stock if exceeded.
7. **Read-only remount & softboot handoff:** Flushes `tc002boot/logs/stage1.log`, executes the clean RO remount (`umount` → `sync` → `mount MS_RDONLY`), writes `/tmp/stage1.cmdline`, clamps the watchdog timeout to `10–45 s` (default `45 s`), and invokes `SYS_init_module` on the softboot loader `.ko`.
8. **Clean fallback:** On any failure after step 1, flushes logs if possible, unmounts `/mnt/usb1`, `/tmp`, `/sys`, `/proc`, and `/data` in order, and `execv("/sbin/init")`.

## CLI Modes

| Invocation | Description |
| :--- | :--- |
| `tc002-stage1` | PID 1 boot selector (normal boot path). |
| `tc002-stage1 --probe` | Fast self-check (WDT clamping, cmdline token check, manifest path validation, SHA-256) with no mounts or disk I/O. Called by the L0 hook and `tc002-dualboot upgrade-stage1`. |
| `tc002-stage1 --web [port]` | Run the HTTP boot-switcher UI (default port `8088`) to switch between installed USB apps (`awtrix`, `atomicstack`, `stock`) and Stock mode. |
| `tc002-stage1 --stock-web` | Internal `memfd`-launched mode used when booting Stock OS with the USB drive attached. |
| `tc002-stage1 --set-password` | Read a password from stdin and update the salted credential record on `TC002BOOT`. |

## Source Layout

| File | Purpose |
| :--- | :--- |
| `main.c` | CLI dispatch, `--probe` self-check, PID 1 boot pipeline, `fail_safe_exit`, and `fallback_factory`. |
| `cmdline.c` / `cmdline.h` | `/proc/cmdline` parsing, `softboot=1` guard, `mtdparts=` read-only rewriting, and enforced cmdline builder. |
| `stick.c` / `stick.h` | USB host activation, `/sys/block/sd*` scanning, FAT volume label reader (`TC002BOOT`), mount/unmount and RO remount helpers. |
| `manifest.c` / `manifest.h` | Strict `manifest.txt` parser, relative-path sanitizer, and verbatim `loader.compat` matcher. |
| `state.c` / `state.h` | Durable `state.txt` updates, atomic `boot.once` consumption, `/dev/kmsg` logging, and `logs/stage1.log` flushing. |
| `wdt.c` / `wdt.h` | SigmaStar SSD210/Pioneer3 hardware watchdog clamping (`10–45 s`) and 1-second fail-safe reboot via `/dev/mem` (`0x1F006000`). |
| `switcher.c` / `switcher.h` | Boot-mode and app selection state (`awtrix`, `atomicstack`, `stock`), salted password verification, and atomic text updates on `TC002BOOT`. |
| `switcher-handoff.c` | `memfd_create` self-copy and daemon handoff so `--stock-web` survives `/data` unmount before stock `/sbin/init`. |
| `web.c` | Minimal embedded HTTP server on `:8088` with session cookies, CSRF tokens, password enrollment/login, mode/app switching, status and diagnostics, and an experimental LED panel off/on control (USB boot only: freezes the processes holding `/dev/spidev0.0` and sends black frames; resumes after 12 hours). |
| `sha256.c` / `sha256.h` | Standalone SHA-256 implementation. |
| `tests/test_stage1.c` | Unit and integration test harness with syscall hooks (`TC002_STAGE1_TEST`, `TC002_SWITCHER_TEST`, `TC002_HANDOFF_TEST`). |

## Building & Testing

Requires `zig` (`zig cc`). Containerized ARMv7 and native-Linux handoff tests additionally require `docker`.

```sh
# Build static ARMv7 binary (tc002-stage1) and enforce <= 128 KB size limit
make all

# Build and run host unit tests
make test

# Run ARMv7 --probe and ARMv7 unit tests inside Docker (busybox:musl)
make test-arm

# Run full native-Linux tests including memfd switcher handoff (Docker, --network none)
make test-linux

# Remove build artifacts
make clean
```

> [!NOTE]
> `make test-linux` compiles for the Docker host's native Linux architecture so the kernel executes the `memfd_create` image directly — user-mode QEMU implements `execve` via its interpreter and cannot reproduce the kernel handoff.

## Related Documentation

- [Platform Design](../../docs/tc002-dualboot-platform-design.md) — Stage 1 contracts, fail-closed guards, and watchdog policy.
- [`tc002-dualboot`](../tc002-dualboot/README.md) — Installs and upgrades `/data/tc002/stage1` and patches `mtd0` to invoke it.
- [`usb-image`](../usb-image/README.md) — Builds the `TC002BOOT` USB image and `manifest.txt` consumed by `stage1`.
