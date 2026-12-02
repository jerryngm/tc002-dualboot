#!/bin/sh
set -eu

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BACKUP_DIR="${REPO_ROOT}/backups/tc002-mtd-2026-12-02"
OUT_DIR="${REPO_ROOT}/build/tc002-usb"

KERNEL_BIN="${BACKUP_DIR}/mtd1-KERNEL.bin"
ROOTFS_BIN="${BACKUP_DIR}/mtd2-rootfs.bin"
CHROOT_SRC="${REPO_ROOT}/scripts/tc002-chroot.c"

UIMAGE_OUT="${OUT_DIR}/uImage"
ROOTFS_OUT="${OUT_DIR}/rootfs-usb.sqsh"
CHROOT_OUT="${OUT_DIR}/tc002-chroot"
BUSYBOX_OUT="${OUT_DIR}/busybox-armv7-static"
APPLETS_OUT="${OUT_DIR}/busybox-applets.txt"
SHA_OUT="${OUT_DIR}/SHA256SUMS.txt"

mkdir -p "${OUT_DIR}"

echo "==> 1. Building static ARMv7 tc002-chroot helper via zig"
zig cc -target arm-linux-musleabihf -static -Os -s \
  "${CHROOT_SRC}" -o "${CHROOT_OUT}"
FILE_INFO="$(file "${CHROOT_OUT}")"
echo "    ${FILE_INFO}"
case "${FILE_INFO}" in
  *"ELF 32-bit LSB executable, ARM, EABI5 version 1 (SYSV), statically linked"*) ;;
  *)
    echo "ERROR: Unexpected file output for ${CHROOT_OUT}" >&2
    exit 1
    ;;
esac

echo "==> 2. Extracting stock uImage from mtd1-KERNEL.bin and verifying CRC32"
python3 - "${KERNEL_BIN}" "${UIMAGE_OUT}" <<'PY'
import struct, sys, zlib

src, dst = sys.argv[1], sys.argv[2]
with open(src, "rb") as f:
    hdr = f.read(64)
    magic, hcrc, ts, size, load, ep, dcrc, os_t, arch, itype, comp, name = struct.unpack(
        ">IIIIIIIBBBB32s", hdr
    )
    f.seek(64)
    data = f.read(size)

if len(data) != size or (64 + size) != 1896280:
    raise SystemExit(f"Unexpected uImage size: 64 + {len(data)}")

hdr_zero = hdr[:4] + b"\x00\x00\x00\x00" + hdr[8:]
calc_hcrc = zlib.crc32(hdr_zero) & 0xFFFFFFFF
calc_dcrc = zlib.crc32(data) & 0xFFFFFFFF
nm = name.rstrip(b"\x00").decode("ascii", errors="replace")

assert magic == 0x27051956, f"Bad magic: 0x{magic:08x}"
assert hcrc == 0xC5BB5468 and calc_hcrc == hcrc, f"Bad hcrc: 0x{hcrc:08x} vs 0x{calc_hcrc:08x}"
assert dcrc == 0x5E1F2534 and calc_dcrc == dcrc, f"Bad dcrc: 0x{dcrc:08x} vs 0x{calc_dcrc:08x}"
assert load == 0x20008000 and ep == 0x20008000, f"Bad load/ep: 0x{load:08x}/0x{ep:08x}"
assert nm == "ARM Zkswe Linux-4.9.84", f"Bad name: {nm!r}"

with open(dst, "wb") as out:
    out.write(hdr)
    out.write(data)

print(f"    Wrote {dst} ({64 + len(data)} bytes): {nm}, hcrc=0x{hcrc:08x}, dcrc=0x{dcrc:08x}")
PY

