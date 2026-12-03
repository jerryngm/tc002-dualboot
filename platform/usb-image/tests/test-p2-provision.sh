#!/usr/bin/env bash
set -euo pipefail

# Dockerized sparse-image provisioning & hygiene test suite (Phase 4)
# Tests:
#   1. 8 GB sparse image: p1 unmount -> 0xDA stage (BLKRRPART=0) -> 4.9.84-safe ext4 -> .tc002data-ready -> 0x83 finalize
#   2. 32 GB sparse image: same full flow + 1 MiB alignment & 100% tail span
#   3. 128 GB sparse image: same full flow + 1 MiB alignment & 100% tail span
#   4. 3 TiB sparse image: end_lba capped <= 0xFFFFFFFE (no 32-bit sector_t overflow)
#   5. Interrupted 0xDA retry: stage -> retry succeeds -> format -> finalize 0x83
#   6. Pre-existing .tc002data-ready preservation: user data preserved untouched
#   7. GPT 0xEE protective MBR: refused with GPT_DETECTED
#   8. Foreign p2 (0x07 / 0x83 without .tc002data-ready): refused with FOREIGN_P2_PRESENT
#   9. Full-disk FAT32 (zero tail space): refused with NO_DATA_PARTITION
#  10. rc.patch.awk & artifact hygiene (no nandwrite, /etc/usb-booted present)

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
USB_IMG_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
REPO_ROOT="$(cd "${USB_IMG_DIR}/../.." && pwd)"
DOCKER_IMAGE="tc002-imgbuild:bookworm"
OUT_DIR="${1:-${REPO_ROOT}/build/p4-test/usb-out}"

if ! docker image inspect "${DOCKER_IMAGE}" >/dev/null 2>&1; then
    docker build -t "${DOCKER_IMAGE}" -f "${USB_IMG_DIR}/Dockerfile.imgbuild" "${USB_IMG_DIR}"
fi

BIN_DIR="$(mktemp -d)"
trap 'rm -rf "${BIN_DIR}"' EXIT

echo "==> Compiling static ARMv7 mbr-add-p2 for test suite"
zig cc -target arm-linux-musleabihf -static -Os -s -Wall -Wextra \
    "${USB_IMG_DIR}/initramfs/mbr-add-p2.c" \
    -o "${BIN_DIR}/mbr-add-p2"

EXTRA_MOUNTS=()
if [ -d "${OUT_DIR}" ]; then
    EXTRA_MOUNTS+=(-v "${OUT_DIR}:/artifacts:ro")
fi

