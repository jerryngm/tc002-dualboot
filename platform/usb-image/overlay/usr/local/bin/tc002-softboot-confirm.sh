#!/bin/sh
# TC002 Softboot Health Confirmation & WDT Disarm Script (Phase 4 / H4 / M5)
# - Validates base first-boot services (/data ext4 + .tc002data-ready + Dropbear +
#   awtrix-tc002d /api/v1/device if installed, else base UI/init)
# - Disarms WDT via tc002-ramlog-tool --disarm-wdt (kick -> L=0 -> H=0 -> verify L==0 && H==0)
# - ONLY after --disarm-wdt exits 0, updates tc002boot/state.txt (attempts=0, last=ok)
#   by reusing vold's existing TC002BOOT mountpoint in /proc/mounts if present, or
#   briefly mounting/unmounting privately otherwise.
# The running USB system's /bin/sh is mksh, which lacks printf and expands
# some patterns differently; always run under BusyBox ash, as in the tests.
# mksh sets KSH_VERSION; BusyBox ash does not, so this cannot loop.
if [ -n "${KSH_VERSION:-}" ] && [ -x /usr/local/bin/busybox ]; then
    exec /usr/local/bin/busybox sh "$0" "$@"
fi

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

# Keep stage1's watchdog (at most 45 s) from firing while a bounded wait below
# is still making progress on a slow first start. Every wait has its own limit,
# so a wedged boot stops petting and the watchdog still restarts the clock.
pet_wdt() {
    for pw_t in /usr/local/bin/tc002-ramlog-tool /data/bin/tc002-ramlog-tool; do
        [ -x "$pw_t" ] && { "$pw_t" --pet-wdt >/dev/null 2>&1 || true; return 0; }
    done
    return 0
}

# 2. Wait for bundled Dropbear SSH daemon (up to 25s)
ssh_ok=0
i=0
while [ "$i" -lt 25 ]; do
    if [ -s /tmp/dropbear.pid ] && kill -0 "$(cat /tmp/dropbear.pid)" 2>/dev/null; then
        ssh_ok=1
        break
    fi
    i=$((i + 1))
    pet_wdt
    "$BB" sleep 1
done

if [ "$ssh_ok" -ne 1 ]; then
    echo "SOFTBOOT_CONFIRM_FAIL: dropbear not ready after 25s (leaving WDT armed)"
    exit 1
fi

# True when a running process's executable path starts with $1. Another panel
# app (the Ulanzi UI also serves port 80) must never pass for the selected one.
app_process_running() { # path-prefix
    for apr_p in /proc/[0-9]*; do
        apr_e="$("$BB" readlink "$apr_p/exe" 2>/dev/null)"
        case "$apr_e" in "$1"*) return 0 ;; esac
        # The launch path (argv[0]) also counts: through a bind mount the exe
        # link may name the source directory instead.
        apr_a="$("$BB" tr '\000' '\n' < "$apr_p/cmdline" 2>/dev/null | "$BB" head -n 1)"
        case "$apr_a" in "$1"*) return 0 ;; esac
    done
    return 1
}

# Atomicstack health: its supervisor, run from the active generation, creates
# <state>/credentials/tokens on first start (wait up to 30 s); then an
# authenticated GET /api/v1/status must answer 200 with Atomicstack's JSON
# status (it carries "build") within 30 s. The control token goes into a 0600
# request file fed to nc on stdin, so it never appears in any process's
# arguments, and it is never printed or logged.
atomicstack_health() { # state-dir api-base root
    ah_tokens="$1/credentials/tokens"
    ah_req="/tmp/.tc002-health-req.$$"
    ah_out="/tmp/.tc002-health.$$"
    ah_hp="${2#http://}"; ah_hp="${ah_hp%%/*}"
    ah_host="${ah_hp%%:*}"; ah_port=80
    case "$ah_hp" in *:*) ah_port="${ah_hp##*:}" ;; esac
    ah_i=0
    while [ ! -s "$ah_tokens" ] || ! app_process_running "$3/bin/tc002-supervisor"; do
        [ "$ah_i" -ge 30 ] && return 1
        ah_i=$((ah_i + 1))
        pet_wdt
        "$BB" sleep 1
    done
    ah_tok="$("$BB" awk -F= '$1 == "control" && $2 ~ /^[0-9a-f]+$/ && length($2) == 64 { print $2; exit }' "$ah_tokens" 2>/dev/null)"
    [ -n "$ah_tok" ] || return 1
    "$BB" rm -f "$ah_req"
    # Only a shell builtin keeps the token out of every process's argv.
    case "$(command -V printf 2>/dev/null)" in *builtin*) ;; *) ah_tok=; return 1 ;; esac
    if ! ( umask 077; printf 'GET /api/v1/status HTTP/1.0\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: close\r\n\r\n' \
        "$ah_hp" "$ah_tok" > "$ah_req" ); then
        ah_tok=; "$BB" rm -f "$ah_req"; return 1
    fi
    ah_tok=
    ah_rc=1
    ah_end=$(( $("$BB" date +%s) + 30 ))
    ah_i=0
    while [ "$ah_i" -lt 30 ] && [ "$("$BB" date +%s)" -lt "$ah_end" ]; do
        "$BB" rm -f "$ah_out"
        # Status line must be 200 (401, redirects and errors fail); the body
        # after the headers must be Atomicstack's JSON status.
        # BusyBox nc closes the connection when its stdin ends, so stdin stays
        # open briefly after the request for the local API to answer.
        if { "$BB" cat "$ah_req"; "$BB" sleep 2; } | "$BB" nc -w 5 "$ah_host" "$ah_port" > "$ah_out" 2>/dev/null; [ -s "$ah_out" ] \
            && "$BB" head -n 1 "$ah_out" | "$BB" grep -q '^HTTP/1\.[01] 200 ' \
            && "$BB" awk 'b { print; exit } /^\r?$/ { b = 1 }' "$ah_out" | "$BB" head -c 1 | "$BB" grep -q '{' \
            && "$BB" grep -q '"build"' "$ah_out" 2>/dev/null \
            && app_process_running "$3/bin/tc002-supervisor"; then
            ah_rc=0
            break
        fi
        ah_i=$((ah_i + 1))
        pet_wdt
        "$BB" sleep 1
    done
    "$BB" rm -f "$ah_req" "$ah_out"
    return "$ah_rc"
}