echo "==> 2b. Extracting static ARMv7 BusyBox from alpine:latest (linux/arm/v7)"
if [ ! -x "${BUSYBOX_OUT}" ] || [ ! -s "${APPLETS_OUT}" ]; then
  docker run --rm --platform linux/arm/v7 -v "${REPO_ROOT}:/work" alpine:latest sh -eu -c '
    apk add --no-cache busybox-static >/dev/null
    cp /bin/busybox.static /work/build/tc002-usb/busybox-armv7-static
    chmod 0755 /work/build/tc002-usb/busybox-armv7-static
    /bin/busybox.static --list > /work/build/tc002-usb/busybox-applets.txt
  '
fi
BB_INFO="$(file "${BUSYBOX_OUT}")"
echo "    ${BB_INFO}"
case "${BB_INFO}" in
  *"ELF 32-bit LSB"*"ARM, EABI5"*"static"*"linked"*) ;;
  *)
    echo "ERROR: Unexpected file output for ${BUSYBOX_OUT}" >&2
    exit 1
    ;;
esac

echo "==> 3. Unpacking, patching, and repacking rootfs SquashFS in Docker (alpine:latest)"
rm -f "${ROOTFS_OUT}"
docker run --rm -i -v "${REPO_ROOT}:/work" alpine:latest sh -eu <<'DOCKER_EOF'
  apk add --no-cache squashfs-tools u-boot-tools >/dev/null

  echo "--- mkimage -l /work/build/tc002-usb/uImage ---"
  mkimage -l /work/build/tc002-usb/uImage

  rm -rf /tmp/rootfs-work /tmp/verify-extract
  unsquashfs -d /tmp/rootfs-work /work/backups/tc002-mtd-2026-12-02/mtd2-rootfs.bin

  # 1. /etc/usb-booted and /etc/usb-data-premount
  printf "tc002-usb-rootfs phase5-selfcontained\n" > /tmp/rootfs-work/etc/usb-booted
  chown 0:0 /tmp/rootfs-work/etc/usb-booted
  chmod 0644 /tmp/rootfs-work/etc/usb-booted

  printf "sda3-ext4-or-nor-fallback\n" > /tmp/rootfs-work/etc/usb-data-premount
  chown 0:0 /tmp/rootfs-work/etc/usb-data-premount
  chmod 0644 /tmp/rootfs-work/etc/usb-data-premount

  # 1b. Patch /etc/init.rc so Android init skips NOR mtd:data and launches USB-resident AWTRIX NG
  awk '
    /^[[:space:]]*mount[[:space:]]+jffs2[[:space:]]+mtd:data[[:space:]]+\/data([[:space:]]|$)/ {
      print "    # /data pre-mounted by tc002-usb-init"
      replaced_data = 1
      next
    }
    /^service zkswe \/bin\/zkgui([[:space:]]|$)/ {
      print "service zkswe /usr/local/bin/tc002-usb-awtrix.sh"
      replaced_zkswe = 1
      next
    }
    { print }
    END {
      if (!replaced_data) {
        print "ERROR: did not find mtd:data mount line in init.rc" > "/dev/stderr"
        exit 1
      }
      if (!replaced_zkswe) {
        print "ERROR: did not find service zkswe line in init.rc" > "/dev/stderr"
        exit 1
      }
    }
  ' /tmp/rootfs-work/etc/init.rc > /tmp/init.rc.new
  mv /tmp/init.rc.new /tmp/rootfs-work/etc/init.rc
  chown 0:0 /tmp/rootfs-work/etc/init.rc
  chmod 0755 /tmp/rootfs-work/etc/init.rc
  grep -q "/mnt/storage" /tmp/rootfs-work/etc/init.rc
  if grep -q "mtd:data" /tmp/rootfs-work/etc/init.rc; then
    echo "ERROR: mtd:data mount still present in /etc/init.rc" >&2
    exit 1
  fi

  # 1c. Install custom stripped modules into /lib/modules/4.9.84 (keeping stock aic8800*.ko intact)
  tar -xzf /work/build/tc002-kernel/modules-custom.tar.gz -C /tmp/rootfs-work
  chown -R 0:0 /tmp/rootfs-work/lib/modules/4.9.84
  for req_mod in aic8800_bsp.ko aic8800_fdrv.ko modules.dep kernel/drivers/usb/serial/usbserial.ko; do
    test -f "/tmp/rootfs-work/lib/modules/4.9.84/${req_mod}"
  done

  # 2. /etc/otg_role_usb_device (exact 11 bytes matching live sysfs otg_role)
  printf "usb_device\n" > /tmp/rootfs-work/etc/otg_role_usb_device
  chown 0:0 /tmp/rootfs-work/etc/otg_role_usb_device
  chmod 0444 /tmp/rootfs-work/etc/otg_role_usb_device

  # 3. Install full static ARMv7 BusyBox in /usr/local/bin (never clobber /bin or /sbin)
  mkdir -p /tmp/rootfs-work/usr/local/bin
  chown 0:0 /tmp/rootfs-work/usr/local /tmp/rootfs-work/usr/local/bin
  chmod 0755 /tmp/rootfs-work/usr/local /tmp/rootfs-work/usr/local/bin
  cp /work/build/tc002-usb/busybox-armv7-static /tmp/rootfs-work/usr/local/bin/busybox
  chown 0:0 /tmp/rootfs-work/usr/local/bin/busybox
  chmod 0755 /tmp/rootfs-work/usr/local/bin/busybox
  while IFS= read -r app; do
    [ -n "$app" ] || continue
    [ "$app" = "busybox" ] && continue
    ln -sf busybox "/tmp/rootfs-work/usr/local/bin/$app"
  done < /work/build/tc002-usb/busybox-applets.txt

  # 4. Add /usr/local/bin to interactive mksh PATH
  if [ -f /tmp/rootfs-work/etc/mkshrc ] && ! grep -q "/usr/local/bin" /tmp/rootfs-work/etc/mkshrc; then
    printf "\nPATH=\"/usr/local/bin:/data/bin:/usr/sbin:/usr/bin:/sbin:/bin\"\nexport PATH\n" >> /tmp/rootfs-work/etc/mkshrc
  fi

  # 4b. Install softboot health confirmation & WDT disarm script
  cat <<'EOF' > /tmp/rootfs-work/usr/local/bin/tc002-softboot-confirm.sh
