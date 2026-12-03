# Archived Legacy TC002 Dual-Boot Prototype Scripts (`scripts/dev/`)

> [!WARNING]
> **Retired developer prototypes — do not run on end-user hardware.**
> Production dual-boot installation, U-Boot ENV patching, `stage1` updates, and USB image builds are now handled by:
> - Host CLI: [`host/tc002-tool`](../../host/tc002-tool/README.md) (`tc002-tool`)
> - Device flasher & structural ENV engine: [`platform/tc002-dualboot`](../../platform/tc002-dualboot/)
> - NOR `stage1` boot selector: [`platform/tc002-stage1`](../../platform/tc002-stage1/)
> - Flashable USB boot image & `initramfs` builder: [`platform/usb-image/build-usb-image.sh`](../../platform/usb-image/build-usb-image.sh)
> - User setup guide: [`docs/tc002-brand-new-dualboot-guide.md`](../../docs/tc002-brand-new-dualboot-guide.md)

## Archived Files

- `build-tc002-env-dev.py` — Early hardcoded U-Boot ENV generator (`phase3a`, `phase3b`, `phase4-*`, `linux-usb-pivot` profiles). Superseded by structural ENV validation and split-placement patching in `platform/tc002-dualboot`.
- `tc002-mtd-write-block.c` — Early single-block MTD flasher with hardcoded `STOCK_MTDPARTS`. Superseded by `tc002-dualboot` (`install`, `ram-unlock`, `uninstall`, `restore-block4` with `mlock()` rollback).
- `tc002-usb-init.c` — Early monolithic PID-1 `pivot_root` + SquashFS OTA + hybrid stock-kernel fallback helper. Superseded by minimal fail-closed `tc002-stage1` + payload `initramfs`.
- `build-tc002-usb-phase1.sh` — Early `rootfs-usb.sqsh` repacker (`sda2` raw SquashFS). Superseded by project-only `overlay.tar.gz` over read-only NOR `mtdblock2` in `platform/usb-image/build-usb-image.sh`.
- `tc002-dualboot-install-legacy.sh` — Early macOS/Linux bash + Android `adb` installer wrapper. Superseded by the zero-dependency Go `tc002-tool` CLI.