docker run --rm --privileged \
    -v "${USB_IMG_DIR}:/src:ro" \
    -v "${BIN_DIR}:/bins:ro" \
    ${EXTRA_MOUNTS[@]+"${EXTRA_MOUNTS[@]}"} \
    "${DOCKER_IMAGE}" \
    bash -euo pipefail -c '
        MBR_TOOL="/bins/mbr-add-p2"
        WORK="/tmp/p2-tests"
        rm -rf "$WORK"
        mkdir -p "$WORK/mnt-p1" "$WORK/mnt-p2"

        pass() { echo "  [PASS] $*"; }
        fail() { echo "  [FAIL] $*" >&2; exit 1; }

        ensure_part_node() {
            local loopdev="$1"
            local partnum="$2"
            local base="${loopdev##*/}"
            local pnode="${loopdev}p${partnum}"
            local sysdev="/sys/block/${base}/${base}p${partnum}/dev"
            sleep 0.1
            for _ in 1 2 3 4 5 6 7 8 9 10; do
                if [ -r "$sysdev" ]; then
                    local maj min
                    IFS=: read -r maj min < "$sysdev"
                    rm -f "$pnode"
                    mknod "$pnode" b "$maj" "$min"
                    if [ -b "$pnode" ] && blockdev --getsz "$pnode" >/dev/null 2>&1; then
                        return 0
                    fi
                fi
                sleep 0.1
            done
            return 1
        }

        # Helper: create a sparse image of size $1 (e.g., 8G) with 512 MiB FAT32 p1
        make_base_image() {
            local img="$1"
            local size="$2"
            rm -f "$img"
            truncate -s "$size" "$img"
            sfdisk --quiet "$img" <<EOF
label: dos
unit: sectors
start=2048, size=1046528, type=0c
EOF
        }

        run_full_provision_test() {
            local label="$1"
            local size="$2"
            local img="$WORK/disk-${label}.img"
            echo "==> Test (${label} sparse image)"
            make_base_image "$img" "$size"

            local loopdev
            loopdev="$(losetup -f --show -P "$img")"
            trap "umount \"$WORK/mnt-p1\" 2>/dev/null || true; umount \"$WORK/mnt-p2\" 2>/dev/null || true; losetup -d \"$loopdev\" 2>/dev/null || true" RETURN

            # Format p1 as FAT32 TC002BOOT and mount it to prove p1 unmount before BLKRRPART
            ensure_part_node "$loopdev" 1 || fail "${label}: ${loopdev}p1 missing after losetup -P"
            mkfs.vfat -F 32 -n TC002BOOT "${loopdev}p1" >/dev/null
            mount -t vfat -o ro "${loopdev}p1" "$WORK/mnt-p1"
            umount "$WORK/mnt-p1"

            local stage_out
            stage_out="$("$MBR_TOOL" stage "$loopdev")"
            echo "    $stage_out"
            echo "$stage_out" | grep -q "type=0xda" || fail "${label}: expected staging type 0xda"

            # Verify 1 MiB alignment and 100% remaining sectors
            local disk_sectors p2_start p2_sectors p2_end
            disk_sectors="$(blockdev --getsz "$loopdev")"
            p2_start="$(echo "$stage_out" | sed -n "s/.*start_lba=\([0-9]*\).*/\1/p")"
            p2_sectors="$(echo "$stage_out" | sed -n "s/.*sectors=\([0-9]*\).*/\1/p")"
            p2_end="$(echo "$stage_out" | sed -n "s/.*end_lba=\([0-9]*\).*/\1/p")"

            [ $(( p2_start % 2048 )) -eq 0 ] || fail "${label}: p2 start_lba=$p2_start not 1 MiB aligned"
            [ "$p2_end" -eq $(( disk_sectors - 1 )) ] || fail "${label}: p2 end_lba=$p2_end != $(( disk_sectors - 1 ))"
            [ $(( p2_start + p2_sectors )) -le 4294967295 ] || fail "${label}: 32-bit sector_t overflow"

            # Wait for loopdev p2 node
            ensure_part_node "$loopdev" 2 || fail "${label}: ${loopdev}p2 missing after BLKRRPART"

            # Format with 4.9.84-safe ext4 flags
            mke2fs -q -F -t ext4 -L TC002DATA \
                -O ^huge_file,^orphan_file,^metadata_csum,^metadata_csum_seed,^64bit \
                -E nodiscard,lazy_itable_init=1,lazy_journal_init=1 \
                "${loopdev}p2"

            # Verify forbidden ext4 features are OFF
            local feats
            feats="$(dumpe2fs -h "${loopdev}p2" 2>/dev/null | grep "Filesystem features:")"
            echo "    $feats"
            for bad in huge_file orphan_file metadata_csum metadata_csum_seed 64bit; do
                if echo "$feats" | grep -qw "$bad"; then
                    fail "${label}: forbidden ext4 feature present: $bad"
                fi
            done

            # Mount ext4, write .tc002data-ready, finalize 0xDA -> 0x83
            mount -t ext4 -o noatime "${loopdev}p2" "$WORK/mnt-p2"
            printf "tc002data-v1\n" > "$WORK/mnt-p2/.tc002data-ready"
            sync
            umount "$WORK/mnt-p2"

            local fin_out
            fin_out="$("$MBR_TOOL" finalize "$loopdev")"
            echo "    $fin_out"
            echo "$fin_out" | grep -q "type=0x83" || fail "${label}: expected finalized type 0x83"

            local insp
            insp="$("$MBR_TOOL" inspect "$loopdev")"
            echo "$insp" | grep -q "P2_TYPE=0x83" || fail "${label}: inspect did not report P2_TYPE=0x83"

            losetup -d "$loopdev"
            trap - RETURN
            rm -f "$img"
            pass "${label} sparse image: p1 unmount, 0xDA->0x83, 1 MiB align, 4.9.84-safe ext4"
        }

        # Tests 1-3: 8G, 32G, 128G
        run_full_provision_test "8G" "8G"
        run_full_provision_test "32G" "32G"
        run_full_provision_test "128G" "128G"

        # Test 4: 3 TiB sparse image LBA cap (<= 0xFFFFFFFE)
        echo "==> Test (3 TiB sparse image LBA cap <= 0xFFFFFFFE)"
        IMG_3T="$WORK/disk-3T.img"
        make_base_image "$IMG_3T" "3T"
        OUT_3T="$("$MBR_TOOL" stage "$IMG_3T")"
        echo "    $OUT_3T"
        END_3T="$(echo "$OUT_3T" | sed -n "s/.*end_lba=\([0-9]*\).*/\1/p")"
        [ "$END_3T" -eq 4294967294 ] || fail "3T: expected end_lba=4294967294 (0xFFFFFFFE), got $END_3T"
        rm -f "$IMG_3T"
        pass "3 TiB sparse image capped cleanly at end_lba=0xFFFFFFFE"

        # Test 5: Interrupted 0xDA retry
        echo "==> Test (Interrupted 0xDA retry)"
        IMG_RETRY="$WORK/disk-retry.img"
        make_base_image "$IMG_RETRY" "4G"
        # Simulate prior interrupted boot leaving staging type 0xDA on disk
        "$MBR_TOOL" stage "$IMG_RETRY" >/dev/null
        LDEV="$(losetup -f --show -P "$IMG_RETRY")"
        RETRY_OUT="$("$MBR_TOOL" stage "$LDEV")"
        echo "    $RETRY_OUT"
        echo "$RETRY_OUT" | grep -q "retry=1" || fail "retry: expected retry=1 on 0xDA"
        ensure_part_node "$LDEV" 2 || fail "retry: ${LDEV}p2 missing"
        mke2fs -q -F -t ext4 -L TC002DATA \
            -O ^huge_file,^orphan_file,^metadata_csum,^metadata_csum_seed,^64bit \
            -E nodiscard,lazy_itable_init=1,lazy_journal_init=1 \
            "${LDEV}p2"
        "$MBR_TOOL" finalize "$LDEV" | grep -q "type=0x83" || fail "retry: finalize failed"
        losetup -d "$LDEV"
        rm -f "$IMG_RETRY"
        pass "Interrupted 0xDA retry succeeded cleanly and finalized to 0x83"

        # Test 6: Pre-existing .tc002data-ready preservation
        echo "==> Test (Pre-existing .tc002data-ready preservation)"
        IMG_KEEP="$WORK/disk-keep.img"
        make_base_image "$IMG_KEEP" "2G"
        LDEV="$(losetup -f --show -P "$IMG_KEEP")"
        "$MBR_TOOL" stage "$LDEV" >/dev/null
        ensure_part_node "$LDEV" 2 || fail "keep: ${LDEV}p2 missing"
        mke2fs -q -F -t ext4 -L TC002DATA \
            -O ^huge_file,^orphan_file,^metadata_csum,^metadata_csum_seed,^64bit \
            -E nodiscard,lazy_itable_init=1,lazy_journal_init=1 \
            "${LDEV}p2"
        mount -t ext4 "${LDEV}p2" "$WORK/mnt-p2"
        printf "tc002data-v1\n" > "$WORK/mnt-p2/.tc002data-ready"
        printf "important-user-config\n" > "$WORK/mnt-p2/user-keep.txt"
        sync
        umount "$WORK/mnt-p2"
        "$MBR_TOOL" finalize "$LDEV" >/dev/null
        # On subsequent boot, init checks P2_TYPE==0x83 + LABEL==TC002DATA + .tc002data-ready and mounts without calling stage
        "$MBR_TOOL" inspect "$LDEV" | grep -q "P2_TYPE=0x83" || fail "keep: expected 0x83"
        blkid "${LDEV}p2" | grep -q "LABEL=\"TC002DATA\"" || fail "keep: expected TC002DATA label"
        mount -t ext4 -o ro "${LDEV}p2" "$WORK/mnt-p2"
        [ -f "$WORK/mnt-p2/.tc002data-ready" ] || fail "keep: .tc002data-ready missing"
        grep -q "important-user-config" "$WORK/mnt-p2/user-keep.txt" || fail "keep: user data lost"
        umount "$WORK/mnt-p2"
        # Also verify accidental stage call on 0x83 refuses wipe
        if "$MBR_TOOL" stage "$LDEV" 2>"$WORK/err.txt"; then
            fail "keep: stage should refuse already-0x83 partition"
        fi
        grep -q "FOREIGN_P2_PRESENT" "$WORK/err.txt" || fail "keep: expected FOREIGN_P2_PRESENT on accidental stage"
        losetup -d "$LDEV"
        rm -f "$IMG_KEEP"
        pass "Pre-existing .tc002data-ready preserved and stage refuses 0x83 overwrite"

        # Test 7: GPT 0xEE protective MBR refusal
        echo "==> Test (GPT 0xEE refusal)"
        IMG_GPT="$WORK/disk-gpt.img"
        rm -f "$IMG_GPT"
        truncate -s 2G "$IMG_GPT"
        sfdisk --quiet "$IMG_GPT" <<EOF