#!/bin/sh
PATH="/usr/local/bin:/data/bin:/usr/sbin:/usr/bin:/sbin:/bin"
export PATH

if ! /usr/local/bin/busybox grep -q 'softboot=1' /proc/cmdline 2>/dev/null; then
  exit 0
fi

ssh_ok=0
i=0
while [ "$i" -lt 30 ]; do
  if [ -s /tmp/dropbear.pid ] && kill -0 "$(cat /tmp/dropbear.pid)" 2>/dev/null; then
    ssh_ok=1
    break
  fi
  i=$((i + 1))
  sleep 1
done

if [ "$ssh_ok" -ne 1 ]; then
  echo "SOFTBOOT_CONFIRM_FAIL: dropbear not ready after 30s (leaving WDT armed)"
  exit 1
fi

if [ -x /data/bin/tc002-ramlog-tool ]; then
  /data/bin/tc002-ramlog-tool --disarm-wdt || true
fi

api_ok=0
i=0
while [ "$i" -lt 15 ]; do
  if /usr/local/bin/busybox wget -q -O /dev/null http://127.0.0.1/api/v1/device 2>/dev/null; then
    api_ok=1
    break
  fi
  i=$((i + 1))
  sleep 2
done

if [ "$api_ok" -ne 1 ]; then
  echo "SOFTBOOT_CONFIRM_FAIL: awtrix HTTP API not ready after 30s (keeping softboot.fail)"
  exit 1
fi

usb_ok=0
i=0
while [ "$i" -lt 15 ]; do
  if /usr/local/bin/busybox grep -q ' /mnt/usb1 ' /proc/mounts 2>/dev/null; then
    usb_ok=1
    break
  fi
  i=$((i + 1))
  sleep 1
done

if [ "$usb_ok" -ne 1 ]; then
  echo "SOFTBOOT_CONFIRM_FAIL: /mnt/usb1 not mounted after 15s (keeping softboot.fail)"
  exit 1
