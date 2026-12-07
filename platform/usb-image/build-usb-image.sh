#!/usr/bin/env bash
set -euo pipefail

# Build TC002 Dual-Boot USB Image (Phase 4)
# Produces:
#   - initrd.cpio.gz            (ARMv7 payload initramfs with mbr-add-p2 + mke2fs + busybox, no nandwrite)
#   - overlay.tar.gz            (project-only overlay: scripts, busybox without nandwrite, dropbear, ramlog-tool)
#   - manifest.txt              (format=1, relative paths under tc002boot/, SHA-256 checksums, unlocked mma_heap)
#   - tc002-usb-boot.img        (512 MiB 1-partition FAT32 TC002BOOT MBR image; p2-p4 all zero)
#   - tc002-usb-boot.img.xz     (compressed flashable image)
#   - SHA256SUMS.txt

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

KERNEL_PATH=""
DTB_PATH=""
LOADER_PATH=""
LOADER_COMPAT_PATH=""
TEST_STUB_LOADER=0
PAYLOAD_NAME="custom-4.9.84-r18"
MODULES_TAR=""
OUT_DIR="${REPO_ROOT}/build/usb-image"
IMG_SIZE_MIB=512
SKIP_XZ=0
DOCKER_IMAGE="tc002-imgbuild:bookworm"

usage() {
    cat <<EOF
Usage: $0 --kernel <zImage> [options]

Options:
  --kernel <path>         Path to ARMv7 zImage (with appended DTB, or pass --dtb)
  --dtb <path>            Optional DTB to append to --kernel zImage
  --loader <path>         Path to tc002-softboot-<build>.ko
  --loader-compat <path>  Path to loader.compat (default: stock #1624 verbatim line)
  --test-stub-loader      Create a placeholder loader for Wave 1 image packaging tests
  --payload-name <name>   Payload directory name (default: ${PAYLOAD_NAME})
  --modules-tar <path>    Optional modules-custom.tar.gz to include in overlay.tar.gz
  --out-dir <dir>         Output directory (default: ${OUT_DIR})
  --img-size-mib <N>      FAT32 p1 image size in MiB (default: ${IMG_SIZE_MIB})
  --skip-xz               Skip .xz compression (faster local test builds)
  -h, --help              Show this help
EOF
}

while [ $# -gt 0 ]; do
    case "$1" in
        --kernel)         KERNEL_PATH="$2"; shift 2 ;;
        --dtb)            DTB_PATH="$2"; shift 2 ;;
        --loader)         LOADER_PATH="$2"; shift 2 ;;
        --loader-compat)  LOADER_COMPAT_PATH="$2"; shift 2 ;;
        --test-stub-loader) TEST_STUB_LOADER=1; shift ;;
        --payload-name)   PAYLOAD_NAME="$2"; shift 2 ;;
        --modules-tar)    MODULES_TAR="$2"; shift 2 ;;
        --out-dir)        OUT_DIR="$2"; shift 2 ;;
        --img-size-mib)   IMG_SIZE_MIB="$2"; shift 2 ;;
        --skip-xz)        SKIP_XZ=1; shift ;;
        -h|--help)        usage; exit 0 ;;
        *)                echo "ERROR: Unknown argument: $1" >&2; usage; exit 2 ;;
    esac
done

if [ -z "$KERNEL_PATH" ] || [ ! -f "$KERNEL_PATH" ]; then
    echo "ERROR: --kernel <path> is required and must exist" >&2
    exit 1
fi

if ! printf '%s' "$PAYLOAD_NAME" | grep -Eq '^[A-Za-z0-9._-]+$'; then
    echo "ERROR: --payload-name must match ^[A-Za-z0-9._-]+$" >&2
    exit 1
fi

if [ -z "$LOADER_PATH" ] && [ "$TEST_STUB_LOADER" -ne 1 ]; then
    echo "ERROR: --loader <path> (or --test-stub-loader for Wave 1 tests) is required" >&2
    exit 1