label: gpt
size=512M, type=EBD0A0A2-B9E5-4433-87C0-68B6B72699C7
EOF
        SHA_BEFORE="$(sha256sum "$IMG_GPT" | awk "{print \$1}")"
        if "$MBR_TOOL" stage "$IMG_GPT" 2>"$WORK/err.txt"; then
            fail "gpt: stage unexpectedly succeeded on GPT disk"
        fi
        grep -q "GPT_DETECTED" "$WORK/err.txt" || fail "gpt: expected GPT_DETECTED, got: $(cat "$WORK/err.txt")"
        SHA_AFTER="$(sha256sum "$IMG_GPT" | awk "{print \$1}")"
        [ "$SHA_BEFORE" = "$SHA_AFTER" ] || fail "gpt: disk modified on refused GPT!"
        rm -f "$IMG_GPT"
        pass "GPT 0xEE refused with GPT_DETECTED (zero writes)"

        # Test 8: Foreign p2 refusal
        echo "==> Test (Foreign p2 refusal)"
        IMG_FOR="$WORK/disk-foreign.img"
        rm -f "$IMG_FOR"
        truncate -s 2G "$IMG_FOR"
        sfdisk --quiet "$IMG_FOR" <<EOF
label: dos
unit: sectors
start=2048, size=1046528, type=0c
start=1048576, size=1048576, type=07
EOF
        if "$MBR_TOOL" stage "$IMG_FOR" 2>"$WORK/err.txt"; then
            fail "foreign: stage unexpectedly succeeded on foreign p2"
        fi
        grep -q "FOREIGN_P2_PRESENT" "$WORK/err.txt" || fail "foreign: expected FOREIGN_P2_PRESENT, got: $(cat "$WORK/err.txt")"
        rm -f "$IMG_FOR"
        pass "Foreign p2 refused with FOREIGN_P2_PRESENT"

        # Test 9: Full-disk FAT32 (NO_DATA_PARTITION)
        echo "==> Test (Full-disk FAT32 NO_DATA_PARTITION)"
        IMG_FULL="$WORK/disk-fullfat.img"
        rm -f "$IMG_FULL"
        truncate -s 1G "$IMG_FULL"
        sfdisk --quiet "$IMG_FULL" <<EOF