fi

rm -f /mnt/usb1/softboot.fail
sync
echo "SOFTBOOT_CONFIRMED"
exit 0
EOF
  chown 0:0 /tmp/rootfs-work/usr/local/bin/tc002-softboot-confirm.sh
  chmod 0755 /tmp/rootfs-work/usr/local/bin/tc002-softboot-confirm.sh

  # 4c. Install self-contained USB AWTRIX NG launcher (zero dependency on NOR mtd3)
  cat <<'EOF' > /tmp/rootfs-work/usr/local/bin/tc002-usb-awtrix.sh
#!/bin/sh
REL_SRC="/data/awtrix-ng/release"
REL_MNT="/tmp/awtrix-release"
if [ -x "${REL_SRC}/bin/awtrix-tc002d" ]; then
  /bin/mkdir -p "${REL_MNT}" 2>/dev/null || true
  if ! /usr/local/bin/busybox grep -q " ${REL_MNT} " /proc/mounts 2>/dev/null; then
    /usr/local/bin/busybox mount --bind "${REL_SRC}" "${REL_MNT}" && \
    /usr/local/bin/busybox mount -o remount,ro,bind "${REL_MNT}" 2>/dev/null || true
  fi
  /bin/setprop sys.zkapp.state running || true
  exec "${REL_MNT}/bin/awtrix-tc002d" --root "${REL_MNT}" --data /data/awtrix-ng --boot