fi

mkdir -p "${OUT_DIR}/staging/bins" "${OUT_DIR}/staging/inputs"
OUT_DIR="$(cd "${OUT_DIR}" && pwd)"

echo "==> 1. Compiling static ARMv7 mbr-add-p2 and tc002-ramlog-tool via zig cc"
if ! command -v zig >/dev/null 2>&1; then
    echo "ERROR: zig is required to cross-compile static ARMv7 musl binaries" >&2
    exit 1
fi

zig cc -target arm-linux-musleabihf -static -Os -s -Wall -Wextra \
    "${SCRIPT_DIR}/initramfs/mbr-add-p2.c" \
    -o "${OUT_DIR}/staging/bins/mbr-add-p2"

zig cc -target arm-linux-musleabihf -static -Os -s -Wall -Wextra \
    "${SCRIPT_DIR}/initramfs/tc002-ovl-opaque.c" \
    -o "${OUT_DIR}/staging/bins/tc002-ovl-opaque"

zig cc -target arm-linux-musleabihf -static -Os -s -Wall -Wextra \
    "${REPO_ROOT}/scripts/tc002-kernel/tc002_ramlog_tool.c" \
    -o "${OUT_DIR}/staging/bins/tc002-ramlog-tool"

make -C "${REPO_ROOT}/platform/tc002-stage1" arm
cp "${REPO_ROOT}/platform/tc002-stage1/tc002-stage1" "${OUT_DIR}/staging/bins/tc002-stage1"

# Static ARMv7 unpacker for AWTRIX web updates (release image -> ustar + file
# list), built in the pinned Go toolchain image; the output leaves the source tree.
GO_IMAGE="golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34"
docker run --rm -v "${REPO_ROOT}/host/tc002-tool:/src:ro" -v "${OUT_DIR}/staging/bins:/outbin" \
    -v tc002-gomod:/go/pkg/mod -w /src -e CGO_ENABLED=0 -e GOOS=linux -e GOARCH=arm -e GOARM=7 -e GOFLAGS=-buildvcs=false \
    "${GO_IMAGE}" go build -trimpath -ldflags "-s -w" -o /outbin/tc002-awup-unpack ./cmd/tc002-awup-unpack

for bin in mbr-add-p2 tc002-ovl-opaque tc002-ramlog-tool tc002-stage1 tc002-awup-unpack; do
    info="$(file "${OUT_DIR}/staging/bins/${bin}")"
    echo "    ${info}"
    case "$info" in
        *"ELF 32-bit LSB"*"ARM, EABI5"*"statically linked"*) ;;
        *) echo "ERROR: unexpected binary format for ${bin}" >&2; exit 1 ;;
    esac
done

echo "==> 2. Preparing kernel (zImage + appended DTB), loader, and loader.compat"
if [ -n "$DTB_PATH" ]; then
    cat "$KERNEL_PATH" "$DTB_PATH" > "${OUT_DIR}/staging/inputs/zImage"
else
    cp "$KERNEL_PATH" "${OUT_DIR}/staging/inputs/zImage"
fi

# Verify zImage magic (0x016f2818 at +0x24) and appended FDT magic (0xd00dfeed)
python3 - "${OUT_DIR}/staging/inputs/zImage" <<'PY'
import struct, sys
data = open(sys.argv[1], "rb").read()
if len(data) < 0x40:
    raise SystemExit("ERROR: zImage too small")
magic = struct.unpack("<I", data[0x24:0x28])[0]
if magic != 0x016F2818:
    raise SystemExit(f"ERROR: zImage magic mismatch: 0x{magic:08x} (expected 0x016f2818)")
if b"\xd0\x0d\xfe\xed" not in data:
    raise SystemExit("ERROR: appended DTB (0xd00dfeed) not found in zImage; pass --dtb <tc002.dtb>")
print(f"    Verified zImage+DTB ({len(data)} bytes, magic=0x{magic:08x})")
PY

