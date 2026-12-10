# `tc002-res`

Docker-based reference builder and parity verification scripts for building an internal **`res` (`mtd3`, 8 MiB)** SquashFS image containing the **Atomicstack** runtime for the Ulanzi TC002 Pixbar.

> [!IMPORTANT]
> **Per-unit images are private.** Built `res-atomicstack.bin` images include your clock's own stock `/res` partition contents — never redistribute them or commit them to git.

## Scripts

| Script | Purpose |
| :--- | :--- |
| `build-res-image.sh` | Reference image builder using Debian `squashfs-tools` (`unsquashfs` + `mksquashfs`). Follows upstream Atomicstack `runtime/tools/tc002-mkimage.sh` steps and outputs an `0xFF`-padded 8 MiB image ready for `tc002-dualboot write-res`. |
| `check-res-parity.sh` | Parity test verifying that the pure-Go in-memory builder (`tc002-tool internal build`) produces the exact same SquashFS tree, permissions, ownership, symlinks, and file digests as `build-res-image.sh`. |

## How `build-res-image.sh` Works

1. Validates that `<stock-res.bin>` is exactly `8388608` bytes (8 MiB), extracts it inside a pinned `debian:bookworm-slim` container, and verifies `lib/libzkgui.so` and `etc/EasyUI.cfg`.
2. Extracts the Atomicstack runtime tarball (`tc002-runtime-*.tar.gz`), verifies `/res/bin` targeting in `tc002-supervisor`, and installs:
   - Binaries under `/res/bin/`: `tc002-supervisor`, `tc002d`, `tc002-netd`, `tc002-ntfy`, `tc002-audiod`, `tc002-berryd`, `busybox`
   - Boot scripts under `/res/bin/`: `tc002-netup.sh`, `tc002-udhcpc.script` (syntax-checked with `sh -n`)
   - BusyBox applet symlinks listed in `busybox.applets`
   - Bootstrap library `/res/lib/libtc002-bootstrap.so`
3. Patches `etc/EasyUI.cfg` to point from `/res/lib/libzkgui.so` to `/res/lib/libtc002-bootstrap.so`.
4. Repacks with `mksquashfs -comp xz -b 131072 -no-xattrs -force-uid 1000 -force-gid 1000 -noappend`, verifies the SquashFS fits within 8 MiB, and pads the remainder with `0xFF` (erased NOR flash state).
5. Writes `<out-dir>/res-atomicstack.bin` and `<out-dir>/res-atomicstack.sha256`.

## Usage

Both scripts require **Docker** (no local Go toolchain or `squashfs-tools` installation is needed).

### Build a reference `res` image

```sh
./build-res-image.sh /path/to/mtd3-res.bin /path/to/tc002-runtime-v0.3.8.tar.gz ./out
```

### Verify Go builder parity against `mksquashfs`

```sh
./check-res-parity.sh /path/to/mtd3-res.bin /path/to/tc002-runtime-v0.3.8.tar.gz [work-dir]
```

`check-res-parity.sh`:

1. Builds the reference image with `build-res-image.sh`.
2. Builds the Go image using `tc002-tool internal build` inside a pinned `golang:1.27.4-bookworm` container.
3. Extracts both 8 MiB images with `unsquashfs` (requiring zero warnings on the Go image) and diffs file types/modes/`uid:gid`/symlink targets, file SHA-256 digests, and `unsquashfs -lln` listings.
4. When Docker allows `--privileged`, loop-mounts the Go image with the Linux kernel's SquashFS/XZ driver and verifies identical tree and file hashes (otherwise reports the kernel mount step as skipped).

## Related Documentation

- [`tc002-tool` CLI Reference](../../host/tc002-tool/README.md) — `tc002-tool internal build|install|restore` commands that build and flash internal `res` images without Docker.
- [`tc002-dualboot`](../tc002-dualboot/README.md) — On-device `write-res` and `res-digest` flasher used to write `mtd3`.
- [TC002 Setup Desktop Guide](../../docs/tc002-setup-desktop.md) — Experimental internal `res` workflow in the desktop app.
