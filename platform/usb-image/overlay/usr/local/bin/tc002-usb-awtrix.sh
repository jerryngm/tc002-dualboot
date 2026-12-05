#!/bin/sh
# Self-contained USB AWTRIX NG launcher (zero dependency on NOR mtd3).
# Falls back cleanly to stock /bin/zkgui on first boot before AWTRIX NG is installed.
REL_SRC="/data/awtrix-ng/release"
REL_MNT="/tmp/awtrix-release"
BOOT_ACTIVE="/data/tc002/apps/boot-active"

# Selected generation from tc002-provision (missing file keeps the legacy behavior below).
if [ -r "$BOOT_ACTIVE" ]; then
    BA_GEN=""; BA_APP=""; BA_ROOT=""
    while IFS='=' read -r ba_k ba_v; do
        case "$ba_k" in
            gen) BA_GEN="$ba_v" ;;
            app) BA_APP="$ba_v" ;;
            root) BA_ROOT="$ba_v" ;;
        esac
    done < "$BOOT_ACTIVE"
    case "$BA_APP" in
        stock)
            exec /bin/zkgui
            ;;
        awtrix)
            if [ "$BA_GEN" != "legacy" ]; then
                # Non-legacy generations require the OTG role protection; without it the
                # stock UI starts so the health check fails and the trial rolls back.
                if ! /usr/local/bin/busybox grep -q ' /sys/devices/soc0/soc/soc:usbotg/otg_role ' /proc/mounts 2>/dev/null; then
                    exec /bin/zkgui
                fi
            fi
            case "$BA_ROOT" in
                /data/*) [ -x "${BA_ROOT}/bin/awtrix-tc002d" ] && REL_SRC="$BA_ROOT" || exec /bin/zkgui ;;
                *) exec /bin/zkgui ;;
            esac
            ;;
        *)
            exec /bin/zkgui
            ;;
    esac
fi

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