if [ "$TEST_STUB_LOADER" -eq 1 ]; then
    printf "TC002_SOFTBOOT_TEST_STUB_LOADER\n" > "${OUT_DIR}/staging/inputs/tc002-softboot-1624.ko"
    LOADER_BASENAME="tc002-softboot-1624.ko"
else
    LOADER_BASENAME="$(basename "$LOADER_PATH")"
    if ! printf '%s' "$LOADER_BASENAME" | grep -Eq '^[A-Za-z0-9._-]+$'; then
        echo "ERROR: loader basename contains disallowed characters: ${LOADER_BASENAME}" >&2
        exit 1
    fi
    cp "$LOADER_PATH" "${OUT_DIR}/staging/inputs/${LOADER_BASENAME}"
fi

if [ -n "$LOADER_COMPAT_PATH" ]; then
    cp "$LOADER_COMPAT_PATH" "${OUT_DIR}/staging/inputs/loader.compat"
else
    printf "#1624 SMP PREEMPT Wed May 27 13:08:02 UTC 2026\n" > "${OUT_DIR}/staging/inputs/loader.compat"
fi

if [ -n "$MODULES_TAR" ] && [ -f "$MODULES_TAR" ]; then
    cp "$MODULES_TAR" "${OUT_DIR}/staging/inputs/modules-custom.tar.gz"
else
    rm -f "${OUT_DIR}/staging/inputs/modules-custom.tar.gz"
fi

echo "==> 3. Ensuring ${DOCKER_IMAGE} builder image exists"
if ! docker image inspect "${DOCKER_IMAGE}" >/dev/null 2>&1; then
    docker build -t "${DOCKER_IMAGE}" -f "${SCRIPT_DIR}/Dockerfile.imgbuild" "${SCRIPT_DIR}"
fi

