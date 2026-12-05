#!/bin/sh
# TC002 Softboot Health Confirmation & WDT Disarm Script (Phase 4 / H4 / M5)
# - Validates base first-boot services (/data ext4 + .tc002data-ready + Dropbear +
#   awtrix-tc002d /api/v1/device if installed, else base UI/init)
# - Disarms WDT via tc002-ramlog-tool --disarm-wdt (kick -> L=0 -> H=0 -> verify L==0 && H==0)
# - ONLY after --disarm-wdt exits 0, updates tc002boot/state.txt (attempts=0, last=ok)
#   by reusing vold's existing TC002BOOT mountpoint in /proc/mounts if present, or
#   briefly mounting/unmounting privately otherwise.

PATH="/usr/local/bin:/usr/local/sbin:/data/bin:/usr/sbin:/usr/bin:/sbin:/bin"
export PATH
BB="/usr/local/bin/busybox"
[ -x "$BB" ] || BB="/bin/busybox"

# Space-tokenized softboot=1 check
if ! "$BB" awk '{for (i=1; i<=NF; i++) if ($i == "softboot=1") found=1} END {exit !found}' /proc/cmdline 2>/dev/null; then
    exit 0
fi

# 1. Verify /data is ext4 and .tc002data-ready exists
if ! "$BB" awk '$2 == "/data" && $3 == "ext4" {found=1} END {exit !found}' /proc/mounts 2>/dev/null; then
    echo "SOFTBOOT_CONFIRM_FAIL: /data is not mounted as ext4 (leaving WDT armed)"
    exit 1
fi
if [ ! -f /data/.tc002data-ready ]; then
    echo "SOFTBOOT_CONFIRM_FAIL: /data/.tc002data-ready missing (leaving WDT armed)"
    exit 1
fi

# 2. Wait for bundled Dropbear SSH daemon (up to 25s)
ssh_ok=0
i=0
while [ "$i" -lt 25 ]; do
    if [ -s /tmp/dropbear.pid ] && kill -0 "$(cat /tmp/dropbear.pid)" 2>/dev/null; then
        ssh_ok=1
        break
    fi
    i=$((i + 1))
    "$BB" sleep 1
done

if [ "$ssh_ok" -ne 1 ]; then
    echo "SOFTBOOT_CONFIRM_FAIL: dropbear not ready after 25s (leaving WDT armed)"
    exit 1
fi

# 3. Check AWTRIX NG HTTP API if installed; else verify base UI/init is alive
BOOT_ACTIVE_FILE="/data/tc002/apps/boot-active"
NEED_API=0
if [ -r "$BOOT_ACTIVE_FILE" ]; then
    ba_app="$("$BB" awk -F= '$1=="app" {print $2; exit}' "$BOOT_ACTIVE_FILE" 2>/dev/null)"
    [ "$ba_app" = "awtrix" ] && NEED_API=1
elif [ -x /data/awtrix-ng/release/bin/awtrix-tc002d ]; then
    NEED_API=1
fi

if [ "$NEED_API" -eq 1 ]; then
    api_ok=0
    i=0
    while [ "$i" -lt 15 ]; do
        if "$BB" wget -q -O /dev/null http://127.0.0.1/api/v1/device 2>/dev/null; then
            api_ok=1
            break
        fi
        i=$((i + 1))
        "$BB" sleep 1
    done
    if [ "$api_ok" -ne 1 ]; then
        echo "SOFTBOOT_CONFIRM_FAIL: awtrix HTTP API not ready (leaving WDT armed)"
        exit 1
    fi
else
    if ! kill -0 1 2>/dev/null; then
        echo "SOFTBOOT_CONFIRM_FAIL: base init not healthy (leaving WDT armed)"
        exit 1
    fi
fi

# 4. Disarm hardware WDT and verify exit 0 (strict readback L==0 && H==0)
RAMLOG_TOOL=""
if [ -x /usr/local/bin/tc002-ramlog-tool ]; then
    RAMLOG_TOOL="/usr/local/bin/tc002-ramlog-tool"
elif [ -x /data/bin/tc002-ramlog-tool ]; then
    RAMLOG_TOOL="/data/bin/tc002-ramlog-tool"
fi

if [ -z "$RAMLOG_TOOL" ]; then
    echo "SOFTBOOT_CONFIRM_FAIL: tc002-ramlog-tool not found (not updating state.txt)"
    exit 1
fi

if ! "$RAMLOG_TOOL" --disarm-wdt; then
    echo "SOFTBOOT_CONFIRM_FAIL: --disarm-wdt failed (not updating state.txt)"
    exit 1
