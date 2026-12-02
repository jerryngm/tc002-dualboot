#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: scripts/tc002-dualboot-install.sh <TC002_IP> [--backup-dir DIR] [--skip-reboot]

Provision a pure-factory Ulanzi TC002 over Wi-Fi ADB (port 5555) for Method 1
USB dual-boot (U-Boot ENV-only block 4 update + /data/bin/tc002-usb-init).

Safety guarantees:
  - Refuses to run from a USB/softbooted custom kernel (checks cmdline lacks
    softboot=1 and /etc/usb-booted is absent) so NOR writes only run on stock.
  - Backs up mtd0..mtd5 with SHA256SUMS.txt before any write.
  - Never writes to mtd1..mtd5 or mtd7; only updates mtd0 block 4 after
    passing --verify-only and confirms full 320 KiB readback SHA-256.
  - Stages all ADB pushes via /tmp/ (never straight to JFFS2 /data).
EOF
}

if [ $# -lt 1 ]; then
  usage >&2
  exit 2
fi

TC002_IP=""
BACKUP_DIR=""
SKIP_REBOOT=0

while [ $# -gt 0 ]; do
  case "$1" in
    -h|--help)
      usage
      exit 0
      ;;
    --backup-dir)
      [ $# -ge 2 ] || { echo "ERROR: --backup-dir requires an argument" >&2; exit 2; }
      BACKUP_DIR="$2"
      shift 2
      ;;
    --skip-reboot)
      SKIP_REBOOT=1
      shift
      ;;
    -*)
      echo "ERROR: unknown option: $1" >&2
      usage >&2
      exit 2
      ;;
    *)
      if [ -n "$TC002_IP" ]; then
        echo "ERROR: unexpected extra argument: $1" >&2
        exit 2
      fi
      TC002_IP="$1"
      shift
      ;;
  esac
done

[ -n "$TC002_IP" ] || { echo "ERROR: TC002_IP is required" >&2; exit 2; }
TARGET="${TC002_IP}:5555"

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TS="$(date +%Y%m%d-%H%M%S)"
if [ -z "$BACKUP_DIR" ]; then
  BACKUP_DIR="${REPO_ROOT}/backups/tc002-factory-${TS}"
fi
WORK_DIR="${REPO_ROOT}/build/tc002-usb/install-${TS}"
BIN_DIR="${REPO_ROOT}/build/tc002-usb"

mkdir -p "${BACKUP_DIR}" "${WORK_DIR}" "${BIN_DIR}"

adb_connect_checked() {
  local tries=0
  if command -v nc >/dev/null 2>&1; then
    nc -z -G 2 "${TC002_IP}" 5555 >/dev/null 2>&1 || return 1
  fi
  adb start-server >/dev/null 2>&1 || true
  while [ "$tries" -lt 2 ]; do
    adb connect "${TARGET}" >/dev/null 2>&1 || true
    if adb -s "${TARGET}" shell "echo OK; echo; echo RC=\$?" 2>/dev/null | tr -d '\r' | grep -q '^OK$'; then
      return 0
    fi
    tries=$((tries + 1))
    adb kill-server >/dev/null 2>&1 || true
    sleep 1
    adb start-server >/dev/null 2>&1 || true
  done
  return 1
}

adb_sh() {
  local cmd="$1"
  local out rc_line
  out="$(adb -s "${TARGET}" shell "${cmd}; echo; echo RC=\$?" | tr -d '\r')"
  rc_line="$(printf '%s\n' "$out" | grep '^RC=' | tail -n 1 || true)"
  if [ "$rc_line" != "RC=0" ]; then
    printf '%s\n' "$out" >&2
    echo "ERROR: adb command failed (${rc_line:-missing RC}): ${cmd}" >&2
    return 1
  fi
  printf '%s\n' "$out" | sed '/^RC=0$/d'
}

echo "==> 1. Connecting to ${TARGET}"
adb_connect_checked || { echo "ERROR: cannot reach ${TARGET} via ADB" >&2; exit 1; }

echo "==> 2. Checking kernel & factory state"
PROC_VERSION="$(adb_sh "cat /proc/version")"
PROC_CMDLINE="$(adb_sh "cat /proc/cmdline")"
USB_BOOTED_PRESENT="$(adb_sh "[ -f /etc/usb-booted ] && echo YES || echo NO")"
echo "    version: ${PROC_VERSION}"
if printf '%s\n' "${PROC_CMDLINE}" | grep -q "softboot=1" || [ "${USB_BOOTED_PRESENT}" = "YES" ]; then
  echo "ERROR: target is running a softboot/USB-pivoted environment; unplug USB and reboot to stock NOR before writing mtd0" >&2
  exit 1
fi

EASYUI_CFG="$(adb_sh "cat /res/etc/EasyUI.cfg 2>/dev/null || true")"
if ! printf '%s\n' "${EASYUI_CFG}" | grep -q '/res/lib/libzkgui.so'; then
  echo "WARNING: /res/etc/EasyUI.cfg does not reference /res/lib/libzkgui.so (non-stock /res); continuing safely" >&2