echo "==> 4. Building initrd.cpio.gz, overlay.tar.gz, manifest.txt, and ${IMG_SIZE_MIB} MiB FAT32 MBR image"
docker run --rm \
    -v "${SCRIPT_DIR}:/src:ro" \
    -v "${OUT_DIR}:/out" \
    -e "PAYLOAD_NAME=${PAYLOAD_NAME}" \
    -e "LOADER_BASENAME=${LOADER_BASENAME}" \
    -e "IMG_SIZE_MIB=${IMG_SIZE_MIB}" \
    -e "SKIP_XZ=${SKIP_XZ}" \
    "${DOCKER_IMAGE}" \
    bash -euo pipefail -c '
        WORK="/tmp/imgbuild-work"
        rm -rf "$WORK"
        mkdir -p "$WORK/initrd" "$WORK/overlay" "$WORK/fat/tc002boot/loader" \
                 "$WORK/fat/tc002boot/payload/${PAYLOAD_NAME}" "$WORK/fat/tc002boot/logs"

        # --- 4a. Build initrd.cpio.gz ---
        mkdir -p "$WORK/initrd"/{bin,sbin,lib,etc,proc,sys,dev,tmp,mnt}
        cp /src/initramfs/init "$WORK/initrd/init"
        chmod 0755 "$WORK/initrd/init"

        cp /opt/armv7/busybox "$WORK/initrd/bin/busybox"
        chmod 0755 "$WORK/initrd/bin/busybox"
        while IFS= read -r app; do
            [ -n "$app" ] || continue
            [ "$app" = "busybox" ] && continue
            [ "$app" = "nandwrite" ] && continue
            ln -sf busybox "$WORK/initrd/bin/${app}"
        done < /opt/armv7/busybox-applets.txt

        # Verify nandwrite is strictly omitted
        if [ -e "$WORK/initrd/bin/nandwrite" ] || [ -e "$WORK/initrd/sbin/nandwrite" ]; then
            echo "ERROR: nandwrite must not be present in initrd" >&2
            exit 1
        fi

        cp /out/staging/bins/mbr-add-p2 "$WORK/initrd/bin/mbr-add-p2"
        cp /out/staging/bins/tc002-ramlog-tool "$WORK/initrd/bin/tc002-ramlog-tool"
        chmod 0755 "$WORK/initrd/bin/mbr-add-p2" "$WORK/initrd/bin/tc002-ramlog-tool"

        # Bundle ARMv7 mke2fs + its musl libs into /lib
        cp /opt/armv7/mke2fs "$WORK/initrd/bin/mke2fs"
        chmod 0755 "$WORK/initrd/bin/mke2fs"
        cp -a /opt/armv7/mke2fs-libs/. "$WORK/initrd/lib/"

        # The provisioner extracts a ustar archive with the initrd busybox tar applet,
        # reads the Wi-Fi record with od/cmp and checks its SHA-1 with sha1sum;
        # tc002-rootfs lists the project layer with find and orders sets with sort.
        for applet in tar od cmp sha1sum tr head tail unshare mountpoint dd find sort; do
            if ! grep -qx "$applet" /opt/armv7/busybox-applets.txt; then
                echo "ERROR: initrd busybox lacks the $applet applet" >&2
                exit 1
            fi
        done

        # Root filesystem mode helper (persistent overlay upper, shadowing, reset)
        cp /src/initramfs/tc002-rootfs "$WORK/initrd/bin/tc002-rootfs"
        cp /out/staging/bins/tc002-ovl-opaque "$WORK/initrd/bin/tc002-ovl-opaque"
        chmod 0755 "$WORK/initrd/bin/tc002-rootfs" "$WORK/initrd/bin/tc002-ovl-opaque"

        # Provisioning helper + capability marker read by the host stager
        cp /src/initramfs/tc002-provision "$WORK/initrd/bin/tc002-provision"
        cp /out/staging/bins/tc002-awup-unpack "$WORK/initrd/bin/tc002-awup-unpack"
        chmod 0755 "$WORK/initrd/bin/tc002-provision" "$WORK/initrd/bin/tc002-awup-unpack"
        printf "tc002-provision/2\ntc002-provision/3\ntc002-provision/4\ntc002-provision/5\ntc002-provision/6\n" > "$WORK/initrd/etc/tc002-provision"
        chmod 0644 "$WORK/initrd/etc/tc002-provision"

        (
            cd "$WORK/initrd"
            find . -print0 | cpio --null -ov --format=newc --owner=0:0 2>/dev/null | gzip -9 > /out/initrd.cpio.gz
        )

        # --- 4b. Build project-only overlay.tar.gz ---
        mkdir -p "$WORK/overlay/etc" "$WORK/overlay/usr/local/bin" "$WORK/overlay/usr/local/lib/tc002" \
                 "$WORK/overlay/usr/local/sbin" "$WORK/overlay/usr/local/lib/dropbear" \
                 "$WORK/overlay/usr/local/share/tc002"
        cp /src/overlay/etc/usb-booted "$WORK/overlay/etc/usb-booted"
        cp /src/overlay/etc/otg_role_usb_device "$WORK/overlay/etc/otg_role_usb_device"
        cp /src/overlay/usr/local/bin/tc002-softboot-confirm.sh "$WORK/overlay/usr/local/bin/tc002-softboot-confirm.sh"
        cp /src/overlay/usr/local/bin/tc002-usb-awtrix.sh "$WORK/overlay/usr/local/bin/tc002-usb-awtrix.sh"
        cp /src/overlay/usr/local/bin/tc002-mcu-report.sh "$WORK/overlay/usr/local/bin/tc002-mcu-report.sh"
        cp /src/overlay/usr/local/bin/tc002-ssh-keysave "$WORK/overlay/usr/local/bin/tc002-ssh-keysave"
        cp /src/overlay/usr/local/bin/tc002-ssh-diag "$WORK/overlay/usr/local/bin/tc002-ssh-diag"
        cp /src/overlay/usr/local/bin/tc002-rootfs-notice "$WORK/overlay/usr/local/bin/tc002-rootfs-notice"
        cp /src/initramfs/tc002-provision "$WORK/overlay/usr/local/bin/tc002-provision"
        cp /src/overlay/usr/local/lib/tc002/awtrix-tc002-flash "$WORK/overlay/usr/local/lib/tc002/awtrix-tc002-flash"
        chmod 0755 "$WORK/overlay/usr/local/lib/tc002/awtrix-tc002-flash"
        cp /src/overlay/usr/local/share/tc002/rc.patch.awk "$WORK/overlay/usr/local/share/tc002/rc.patch.awk"
        chmod 0644 "$WORK/overlay/etc/usb-booted" "$WORK/overlay/usr/local/share/tc002/rc.patch.awk"
        chmod 0444 "$WORK/overlay/etc/otg_role_usb_device"
        chmod 0755 "$WORK/overlay/usr/local/bin/tc002-softboot-confirm.sh" "$WORK/overlay/usr/local/bin/tc002-usb-awtrix.sh" "$WORK/overlay/usr/local/bin/tc002-mcu-report.sh" "$WORK/overlay/usr/local/bin/tc002-ssh-keysave" "$WORK/overlay/usr/local/bin/tc002-ssh-diag" "$WORK/overlay/usr/local/bin/tc002-provision" "$WORK/overlay/usr/local/bin/tc002-rootfs-notice"

        cp /out/staging/bins/tc002-stage1 "$WORK/overlay/usr/local/bin/tc002-stage1"
        cp /out/staging/bins/tc002-ramlog-tool "$WORK/overlay/usr/local/bin/tc002-ramlog-tool"
        chmod 0755 "$WORK/overlay/usr/local/bin/tc002-stage1" "$WORK/overlay/usr/local/bin/tc002-ramlog-tool"

        cp /opt/armv7/busybox "$WORK/overlay/usr/local/bin/busybox"
        chmod 0755 "$WORK/overlay/usr/local/bin/busybox"
        while IFS= read -r app; do
            [ -n "$app" ] || continue
            [ "$app" = "busybox" ] && continue
            [ "$app" = "nandwrite" ] && continue
            ln -sf busybox "$WORK/overlay/usr/local/bin/${app}"
        done < /opt/armv7/busybox-applets.txt

        # Self-contained Dropbear wrapper (zero conflict with stock /lib)
        cp -a /opt/armv7/dropbear/. "$WORK/overlay/usr/local/lib/dropbear/"
        cat <<'\''DBWRAP'\'' > "$WORK/overlay/usr/local/sbin/dropbear"
