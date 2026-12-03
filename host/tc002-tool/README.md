# `tc002-tool`

Single-binary, cross-platform Go host tool for the Ulanzi TC002 dual-boot platform (Windows, macOS, Linux) with **zero runtime dependencies** (Go stdlib only; no Android `platform-tools`, Python, `bash`, `nc`, or `shasum` required).

## Architecture (GUI-Ready)

- `internal/adb`: Pure-Go ADB-over-TCP (`:5555`) client negotiating `min(localMaxData, peerMaxData)` (including legacy 4 KiB `adbd`), probing `exec:` with automatic bounded 512 KiB `dd` + `sync:RECV` fallback, plus `shell:` (`; echo; echo RC=$?`) and `sync:` (`SEND`/`RECV`).
- `internal/backup`: OS-native user-data backup manager (`mtd0`–`mtd5` size verification against `/proc/mtd` + `SHA256SUMS.txt`).
- `internal/installer`: Headless, GUI-ready state machine (`Status`, `Plan`, `Backup`, `Install`, `UpgradeStage1`, `RamUnlock`, `Uninstall`, `RestoreBlock4`, `RamlogDump`) with zero `os.Stdout`/`os.Stdin`/`flag` dependencies so a future `cmd/tc002-gui` (Wails/Fyne) can import it directly.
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
tc002-tool status --host 192.168.1.50
tc002-tool plan --host 192.168.1.50 [--unlock-ram | --keep-ram]
tc002-tool install --host 192.168.1.50 [--unlock-ram]
tc002-tool upgrade-stage1 --host 192.168.1.50
tc002-tool ram-unlock --host 192.168.1.50 --enable
tc002-tool uninstall --host 192.168.1.50 --backup /path/to/mtd0-BOOT0.bin
tc002-tool restore-block4 --host 192.168.1.50 --backup /path/to/mtd0-BOOT0.bin
tc002-tool ramlog-dump --host 192.168.1.50
```

## Building & Testing

```sh
# Run unit tests in pinned golang:1.23-bookworm Docker container
make docker-test

# Embed real Phase 1 & Phase 2 static ARMv7 binaries before release builds
make embed-assets DUALBOOT_BIN=../../platform/tc002-dualboot/build/tc002-dualboot \
                  STAGE1_BIN=../../platform/tc002-stage1/build/tc002-stage1

# Cross-compile all 6 CGO_ENABLED=0 release targets
make docker-cross
```