fi
exec /bin/zkgui
EOF
  chown 0:0 /tmp/rootfs-work/usr/local/bin/tc002-usb-awtrix.sh
  chmod 0755 /tmp/rootfs-work/usr/local/bin/tc002-usb-awtrix.sh

  # 5. Patch /bin/ssd_init.sh preserving 0775, 0:0, and all stock lines
  awk '
    NR == 1 {
      print
      print "# TC002 USB rootfs safeguards (Phase 4)"
      print "if [ -f /etc/usb-booted ]; then"
      print "    if [ -f /etc/otg_role_usb_device ] && [ -e /sys/devices/soc0/soc/soc:usbotg/otg_role ]; then"
      print "        /bin/mount -o bind /etc/otg_role_usb_device /sys/devices/soc0/soc/soc:usbotg/otg_role || true"
      print "    fi"
      print "    /bin/setprop sys.zkapp.state running || true"
      print "    [ -x /usr/local/bin/busybox ] && /usr/local/bin/busybox dmesg > /tmp/early-dmesg.txt 2>/dev/null || true"
      print "    if /usr/local/bin/busybox awk \x27$2 == \"/data\" && $3 == \"ext4\" { found=1 } END { exit !found }\x27 /proc/mounts 2>/dev/null; then"
      print "        /bin/mkdir -p /mnt/nor-data 2>/dev/null || true"
      print "        /usr/local/bin/busybox mount -t jffs2 -o ro,noatime,nodiratime mtd:data /mnt/nor-data 2>/dev/null || true"
      print "    fi"
      print "    if [ -d /sys/block/zram0 ] && ! /usr/local/bin/busybox grep -q zram0 /proc/swaps 2>/dev/null; then"
      print "        ZRAM_DEV=/dev/block/zram0"
      print "        if [ ! -b \"$ZRAM_DEV\" ] && [ -r /sys/block/zram0/dev ]; then"
      print "            IFS=: read -r zmaj zmin < /sys/block/zram0/dev"
      print "            ZRAM_DEV=/dev/zram0-boot"
      print "            /bin/mknod \"$ZRAM_DEV\" b \"$zmaj\" \"$zmin\" 2>/dev/null || true"
      print "        fi"
      print "        if [ -b \"$ZRAM_DEV\" ]; then"
      print "            echo 1 > /sys/block/zram0/reset 2>/dev/null || true"
      print "            echo lz4 > /sys/block/zram0/comp_algorithm 2>/dev/null || true"
      print "            echo 16777216 > /sys/block/zram0/disksize 2>/dev/null || true"
      print "            /usr/local/bin/busybox mkswap \"$ZRAM_DEV\" >/dev/null 2>&1 && /usr/local/bin/busybox swapon \"$ZRAM_DEV\" >/dev/null 2>&1 || true"
      print "        fi"
      print "    fi"
      print "    if /usr/local/bin/busybox grep -q \"softboot=1\" /proc/cmdline 2>/dev/null && [ -x /usr/local/bin/tc002-softboot-confirm.sh ]; then"
      print "        /bin/mkdir -p /tmp/log 2>/dev/null || true"
      print "        /usr/local/bin/tc002-softboot-confirm.sh >/tmp/log/softboot-confirm.log 2>&1 &"
      print "    fi"
      print "fi"
      next
    }
    /^setprop ctl\.start zkdisp/ {
      print "[ -f /etc/usb-booted ] && [ -x /usr/local/bin/busybox ] && /usr/local/bin/busybox dmesg > /tmp/early-dmesg-post-mi.txt 2>/dev/null || true"
    }
    { print }
  ' /tmp/rootfs-work/bin/ssd_init.sh > /tmp/ssd_init.sh.new
  mv /tmp/ssd_init.sh.new /tmp/rootfs-work/bin/ssd_init.sh
  chown 0:0 /tmp/rootfs-work/bin/ssd_init.sh
  chmod 0775 /tmp/rootfs-work/bin/ssd_init.sh

  # Repack with stock-matching SquashFS parameters
  mksquashfs /tmp/rootfs-work /work/build/tc002-usb/rootfs-usb.sqsh \
    -comp xz -b 262144 -no-xattrs -noappend

  echo "--- unsquashfs -s (repacked) ---"
  unsquashfs -s /work/build/tc002-usb/rootfs-usb.sqsh

  echo "--- unsquashfs -ll targeted check ---"
  unsquashfs -ll /work/build/tc002-usb/rootfs-usb.sqsh | grep -E "dev/console|etc/usb-booted|etc/usb-data-premount|etc/init.rc|etc/otg_role_usb_device|bin/ssd_init.sh|usr/local/bin/tc002-softboot-confirm.sh|usr/local/bin/tc002-usb-awtrix.sh|usr/local/bin/busybox|usr/local/bin/dmesg|usr/local/bin/modinfo|lib/modules/4.9.84/(aic8800|modules\.dep|kernel/drivers/usb/serial/usbserial\.ko)"

  echo "--- extract & inspect patched files ---"
  unsquashfs -d /tmp/verify-extract /work/build/tc002-usb/rootfs-usb.sqsh \
    etc/usb-booted etc/usb-data-premount etc/init.rc etc/otg_role_usb_device bin/ssd_init.sh usr/local/bin/tc002-softboot-confirm.sh usr/local/bin/tc002-usb-awtrix.sh
  echo "etc/usb-booted: $(cat /tmp/verify-extract/etc/usb-booted)"
  echo "etc/usb-data-premount: $(cat /tmp/verify-extract/etc/usb-data-premount)"
  echo "etc/init.rc on fs + zkswe:"
  awk "/^on fs/,/^on post-fs-data/" /tmp/verify-extract/etc/init.rc
  grep -n "service zkswe" /tmp/verify-extract/etc/init.rc
  echo "usr/local/bin/tc002-usb-awtrix.sh:"
  cat /tmp/verify-extract/usr/local/bin/tc002-usb-awtrix.sh
  echo "bin/ssd_init.sh:"
  cat /tmp/verify-extract/bin/ssd_init.sh
DOCKER_EOF

echo "==> 4. Generating SHA256SUMS.txt"
(
  cd "${OUT_DIR}"
  shasum -a 256 uImage rootfs-usb.sqsh tc002-chroot busybox-armv7-static > SHA256SUMS.txt
)
cat "${SHA_OUT}"
ls -lh "${OUT_DIR}"