#!/bin/sh
exec /usr/local/lib/dropbear/ld-musl-armhf.so.1 \
    --library-path /usr/local/lib/dropbear \
    /usr/local/lib/dropbear/dropbear.bin "$@"
DBWRAP
        chmod 0755 "$WORK/overlay/usr/local/sbin/dropbear"

        if [ -f /out/staging/inputs/modules-custom.tar.gz ]; then
            tar -xzf /out/staging/inputs/modules-custom.tar.gz -C "$WORK/overlay"
        fi

        tar --numeric-owner --owner=0 --group=0 -czf /out/overlay.tar.gz -C "$WORK/overlay" .

        # --- 4c. Populate tc002boot/ tree & generate manifest.txt ---
        cp /out/staging/inputs/zImage "$WORK/fat/tc002boot/payload/${PAYLOAD_NAME}/zImage"
        cp /out/initrd.cpio.gz "$WORK/fat/tc002boot/payload/${PAYLOAD_NAME}/initrd.cpio.gz"
        cp /out/overlay.tar.gz "$WORK/fat/tc002boot/payload/${PAYLOAD_NAME}/overlay.tar.gz"
        cp "/out/staging/inputs/${LOADER_BASENAME}" "$WORK/fat/tc002boot/loader/${LOADER_BASENAME}"
        cp /out/staging/inputs/loader.compat "$WORK/fat/tc002boot/loader/loader.compat"

        K_REL="payload/${PAYLOAD_NAME}/zImage"
        I_REL="payload/${PAYLOAD_NAME}/initrd.cpio.gz"
        L_REL="loader/${LOADER_BASENAME}"

        # Enforce Frozen Contract #3 relative path character whitelist
        for rel in "$K_REL" "$I_REL" "$L_REL"; do
            if ! printf "%s" "$rel" | grep -Eq "^[A-Za-z0-9._/-]+$"; then
                echo "ERROR: invalid manifest path: $rel" >&2
                exit 1
            fi
            case "$rel" in
                /*|*../*|*/..*|..) echo "ERROR: unsafe manifest path: $rel" >&2; exit 1 ;;
            esac
        done

        K_SHA="$(sha256sum "$WORK/fat/tc002boot/${K_REL}" | awk "{print \$1}")"
        I_SHA="$(sha256sum "$WORK/fat/tc002boot/${I_REL}" | awk "{print \$1}")"
        L_SHA="$(sha256sum "$WORK/fat/tc002boot/${L_REL}" | awk "{print \$1}")"

        cat <<EOF > "$WORK/fat/tc002boot/manifest.txt"
