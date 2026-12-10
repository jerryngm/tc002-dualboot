# `tc002-dualboot`

Static ARMv7 on-device flasher, U-Boot environment manager, and diagnostics binary for the Ulanzi TC002 Pixbar. It is cross-compiled with `zig cc` (`arm-linux-musleabihf`, `-static -s`, size budget **≤ 150 KB** / `153600` bytes) and embedded into [`tc002-tool`](../../host/tc002-tool/README.md) (`internal/assets`), which pushes and invokes it on the clock over ADB.

## Responsibilities

- **U-Boot environment management (`mtd0` block 4):** Inspects `mtd0` (`0x50000` bytes), plans and applies the Level-0 `bootargs` hook (which mounts `/data` and probes/execs `/data/tc002/stage1`), toggles the factory-mode +16 MB MMA heap RAM unlock, and restores `mtd0` block 4 from a per-unit backup.
- **Atomic `stage1` upgrades:** Installs `/data/tc002/stage1` by staging to `stage1.new`, verifying SHA-256, executing `stage1.new --probe`, and atomically renaming into place.
- **Internal `res` (`mtd3`) flashing:** Writes verified 8 MiB SquashFS images to `mtd3` block-by-block with readback verification and rollback, including a detached mode (`--detach`) that stops `zkdaemon` and `zkswe` and reboots after Wi-Fi drops.
- **Diagnostics & ADB transfer helpers:** Dumps the persistent RAM log (`ramlog-dump`) and performs bounded chunk reads into `/tmp/` (`read-chunk`) for legacy ADB fallback.

## Source Layout

| File | Purpose |
| :--- | :--- |
| `main.c` | CLI argument parsing, subcommand dispatch, `softboot=1` guard, `stage1` upgrade, detached `write-res`, and `read-chunk`. |
| `env.c` / `env.h` | `mtd0` layout constants, redundant U-Boot ENV (`ENV0`/`ENV1`) CRC32 selection, state classification (`factory`, `installed`, `foreign-env`, `unknown`), `bootargs` hook and MMA heap patching, and backup validation. |
| `mtd.c` / `mtd.h` | MTD character/file I/O, block-4 erase/write/readback with `mlock()`-backed rollback, `res` (`mtd3`) diff-only block writer, and fault-injection hooks for tests. |
| `ramlog.c` / `ramlog.h` | Reads the persistent RAM ring buffer (`0x23FE2000`, `0xE000` bytes, magic `0x52414D4C`) via `/dev/mem`. |
| `sha256.c` / `sha256.h` | Standalone SHA-256 implementation for buffer and file verification. |
| `tests/gen_fixtures.py` | Generates synthetic `mtd0` test fixtures (factory, installed, foreign, corrupt secondary ENV, etc.). |
| `tests/test_env.c` | Unit and CLI integration test suite covering ENV parsing, patching, rollback fault injection, `write-res`, and `upgrade-stage1`. |

## Flash Layout & Safety Guards

### `mtd0` (320 KiB, `0x50000` bytes)

```text
0x00000 ─────────────────────────────── 0x3FFFF   Blocks 0–3 (IPL / U-Boot) — NEVER modified
0x40000 ─────────────────────── 0x4DFFF           Block 4 U-Boot tail — preserved byte-for-byte
0x4E000 ─────────────── 0x4EFFF                   ENV0 (4 KiB, redundant copy 0)
0x4F000 ─────────────── 0x4FFFF                   ENV1 (4 KiB, redundant copy 1)
```

- **`softboot=1` refusal:** Mutating commands check `/proc/cmdline` for exact token `softboot=1` and fail closed if running under USB softboot (or if `/proc/cmdline` is unreadable for flash writes).
- **Explicit erase acknowledgment:** Any `mtd0` block 4 modification requires `--i-accept-uboot-erase-window`.
- **Backup restore guards (`restore-block4` / `uninstall`):** Refuses to write unless live `mtd0[0x00000..0x3FFFF]` matches the backup byte-for-byte and the backup's block 4 has a valid ENV CRC32, `mtdparts=`, and a non-empty U-Boot tail.
- **Readback & rollback:** `mtd_write_block4` and `mtd_write_res` verify flash contents after writing and attempt rollback from an `mlock()`-pinned copy on mismatch.
- **Exit codes for flash writes:** `0` (`MTD_OK`), `1` (`MTD_ERR_PREFLIGHT` — flash untouched or cleanly rolled back), `2` (`MTD_ERR_FLASH_CORRUPT` — write/verify failed and rollback failed or N/A).

### `res` (`mtd3`, 8 MiB, `0x800000` bytes)

- Validates SHA-256 and SquashFS little-endian magic (`hsqs`), pads the source file in place to 8 MiB with `0xFF`, and erases/programs only differing 64 KiB erase blocks.
- In `--detach` mode, forks into a new session (`setsid`), redirects stdio to `--log </data/...>`, preserves `ANDROID_PROPERTY_WORKSPACE` for `getprop`/`setprop`, stops `zkdaemon` first (preventing its recovery from wiping `/data`) and then `zkswe`, writes and verifies `mtd3`, logs `RES_WRITE_RESULT`, and reboots the clock.

## Usage

```sh
tc002-dualboot status [--json]
tc002-dualboot plan [--json] [--unlock-ram | --keep-ram]
tc002-dualboot install [--unlock-ram] --i-accept-uboot-erase-window
tc002-dualboot upgrade-stage1 --src <path> --sha256 <hex>
tc002-dualboot write-res --src <path> --sha256 <hex> \
  [--detach --log </data/...> [--reboot] [--stop-stock-ui [--ui-stop-timeout <s>]]]
tc002-dualboot res-digest
tc002-dualboot ram-unlock (--enable | --disable) --i-accept-uboot-erase-window
tc002-dualboot uninstall --backup <path> --i-accept-uboot-erase-window
tc002-dualboot restore-block4 --backup <path> --i-accept-uboot-erase-window
tc002-dualboot ramlog-dump
tc002-dualboot read-chunk --src <path> [--offset <bytes>] --len <bytes> --out </tmp/...>
```

### Global & Test Options

| Flag | Description |
| :--- | :--- |
| `--mtd0 <path>` | Override target MTD device/file (defaults to `/dev/mtd/mtd0`, fallback `/dev/mtd0`; for `write-res`/`res-digest`, overrides `mtd3`). |
| `--root <prefix>` | Path prefix for `/proc/cmdline`, `/data/tc002`, `/dev/mem`, `/dev/mtd*`, and test helper binaries under `<prefix>/bin/`. |

## Building & Testing

Requires `zig` (`zig cc`) and `python3` (for fixture generation). Running ARMv7 tests on a non-ARM host additionally requires `docker` with `linux/arm/v7` emulation.

```sh
# Build static ARMv7 binary (build/tc002-dualboot) and enforce <= 150 KB size budget
make all

# Build host binary (build/tc002-dualboot-host)
make host

# Generate fixtures and run host unit/integration tests
make test

# Run the test suite compiled for ARMv7 inside Docker (busybox:musl)
make test-armv7

# Remove build artifacts
make clean
```

## Related Documentation

- [Platform Design](../../docs/tc002-dualboot-platform-design.md) — Boot architecture, `mtd0` invariants, and safety model.
- [`tc002-tool` CLI Reference](../../host/tc002-tool/README.md) — Host tool that embeds and drives `tc002-dualboot`.
- [`tc002-stage1`](../tc002-stage1/README.md) — Boot selector binary installed via `upgrade-stage1`.
- [`tc002-res`](../tc002-res/README.md) — Reference builder and parity check for internal `res` (`mtd3`) images.
