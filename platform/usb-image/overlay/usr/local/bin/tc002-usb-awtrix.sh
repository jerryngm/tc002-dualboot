#!/bin/sh
# Self-contained USB app launcher (zero dependency on NOR mtd3), run by init as
# service zkswe. Starts the app named in boot-active (AWTRIX NG or Atomicstack)
# and falls back cleanly to stock /bin/zkgui when that app cannot start, so the
# health check fails and an unconfirmed trial or app switch rolls back.
#
# Path overrides (host test only): TC002_LAUNCH_BOOT_ACTIVE, TC002_LAUNCH_MOUNTS,
# TC002_LAUNCH_SYS_INPUT, TC002_LAUNCH_DEV_INPUT, TC002_LAUNCH_ZKGUI,
# TC002_LAUNCH_RUNDIR, TC002_LAUNCH_BB, TC002_LAUNCH_WEBUPDATE,
# TC002_LAUNCH_AWUP_HELPER, TC002_LAUNCH_AWUP_DIR, TC002_LAUNCH_RELMNT,
# TC002_LAUNCH_DEVMTD, TC002_LAUNCH_PROCMTD.
# The running USB system's /bin/sh is mksh, which lacks printf and expands
# some patterns differently; always run under BusyBox ash, as in the tests.
# mksh sets KSH_VERSION; BusyBox ash does not, so this cannot loop.
if [ -n "${KSH_VERSION:-}" ] && [ -x /usr/local/bin/busybox ]; then
    exec /usr/local/bin/busybox sh "$0" "$@"
fi
REL_SRC="/data/awtrix-ng/release"
REL_MNT="${TC002_LAUNCH_RELMNT:-/tmp/awtrix-release}"
BOOT_ACTIVE="${TC002_LAUNCH_BOOT_ACTIVE:-/data/tc002/apps/boot-active}"
MOUNTS="${TC002_LAUNCH_MOUNTS:-/proc/mounts}"
SYS_INPUT="${TC002_LAUNCH_SYS_INPUT:-/sys/class/input}"
DEV_INPUT="${TC002_LAUNCH_DEV_INPUT:-/dev/input}"
ZKGUI="${TC002_LAUNCH_ZKGUI:-/bin/zkgui}"
RUN_DIR="${TC002_LAUNCH_RUNDIR:-/tmp/tc002}"
BB="${TC002_LAUNCH_BB:-/usr/local/bin/busybox}"
WEB_UPDATE_FLAG="${TC002_LAUNCH_WEBUPDATE:-/data/tc002/apps/awtrix-web-update}"
AWUP_HELPER="${TC002_LAUNCH_AWUP_HELPER:-/usr/local/lib/tc002/awtrix-tc002-flash}"
AWUP_DIR="${TC002_LAUNCH_AWUP_DIR:-/tmp/tc002-awup}"
DEV_MTD="${TC002_LAUNCH_DEVMTD:-/dev/mtd}"
PROC_MTD="${TC002_LAUNCH_PROCMTD:-/proc/mtd}"

otg_role_protected() {
    "$BB" grep -q ' /sys/devices/soc0/soc/soc:usbotg/otg_role ' "$MOUNTS" 2>/dev/null
}

# Prints /dev/input/eventN for the input device whose name matches exactly.
find_input() { # name
    for fi_n in "$SYS_INPUT"/event*/device/name; do
        [ -r "$fi_n" ] || continue
        fi_v=""
        IFS= read -r fi_v < "$fi_n" 2>/dev/null || [ -n "$fi_v" ] || continue
        [ "$fi_v" = "$1" ] || continue
        fi_e="${fi_n%/device/name}"
        fi_e="${fi_e##*/}"
        [ -c "$DEV_INPUT/$fi_e" ] || continue
        printf '%s' "$DEV_INPUT/$fi_e"
        return 0
    done
    return 1
}