label: dos
unit: sectors
start=2048, type=0c
EOF
        if "$MBR_TOOL" stage "$IMG_FULL" 2>"$WORK/err.txt"; then
            fail "fullfat: stage unexpectedly succeeded with zero tail"
        fi
        grep -q "NO_DATA_PARTITION" "$WORK/err.txt" || fail "fullfat: expected NO_DATA_PARTITION, got: $(cat "$WORK/err.txt")"
        rm -f "$IMG_FULL"
        pass "Full-disk FAT32 refused cleanly with NO_DATA_PARTITION"

        # Test 10: rc.patch.awk and build artifact hygiene
        echo "==> Test (rc.patch.awk + artifact hygiene)"
        cat <<EOF > "$WORK/mock-init.rc"
on fs
    mount squashfs /dev/block/mtdblock4 /config noatime nodiratime
    mount jffs2 mtd:data /data
    mount squashfs  /dev/block/mtdblock3 /res noatime nodiratime
    mount vfat /dev/block/mtdblock7 /mnt/storage ro
service zkswe /bin/zkgui
    class main
EOF
        awk -v target=init.rc -f /src/overlay/usr/local/share/tc002/rc.patch.awk "$WORK/mock-init.rc" > "$WORK/patched-init.rc"
        ! grep -q "mtd:data" "$WORK/patched-init.rc" || fail "awk: mtd:data still present"
        grep -q "mount squashfs /dev/block/mtdblock4 /config ro noatime nodiratime" "$WORK/patched-init.rc" || fail "awk: /config missing ro flag"
        grep -q "mount squashfs /dev/block/mtdblock3 /res ro noatime nodiratime" "$WORK/patched-init.rc" || fail "awk: /res missing ro flag"
        grep -q "service zkswe /usr/local/bin/tc002-usb-awtrix.sh" "$WORK/patched-init.rc" || fail "awk: zkswe service not patched"

        cat <<EOF > "$WORK/mock-ssd_init.sh"
