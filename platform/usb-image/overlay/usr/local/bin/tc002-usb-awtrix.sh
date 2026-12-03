#!/bin/sh
# Self-contained USB AWTRIX NG launcher (zero dependency on NOR mtd3).
# Falls back cleanly to stock /bin/zkgui on first boot before AWTRIX NG is installed.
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