format=1
payload=${PAYLOAD_NAME}
kernel=${K_REL}
kernel_sha256=${K_SHA}
dtb=
dtb_sha256=
initrd=${I_REL}
initrd_sha256=${I_SHA}
loader=${L_REL}
loader_sha256=${L_SHA}
kernel_addr=0x20008000
dtb_addr=0x21f00000
initrd_addr=0x22000000
cmdline=console=ttyS0,115200 LX_MEM=0x3FE0000 mma_heap=mma_heap_name0,miu=0,sz=0x800000 cma=2M highres=on mmap_reserved=fb,miu=0,sz=0x300000,max_start_off=0x3300000,max_end_off=0x3600000 loglevel=0
wdt=45
max_attempts=2
EOF
        cp "$WORK/fat/tc002boot/manifest.txt" /out/manifest.txt

        printf "unclaimed\n" > "$WORK/fat/tc002boot/switcher.auth"
        printf "attempts=0\nlast=ok\n" > "$WORK/fat/tc002boot/state.txt"

        # --- 4d. Build 1-partition 512 MiB FAT32 (TC002BOOT) MBR disk image ---
        IMG="/out/tc002-usb-boot.img"
        rm -f "$IMG" "${IMG}.xz"
        TOTAL_SECTORS=$(( IMG_SIZE_MIB * 2048 ))
        P1_START=2048
        P1_SECTORS=$(( TOTAL_SECTORS - P1_START ))
        P1_BYTES=$(( P1_SECTORS * 512 ))

        truncate -s "$(( IMG_SIZE_MIB * 1024 * 1024 ))" "$IMG"
        sfdisk --quiet "$IMG" <<SFEOF
label: dos
unit: sectors
start=${P1_START}, size=${P1_SECTORS}, type=0c
SFEOF

        P1_IMG="$WORK/p1.fat32"
        truncate -s "${P1_BYTES}" "$P1_IMG"
        mkfs.vfat -F 32 -n TC002BOOT "$P1_IMG" >/dev/null
        mcopy -i "$P1_IMG" -s "$WORK/fat/tc002boot" ::/
        dd if="$P1_IMG" of="$IMG" bs=512 seek="${P1_START}" conv=notrunc status=none

        if [ "$SKIP_XZ" -ne 1 ]; then
            xz -T0 -6 -k "$IMG"
        fi

        (
            cd /out
            FILES="initrd.cpio.gz overlay.tar.gz manifest.txt tc002-usb-boot.img"
            [ -f tc002-usb-boot.img.xz ] && FILES="$FILES tc002-usb-boot.img.xz"
            sha256sum $FILES > SHA256SUMS.txt
        )
        cat /out/SHA256SUMS.txt
    '

echo "==> Done. Artifacts in ${OUT_DIR}"