# 3. Check the active app's HTTP API; else verify base UI/init is alive
BOOT_ACTIVE_FILE="/data/tc002/apps/boot-active"
NEED_API=0
if [ -r "$BOOT_ACTIVE_FILE" ]; then
    ba_app="$("$BB" awk -F= '$1=="app" {print $2; exit}' "$BOOT_ACTIVE_FILE" 2>/dev/null)"
    [ "$ba_app" = "awtrix" ] && NEED_API=1
    if [ "$ba_app" = "atomicstack" ]; then
        ba_state="$("$BB" awk -F= '$1=="state" {print $2; exit}' "$BOOT_ACTIVE_FILE" 2>/dev/null)"
        case "$ba_state" in
            /data/*) ;;
            *) echo "SOFTBOOT_CONFIRM_FAIL: atomicstack state directory unknown (leaving WDT armed)"; exit 1 ;;
        esac
        ba_root="$("$BB" awk -F= '$1=="root" {print $2; exit}' "$BOOT_ACTIVE_FILE" 2>/dev/null)"
        case "$ba_root" in
            /data/*) ;;
            *) echo "SOFTBOOT_CONFIRM_FAIL: atomicstack root unknown (leaving WDT armed)"; exit 1 ;;
        esac
        if ! atomicstack_health "$ba_state" http://127.0.0.1 "$ba_root"; then
            echo "SOFTBOOT_CONFIRM_FAIL: atomicstack HTTP API not ready (leaving WDT armed)"
            exit 1
        fi
    fi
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
        pet_wdt
        "$BB" sleep 1
    done
    if [ "$api_ok" -ne 1 ]; then
        echo "SOFTBOOT_CONFIRM_FAIL: awtrix HTTP API not ready (leaving WDT armed)"
        exit 1
    fi
    # The Ulanzi UI also serves port 80, so the AWTRIX daemon itself must be running.
    if [ "$ba_app" = "awtrix" ] && ! app_process_running /tmp/awtrix-release/bin/awtrix-tc002d; then
        echo "SOFTBOOT_CONFIRM_FAIL: awtrix daemon not running (leaving WDT armed)"
        exit 1
    fi
elif [ "$ba_app" != "atomicstack" ]; then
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

# Root filesystem: this boot is confirmed, so the next one may use the persistent
# upper layer again; a reset or retired shadowed sets are deleted in the background.
ROOTFS_DIR=/data/tc002/rootfs
if [ -d "$ROOTFS_DIR" ]; then
    "$BB" rm -f "$ROOTFS_DIR/pending" 2>/dev/null || echo "SOFTBOOT_CONFIRM_WARN: could not clear rootfs pending"
    "$BB" sync
    if [ -d "$ROOTFS_DIR/trash" ]; then
        ( "$BB" rm -rf "$ROOTFS_DIR/trash" && "$BB" sync ) </dev/null >/dev/null 2>&1 &
    fi
fi

# Tell the user on the panel when the root is not the plain persistent one
# (held, safe, files restored). Only AWTRIX shows it; held is left untouched.
if [ "${ba_app:-}" = "awtrix" ] && [ -x /usr/local/bin/tc002-rootfs-notice ]; then
    "$BB" mkdir -p /tmp/log 2>/dev/null
    /usr/local/bin/tc002-rootfs-notice </dev/null >/tmp/log/rootfs-notice.log 2>&1 &
fi

# Report the AWTRIX microphone MCU state for setup and end a fulfilled MCU
# consent. Facts only; never blocks last=ok.
if [ -x /usr/local/bin/tc002-mcu-report.sh ]; then
    /usr/local/bin/tc002-mcu-report.sh "$STATE_DIR" || echo "SOFTBOOT_CONFIRM_WARN: MCU report failed"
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