launch_atomicstack() { # root state
    as_root="$1"
    as_state="$2"
    case "$as_root" in /data/*) ;; *) return 1 ;; esac
    case "$as_state" in /data/*) ;; *) return 1 ;; esac
    for as_b in busybox tc002-supervisor tc002d tc002-netup.sh tc002-udhcpc.script; do
        [ -x "$as_root/bin/$as_b" ] || return 1
    done
    otg_role_protected || return 1
    as_keys="$(find_input soc:gpio_keys_1)" || return 1
    as_knob="$(find_input knob_key)" || return 1
    [ -n "$ANDROID_PROPERTY_WORKSPACE" ] || return 1
    ( umask 077; "$BB" mkdir -p "$as_state" ) 2>/dev/null || return 1
    "$BB" mkdir -p "$RUN_DIR" 2>/dev/null && "$BB" chmod 711 "$RUN_DIR" 2>/dev/null || return 1
    exec "$as_root/bin/tc002-supervisor" --bin-dir "$as_root/bin" --dir "$RUN_DIR" \
        --state "$as_state" --keys "$as_keys" --knob "$as_knob" --usb-role keep \
        --netup-dir "$as_root/bin"
}

# Starts the Ulanzi UI. When the internal res was switched to another app (its
# EasyUI.cfg starts a different library), the loader is pointed back at the
# stock UI kept in the same res through /tmp/EasyUI.cfg, which lasts only until
# the next boot; internal flash is never touched.
EASYUI_RES="${TC002_LAUNCH_EASYUI_RES:-/res/etc/EasyUI.cfg}"
EASYUI_TMP="${TC002_LAUNCH_EASYUI_TMP:-/tmp/EasyUI.cfg}"
start_zkgui() {
    if [ -r "$EASYUI_RES" ] && ! "$BB" grep -q '"/res/lib/libzkgui.so"' "$EASYUI_RES" 2>/dev/null; then
        "$BB" sed 's#"startupLibPath"[^,]*,#"startupLibPath":"/res/lib/libzkgui.so",#' "$EASYUI_RES" > "$EASYUI_TMP.new" 2>/dev/null \
            && "$BB" mv -f "$EASYUI_TMP.new" "$EASYUI_TMP" || "$BB" rm -f "$EASYUI_TMP.new"
    fi
    exec "$ZKGUI"
}

# The selected app cannot start. Showing the Ulanzi UI instead would look like a
# working clock whose buttons are dead (the USB kernel's input numbering differs
# from stock). Restart instead: the boot is never confirmed, so the next boot
# rolls back to the last app that worked. TC002_LAUNCH_REBOOT overrides for tests.
fail_app() { # reason
    echo "tc002-usb-launcher: $1; restarting to roll back" > /dev/kmsg 2>/dev/null || true
    "$BB" sync
    "$BB" sleep "${TC002_LAUNCH_FAIL_DELAY:-3}"
    ${TC002_LAUNCH_REBOOT:-/bin/reboot}
    # If the restart does not happen, the watchdog still ends this boot.
    exec "$BB" sleep 2147483647
}

# Selected generation from tc002-provision (missing file keeps the legacy behavior below).
if [ -r "$BOOT_ACTIVE" ]; then
    BA_GEN=""; BA_APP=""; BA_ROOT=""; BA_STATE=""
    while IFS='=' read -r ba_k ba_v; do
        case "$ba_k" in
            gen) BA_GEN="$ba_v" ;;
            app) BA_APP="$ba_v" ;;
            root) BA_ROOT="$ba_v" ;;
            state) BA_STATE="$ba_v" ;;
        esac
    done < "$BOOT_ACTIVE"
    case "$BA_APP" in
        stock)
            start_zkgui
            ;;
        atomicstack)
            launch_atomicstack "$BA_ROOT" "$BA_STATE"
            fail_app "atomicstack cannot start"
            ;;
        awtrix)
            if [ "$BA_GEN" != "legacy" ]; then
                # Non-legacy generations require the OTG role protection; without it the
                # clock restarts so the trial or switch rolls back.
                if ! otg_role_protected; then
                    fail_app "awtrix needs the OTG role protection"
                fi
            fi
            case "$BA_ROOT" in
                /data/*) [ -x "${BA_ROOT}/bin/awtrix-tc002d" ] && REL_SRC="$BA_ROOT" || fail_app "awtrix cannot start" ;;
                *) fail_app "awtrix root unknown" ;;
            esac
            ;;
        *)
            start_zkgui
            ;;
    esac
fi

# AWTRIX web update on the USB drive. AWTRIX offers it only when /proc/mtd
# names a "res" partition whose head is SquashFS with room for a release slot
# and <root>/bin/awtrix-tc002-flash exists. In a private mount namespace seen
# only by the daemon and its children, this shows it a synthetic res
# partition, hides the real MTD devices behind an empty tmpfs, and lays the
# stand-in helper (which stages the release on ext4, never on flash) over the
# generation. Any failure falls back to the plain read-only bind, where AWTRIX
# keeps web update off.
web_update_wanted() {
    [ "$BA_APP" = awtrix ] && [ -n "$BA_GEN" ] && [ "$BA_GEN" != legacy ] || return 1
    [ -x "$AWUP_HELPER" ] || return 1
    wu_v=""
    [ -r "$WEB_UPDATE_FLAG" ] && IFS= read -r wu_v < "$WEB_UPDATE_FLAG"
    [ "$wu_v" = on ]
}

# Inside the namespace: fake slot, then the release root with the helper on top.
web_update_mounts() {
    "$BB" mount -t tmpfs -o mode=755,size=64k tmpfs "$DEV_MTD" || return 1
    # 96-byte SquashFS superblock head: magic "hsqs", bytes_used=96 at offset 40.
    { printf 'hsqs'; "$BB" head -c 36 /dev/zero; printf '\140'; "$BB" head -c 55 /dev/zero; } > "$DEV_MTD/mtd9ro" || return 1
    "$BB" mkdir -p "$AWUP_DIR/shim/bin" || return 1
    printf 'mtd9: 01000000 00010000 "res"\n' > "$AWUP_DIR/mtd" || return 1
    "$BB" mount --bind "$AWUP_DIR/mtd" "$PROC_MTD" || return 1
    "$BB" cp "$AWUP_HELPER" "$AWUP_DIR/shim/bin/awtrix-tc002-flash" && "$BB" chmod 755 "$AWUP_DIR/shim/bin/awtrix-tc002-flash" || return 1
    /bin/mkdir -p "${REL_MNT}" 2>/dev/null || true
    "$BB" mount -t overlay overlay -o "lowerdir=$AWUP_DIR/shim:${REL_SRC}" "${REL_MNT}"
}

if [ -x "${REL_SRC}/bin/awtrix-tc002d" ] && [ -z "${TC002_LAUNCH_NS:-}" ] && web_update_wanted; then
    TC002_LAUNCH_NS=1 exec "$BB" unshare -m --propagation private "$BB" sh "$0" "$@"
fi

if [ -x "${REL_SRC}/bin/awtrix-tc002d" ]; then
    /bin/mkdir -p "${REL_MNT}" 2>/dev/null || true
    if [ "${TC002_LAUNCH_NS:-}" = 1 ]; then
        if web_update_mounts; then
            echo "tc002-usb-launcher: awtrix web update staged to the USB drive" > /dev/kmsg 2>/dev/null || true
        else
            echo "tc002-usb-launcher: web update setup failed; continuing without it" > /dev/kmsg 2>/dev/null || true
            "$BB" mountpoint -q "$PROC_MTD" 2>/dev/null && "$BB" umount "$PROC_MTD"
            "$BB" mountpoint -q "$DEV_MTD" 2>/dev/null && "$BB" umount "$DEV_MTD"
        fi
    fi
    if ! "$BB" grep -q " ${REL_MNT} " "$MOUNTS" 2>/dev/null; then
        "$BB" mount --bind "${REL_SRC}" "${REL_MNT}" && \
        "$BB" mount -o remount,ro,bind "${REL_MNT}" 2>/dev/null || true
    fi
    /bin/setprop sys.zkapp.state running || true
    exec "${REL_MNT}/bin/awtrix-tc002d" --root "${REL_MNT}" --data /data/awtrix-ng --boot
fi

start_zkgui