fi

echo "==> 3. Backing up mtd0..mtd5 and metadata to ${BACKUP_DIR}"
adb_sh "cat /proc/cmdline" > "${BACKUP_DIR}/proc-cmdline.txt"
adb_sh "cat /proc/mtd" > "${BACKUP_DIR}/proc-mtd.txt"
adb_sh "cat /etc/init.rc" > "${BACKUP_DIR}/etc-init.rc"

MTD_NAMES=(mtd0-BOOT0.bin mtd1-KERNEL.bin mtd2-rootfs.bin mtd3-res.bin mtd4-config.bin mtd5-MISC.bin)
for idx in 0 1 2 3 4 5; do
  name="${MTD_NAMES[$idx]}"
  adb_sh "cat /dev/mtd/mtd${idx} > /tmp/mtd${idx}.bin" >/dev/null
  adb -s "${TARGET}" pull "/tmp/mtd${idx}.bin" "${BACKUP_DIR}/${name}" >/dev/null
  adb_sh "rm -f /tmp/mtd${idx}.bin" >/dev/null
  echo "    saved ${name} ($(wc -c < "${BACKUP_DIR}/${name}" | tr -d ' ') bytes)"
done

MTD0_SZ="$(wc -c < "${BACKUP_DIR}/mtd0-BOOT0.bin" | tr -d ' ')"
[ "${MTD0_SZ}" -eq 327680 ] || {
  echo "ERROR: mtd0-BOOT0.bin size=${MTD0_SZ}, expected 327680" >&2
  exit 1
}
(
  cd "${BACKUP_DIR}"
  shasum -a 256 mtd0-BOOT0.bin mtd1-KERNEL.bin mtd2-rootfs.bin mtd3-res.bin mtd4-config.bin mtd5-MISC.bin proc-cmdline.txt proc-mtd.txt etc-init.rc > SHA256SUMS.txt
)
cat "${BACKUP_DIR}/SHA256SUMS.txt"

echo "==> 4. Building unit-specific U-Boot ENV (linux-usb-pivot)"
python3 "${REPO_ROOT}/scripts/build-tc002-env.py" \
  --stock-mtd0 "${BACKUP_DIR}/mtd0-BOOT0.bin" \
  --verify-stock \
  --profile linux-usb-pivot \
  --out-dir "${WORK_DIR}"

WRITE_TOOL="${BIN_DIR}/tc002-mtd-write-block"
USB_INIT="${BIN_DIR}/tc002-usb-init"
if [ ! -x "${WRITE_TOOL}" ]; then
  echo "==> Building static ARMv7 tc002-mtd-write-block via zig"
  zig cc -target arm-linux-musleabihf -static -Os -s \
    "${REPO_ROOT}/scripts/tc002-mtd-write-block.c" -o "${WRITE_TOOL}"
fi
if [ ! -x "${USB_INIT}" ]; then
  echo "==> Building static ARMv7 tc002-usb-init via zig"
  zig cc -target arm-linux-musleabihf -static -Os -s \
    "${REPO_ROOT}/scripts/tc002-usb-init.c" -o "${USB_INIT}"
fi

BLOCK4_BIN="${WORK_DIR}/linux-usb-pivot-block4.bin"
EXPECTED_MTD0="${WORK_DIR}/linux-usb-pivot-mtd0-expected.bin"
OLD_SHA="$(shasum -a 256 "${BACKUP_DIR}/mtd0-BOOT0.bin" | awk '{print $1}')"
NEW_SHA="$(shasum -a 256 "${EXPECTED_MTD0}" | awk '{print $1}')"
echo "    old_sha=${OLD_SHA}"
echo "    new_sha=${NEW_SHA}"

echo "==> 5. Staging flasher + block4 + tc002-usb-init to /tmp/ on TC002"
adb -s "${TARGET}" push "${WRITE_TOOL}" /tmp/tc002-mtd-write-block >/dev/null
adb -s "${TARGET}" push "${BLOCK4_BIN}" /tmp/linux-usb-pivot-block4.bin >/dev/null
adb -s "${TARGET}" push "${USB_INIT}" /tmp/tc002-usb-init >/dev/null
adb_sh "chmod 0755 /tmp/tc002-mtd-write-block /tmp/tc002-usb-init" >/dev/null

echo "==> 6. Pre-write verification (--verify-only)"
VERIFY_OUT="$(adb_sh "/tmp/tc002-mtd-write-block --mtd /dev/mtd/mtd0 --block-index 4 --image /tmp/linux-usb-pivot-block4.bin --expect-old-sha256 ${OLD_SHA} --expect-new-sha256 ${NEW_SHA} --verify-only")"
printf '%s\n' "${VERIFY_OUT}"
printf '%s\n' "${VERIFY_OUT}" | grep -q "VERIFY_ONLY_PASS" || {
  echo "ERROR: --verify-only did not pass; aborting with zero MTD writes" >&2
  adb_sh "rm -f /tmp/tc002-mtd-write-block /tmp/linux-usb-pivot-block4.bin /tmp/tc002-usb-init" >/dev/null || true
  exit 1
}