fi

# 5. Locate TC002BOOT partition
BOOT_DEV=""
BOOT_DEV_MAJMIN=""
for sdir in /sys/block/sd*; do
    [ -d "$sdir" ] || continue
    dname="${sdir##*/}"
    for pdir in "${sdir}/${dname}"[1-4]; do
        [ -d "$pdir" ] || continue
        pname="${pdir##*/}"
        for cand in "/dev/block/${pname}" "/dev/${pname}"; do
            if [ -b "$cand" ] && "$BB" blkid "$cand" 2>/dev/null | "$BB" grep -q 'LABEL="TC002BOOT"'; then
                BOOT_DEV="$cand"
                [ -r "${pdir}/dev" ] && read -r BOOT_DEV_MAJMIN < "${pdir}/dev"
                break 3
            fi
        done
    done
done

if [ -z "$BOOT_DEV" ]; then
    echo "SOFTBOOT_CONFIRM_FAIL: TC002BOOT device not found"
    exit 1
fi

# 6. Coordinate with vold via /proc/mounts (matching device path or /dev/block/vold/<maj>:<min>)
BASE_NAME="${BOOT_DEV##*/}"
EXISTING_MNT="$("$BB" awk -v dev="$BOOT_DEV" -v mm="$BOOT_DEV_MAJMIN" -v bn="$BASE_NAME" '
    $1 == dev || (mm != "" && $1 == ("/dev/block/vold/" mm)) || ($1 ~ ("/" bn "$") && $3 == "vfat") { print $2; exit }
' /proc/mounts 2>/dev/null)"

PRIV_MNT=""
TARGET_MNT=""
WAS_RO=0

if [ -n "$EXISTING_MNT" ]; then
    TARGET_MNT="$EXISTING_MNT"
    if "$BB" awk -v m="$TARGET_MNT" '$2 == m && $4 ~ /(^|,)ro(,|$)/ { found=1 } END { exit !found }' /proc/mounts 2>/dev/null; then
        WAS_RO=1
        "$BB" mount -o remount,rw "$TARGET_MNT" || {
            echo "SOFTBOOT_CONFIRM_FAIL: failed to remount $TARGET_MNT rw"
            exit 1
        }
    fi
else
    PRIV_MNT="/tmp/tc002boot-confirm"
    "$BB" mkdir -p "$PRIV_MNT"
    mount_ok=0
    i=0
    while [ "$i" -lt 10 ]; do
        if "$BB" mount -t vfat -o rw "$BOOT_DEV" "$PRIV_MNT" 2>/dev/null; then
            mount_ok=1
            break
        fi
        i=$((i + 1))
        "$BB" sleep 1
    done
    if [ "$mount_ok" -ne 1 ]; then
        echo "SOFTBOOT_CONFIRM_FAIL: failed to mount $BOOT_DEV privately"
        exit 1
    fi
    TARGET_MNT="$PRIV_MNT"
fi

STATE_DIR="${TARGET_MNT}/tc002boot"
STATE_FILE="${STATE_DIR}/state.txt"
STATE_TMP="${STATE_DIR}/state.txt.tmp"

"$BB" mkdir -p "$STATE_DIR"

# Promote a healthy trial generation (health passed and WDT disarmed). A failure here
# is logged and never blocks last=ok.
PROV_TOOL=""
for cand in /usr/local/bin/tc002-provision /bin/tc002-provision; do
    [ -x "$cand" ] && { PROV_TOOL="$cand"; break; }
done
if [ -n "$PROV_TOOL" ]; then
    TC002_PROV_DATA=/data TC002_PROV_BOOT="$STATE_DIR" "$PROV_TOOL" commit || \
        echo "SOFTBOOT_CONFIRM_WARN: tc002-provision commit failed"
fi

printf "attempts=0\nlast=ok\n" > "$STATE_TMP"
"$BB" fsync "$STATE_TMP" 2>/dev/null || "$BB" sync
mv "$STATE_TMP" "$STATE_FILE"
"$BB" fsync "$STATE_FILE" 2>/dev/null || true
"$BB" sync

if [ -n "$PRIV_MNT" ]; then
    "$BB" umount "$PRIV_MNT" 2>/dev/null || true
    rmdir "$PRIV_MNT" 2>/dev/null || true
elif [ "$WAS_RO" -eq 1 ]; then
    "$BB" mount -o remount,ro "$TARGET_MNT" 2>/dev/null || true
fi

echo "SOFTBOOT_CONFIRMED state.txt updated at ${TARGET_MNT}"
exit 0
