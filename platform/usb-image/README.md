# `usb-image`

Build pipeline, initramfs, rootfs overlay, and test suites for the flashable **`tc002-usb-boot.img.xz`** USB drive image used by the Ulanzi TC002 dual-boot platform.

## What It Produces

Running `build-usb-image.sh` outputs the following artifacts (default: `../../build/usb-image/`):

| Artifact | Description |
| :--- | :--- |
| `tc002-usb-boot.img` / `.xz` | 512 MiB (default) 1-partition MBR disk image with a FAT32 `p1` labeled `TC002BOOT` (`type=0x0c`, starting at sector `2048`) and zeroed `p2`–`p4`. |
| `initrd.cpio.gz` | Static ARMv7 musl initramfs (BusyBox without `nandwrite`, `mke2fs`, `mbr-add-p2`, `tc002-ovl-opaque`, `tc002-ramlog-tool`, `tc002-awup-unpack`, `tc002-provision`, `tc002-rootfs`). |
| `overlay.tar.gz` | Project-only rootfs overlay unpacked into tmpfs on boot (runtime scripts, `tc002-stage1`, `tc002-ramlog-tool`, BusyBox without `nandwrite`, self-contained musl Dropbear SSH wrapper, and optional kernel modules). |
| `manifest.txt` | `format=1` boot manifest with relative paths under `tc002boot/`, SHA-256 digests, load addresses, unlocked `mma_heap` cmdline, `wdt=45`, and `max_attempts=2`. |
| `SHA256SUMS.txt` | SHA-256 checksums for all generated artifacts. |

On first boot on the clock, the initramfs auto-provisions partition 2 (`TC002DATA`, Linux `4.9.84`-safe `ext4`) across the remaining drive capacity using a crash-safe `0xDA` staging → `mke2fs` → `.tc002data-ready` → `0x83` finalization flow, then applies any apps, Wi-Fi credentials, SSH keys, or rootfs mode staged by `tc002-tool setup`.

## Directory Layout

```text
platform/usb-image/
├── Dockerfile.imgbuild        # Pinned 2-stage builder (ARMv7 Alpine tools + Debian assembly)
├── build-usb-image.sh         # Main build script (cross-compile + container image assembly)
├── initramfs/
│   ├── init                   # PID 1 initramfs script (USB discovery, p2 provision, overlayfs switch_root)
│   ├── mbr-add-p2.c           # Static ARMv7 MBR p2 provisioner (1 MiB aligned, <= 0xFFFFFFFE LBA)
│   ├── tc002-ovl-opaque.c     # Clears trusted.overlay.opaque xattr so user dirs never shadow project files
│   ├── tc002-provision        # Applies staged packages/config (schema tc002-provision/2..6)
│   └── tc002-rootfs           # Manages Clean vs. Persistent overlayfs '/' mode and reset/safe-boot markers
├── overlay/
│   ├── etc/
│   │   ├── usb-booted         # Marker file indicating USB Linux mode
│   │   └── otg_role_usb_device
│   └── usr/local/
│       ├── bin/               # tc002-softboot-confirm.sh, tc002-usb-awtrix.sh, tc002-mcu-report.sh,
│       │                      # tc002-ssh-keysave, tc002-ssh-diag, tc002-rootfs-notice
│       ├── lib/tc002/         # awtrix-tc002-flash
│       └── share/tc002/       # rc.patch.awk
└── tests/
    ├── test-p2-provision.sh   # Sparse-image MBR/ext4 p2 provisioning & artifact hygiene tests
    ├── test-provision.sh      # BusyBox ash tests for tc002-provision + shell syntax checks
    └── test-rootfs.sh         # BusyBox ash tests for tc002-rootfs and persistent rootfs markers
```

## Safety & Hygiene Invariants

- **No `nandwrite`:** Both `initrd.cpio.gz` and `overlay.tar.gz` explicitly exclude BusyBox's `nandwrite` applet, and `init` reads internal NOR `mtd:data` strictly read-only.
- **Safe MBR `p2` provisioning:** `mbr-add-p2` enforces 1 MiB alignment, a ≥ 256 MiB minimum size, caps `end_lba <= 0xFFFFFFFE` (preventing 32-bit `sector_t` overflow on > 2 TiB drives), and refuses GPT (`0xEE`) or foreign `p2` partitions.
- **Persistent rootfs precedence:** `tc002-rootfs` + `tc002-ovl-opaque` ensure project-owned files always take precedence over user edits in persistent `/` mode.
- **Self-contained Dropbear:** Bundled with its own musl dynamic loader under `/usr/local/lib/dropbear/` so it never conflicts with stock `/lib`.

## Building

Requires `zig`, `docker`, `python3`, and `file`.

```sh
./build-usb-image.sh \
  --kernel /path/to/zImage \
  --loader /path/to/tc002-softboot-1624.ko \
  [--dtb /path/to/tc002.dtb] \
  [--loader-compat /path/to/loader.compat] \
  [--modules-tar /path/to/modules-custom.tar.gz] \
  [--payload-name custom-4.9.84-r18] \
  [--out-dir ../../build/usb-image] \
  [--img-size-mib 512] \
  [--skip-xz]
```

Pass `--test-stub-loader` instead of `--loader` for local packaging tests without a compiled softboot `.ko`.

## Testing

All test suites run in Docker containers without requiring a physical TC002 or loop-mount privileges (`test-p2-provision.sh` also uses `zig` to compile `mbr-add-p2`):

```sh
# 1. Provisioner tests (tc002-provision + shell syntax checks)
./tests/test-provision.sh

# 2. Rootfs mode tests (Clean / Persistent / safe-boot / reset / resume)
./tests/test-rootfs.sh

# 3. Sparse-image p2 provisioning (8 GB, 32 GB, 128 GB, 3 TiB, retry, GPT/foreign refusal) & hygiene
./tests/test-p2-provision.sh [built-usb-image-out-dir]
```

## Related Documentation

- [USB Provisioning Contract](../../docs/tc002-usb-provision-contract.md) — Schema `tc002-provision/6`, host-to-device staging layout, and `result.txt` format.
- [Custom Linux `4.9.84` Kernel](../../docs/tc002-custom-kernel-dualboot.md) — Kernel build, appended DTB, and driver details.
- [Platform Design](../../docs/tc002-dualboot-platform-design.md) — End-to-end dual-boot architecture.
- [`tc002-stage1`](../tc002-stage1/README.md) — Boot selector that verifies `manifest.txt` and softboots the payload from `TC002BOOT`.