echo "==> 7. Writing mtd0 block 4 (--write)"
WRITE_OUT="$(adb_sh "/tmp/tc002-mtd-write-block --mtd /dev/mtd/mtd0 --block-index 4 --image /tmp/linux-usb-pivot-block4.bin --expect-old-sha256 ${OLD_SHA} --expect-new-sha256 ${NEW_SHA} --write")"
printf '%s\n' "${WRITE_OUT}"
printf '%s\n' "${WRITE_OUT}" | grep -q "WRITE_AND_VERIFY_PASS" || {
  echo "ERROR: --write verification failed; check before rebooting!" >&2
  exit 1
}

echo "==> 8. Host-side mtd0 readback verification"
adb_sh "cat /dev/mtd/mtd0 > /tmp/mtd0-verify.bin" >/dev/null
adb -s "${TARGET}" pull /tmp/mtd0-verify.bin "${WORK_DIR}/mtd0-readback.bin" >/dev/null
adb_sh "rm -f /tmp/mtd0-verify.bin" >/dev/null
READBACK_SHA="$(shasum -a 256 "${WORK_DIR}/mtd0-readback.bin" | awk '{print $1}')"
echo "    readback_sha=${READBACK_SHA}"
[ "${READBACK_SHA}" = "${NEW_SHA}" ] || {
  echo "ERROR: host readback SHA-256 mismatch!" >&2
  exit 1
}

echo "==> 9. Installing /data/bin/tc002-usb-init and cleaning /tmp/"
WANT_INIT_SZ="$(wc -c < "${USB_INIT}" | tr -d ' ')"
adb_sh "mkdir -p /data/bin && cp /tmp/tc002-usb-init /data/bin/tc002-usb-init && chmod 0755 /data/bin/tc002-usb-init && rm -f /tmp/tc002-mtd-write-block /tmp/linux-usb-pivot-block4.bin /tmp/tc002-usb-init && sync" >/dev/null
GOT_INIT_LINE="$(adb_sh "ls -l /data/bin/tc002-usb-init")"
echo "    installed: ${GOT_INIT_LINE}"
GOT_INIT_SZ="$(printf '%s\n' "${GOT_INIT_LINE}" | awk '{print $5}')"
[ "${GOT_INIT_SZ}" = "${WANT_INIT_SZ}" ] || {
  echo "ERROR: /data/bin/tc002-usb-init size=${GOT_INIT_SZ}, expected ${WANT_INIT_SZ}" >&2
  exit 1
}

if [ "${SKIP_REBOOT}" -eq 1 ]; then
  echo "SKIP_REBOOT=1: installation complete (reboot skipped)."
  exit 0
fi

echo "==> 10. Rebooting TC002 and verifying Mode 1 (stock NOR boot with +16 MB RAM)"
adb -s "${TARGET}" shell "sync; reboot" >/dev/null 2>&1 || true
sleep 15

RECONNECTED=0
for _ in $(seq 1 12); do
  if adb_connect_checked; then
    RECONNECTED=1
    break
  fi
  sleep 5
done
[ "${RECONNECTED}" -eq 1 ] || {
  echo "ERROR: TC002 did not return on ${TARGET} within 60s after reboot" >&2
  exit 1
}

POST_CMD="$(adb_sh "cat /proc/cmdline")"
POST_MEM="$(adb_sh "cat /proc/meminfo" | grep '^MemTotal:')"
POST_LOG="$(adb_sh "cat /data/usb-init.log 2>/dev/null || true")"
POST_HTTP="$(curl -sS -m 5 "http://${TC002_IP}/getBase" || true)"

echo "    cmdline: ${POST_CMD}"
echo "    ${POST_MEM}"
echo "    usb-init.log:"
printf '%s\n' "${POST_LOG}" | sed 's/^/      /'
echo "    http://${TC002_IP}/getBase: ${POST_HTTP}"

printf '%s\n' "${POST_CMD}" | grep -q "tc002-usb-init" || { echo "ERROR: cmdline missing tc002-usb-init" >&2; exit 1; }
printf '%s\n' "${POST_CMD}" | grep -q "sz=0x800000" || { echo "ERROR: cmdline missing sz=0x800000" >&2; exit 1; }
MEM_KB="$(printf '%s\n' "${POST_MEM}" | awk '{print $2}')"
[ "${MEM_KB:-0}" -ge 45000 ] || { echo "ERROR: MemTotal=${MEM_KB} kB expected >= 45000 kB" >&2; exit 1; }
printf '%s\n' "${POST_LOG}" | grep -q "fallback NOR" || { echo "ERROR: /data/usb-init.log missing fallback NOR" >&2; exit 1; }

echo "DUALBOOT_INSTALL_VERIFIED_PASS"