#!/bin/sh
setprop ctl.start zkdisp
EOF
        awk -v target=ssd_init.sh -f /src/overlay/usr/local/share/tc002/rc.patch.awk "$WORK/mock-ssd_init.sh" > "$WORK/patched-ssd_init.sh"
        grep -q "/etc/usb-booted" "$WORK/patched-ssd_init.sh" || fail "awk: ssd_init.sh missing usb-booted guard"
        grep -q "tc002-softboot-confirm.sh" "$WORK/patched-ssd_init.sh" || fail "awk: ssd_init.sh missing confirm hook"

        if [ -f /artifacts/initrd.cpio.gz ]; then
            CPIO_LIST="$(gzip -dc /artifacts/initrd.cpio.gz | cpio -t 2>/dev/null)"
            if printf "%s\n" "$CPIO_LIST" | grep -q "nandwrite"; then
                fail "initrd.cpio.gz contains nandwrite!"
            fi
            printf "%s\n" "$CPIO_LIST" | grep -q "bin/mbr-add-p2" || fail "initrd missing mbr-add-p2"
            printf "%s\n" "$CPIO_LIST" | grep -q "bin/mke2fs" || fail "initrd missing mke2fs"
        fi
        if [ -f /artifacts/overlay.tar.gz ]; then
            TAR_LIST="$(tar -tzf /artifacts/overlay.tar.gz)"
            if printf "%s\n" "$TAR_LIST" | grep -q "nandwrite"; then
                fail "overlay.tar.gz contains nandwrite!"
            fi
            printf "%s\n" "$TAR_LIST" | grep -q "etc/usb-booted" || fail "overlay missing etc/usb-booted"
            printf "%s\n" "$TAR_LIST" | grep -q "usr/local/bin/tc002-softboot-confirm.sh" || fail "overlay missing confirm script"
            printf "%s\n" "$TAR_LIST" | grep -q "usr/local/bin/tc002-ramlog-tool" || fail "overlay missing ramlog-tool"
            printf "%s\n" "$TAR_LIST" | grep -q "usr/local/sbin/dropbear" || fail "overlay missing dropbear"
        fi
        pass "rc.patch.awk and initrd/overlay hygiene verified (no nandwrite)"

        echo "ALL PHASE 4 SPARSE-IMAGE & HYGIENE TESTS PASSED"
    '
