#!/bin/sh
# Reports the AWTRIX microphone MCU state to FAT tc002boot/mcu.status so the
# host can show it and bind an update consent to this exact chip. Run by
# tc002-softboot-confirm.sh after the health check, with TC002BOOT mounted rw:
#
#   tc002-mcu-report.sh <tc002boot dir>
#
# Only facts read from `awtrix-tc002d ctl status` are written, no secrets. It
# also ends a one-shot consent: once the chip reports AWTRIX build 13 or later
# and nothing awaits verification, the consent file is removed so share/mcu is
# no longer published. Does nothing unless the booted app is AWTRIX. Never
# fails the caller.
#
# Overrides (host test only): TC002_MCU_BB, TC002_MCU_BOOT_ACTIVE,
# TC002_MCU_CONSENT, TC002_MCU_CTL (command printing the status JSON),
# TC002_MCU_TRIES, TC002_MCU_DELAY, TC002_MCU_MAC, TC002_MCU_OK,
# TC002_MCU_RESTART (command that restarts the AWTRIX service).
if [ -n "${KSH_VERSION:-}" ] && [ -x /usr/local/bin/busybox ]; then
    exec /usr/local/bin/busybox sh "$0" "$@"
fi

FAT="${1:-}"
BB="${TC002_MCU_BB:-/usr/local/bin/busybox}"
[ -x "$BB" ] || BB=/bin/busybox
BOOT_ACTIVE="${TC002_MCU_BOOT_ACTIVE:-/data/tc002/apps/boot-active}"
CONSENT="${TC002_MCU_CONSENT:-/data/tc002/apps/awtrix-mcu-consent}"
TRIES="${TC002_MCU_TRIES:-20}"
DELAY="${TC002_MCU_DELAY:-1}"
MAC_FILE="${TC002_MCU_MAC:-/sys/class/net/wlan0/address}"
MCU_OK="${TC002_MCU_OK:-/tmp/tc002-mcu-clock-ok}"
RESTART="${TC002_MCU_RESTART:-/bin/setprop ctl.restart zkswe}"
TARGET=13

[ -n "$FAT" ] && [ -d "$FAT" ] || exit 0
[ -r "$BOOT_ACTIVE" ] && "$BB" grep -qx 'app=awtrix' "$BOOT_ACTIVE" 2>/dev/null || exit 0

ctl_status() {
    if [ -n "${TC002_MCU_CTL:-}" ]; then
        $TC002_MCU_CTL
        return
    fi
    cs_pid="$("$BB" pidof awtrix-tc002d 2>/dev/null)"
    cs_pid="${cs_pid%% *}"
    [ -n "$cs_pid" ] || return 1
    # With the web update or MCU shim, /tmp/awtrix-release exists only in the
    # daemon's mount namespace.
    "$BB" nsenter -t "$cs_pid" -m /tmp/awtrix-release/bin/awtrix-tc002d ctl status
}

# Prints "path=value" for every scalar under the top-level "mcu" object, e.g.
# mcu.version=V1.0.17, mcu.firmware.installed=13, mcu.pcm.available=true.
# A small scanner, not a full JSON parser: enough for the daemon's own output.
mcu_fields() {
    "$BB" awk '
    {
        s = s $0
    }
    END {
        n = length(s); i = 1; depth = 0; key = ""; expect = 0
        while (i <= n) {
            c = substr(s, i, 1)
            if (c == "\"") {
                j = i + 1; str = ""
                while (j <= n) {
                    d = substr(s, j, 1)
                    if (d == "\\") { str = str substr(s, j + 1, 1); j += 2; continue }
                    if (d == "\"") break
                    str = str d; j++
                }
                i = j + 1
                if (expect) { emit(str); expect = 0 } else key = str
                continue
            }
            if (c == ":") { expect = 1; i++; continue }
            if (c == "{") { path[++depth] = key; expect = 0; key = ""; i++; continue }
            if (c == "}") { depth--; i++; continue }
            if (c == "[") { arr++; expect = 0; i++; continue }
            if (c == "]") { arr--; i++; continue }
            if (c == ",") { expect = 0; i++; continue }
            if (expect && !index(" \t\r\n", c)) {
                v = ""
                while (i <= n) { d = substr(s, i, 1); if (index(",}] \t\r\n", d)) break; v = v d; i++ }
                emit(v); expect = 0
                continue
            }
            i++
        }
    }
    function emit(v,   p, k) {
        if (arr > 0 || depth < 2 || path[2] != "mcu") return
        p = ""
        for (k = 2; k <= depth; k++) p = p (p == "" ? "" : ".") path[k]
        print p "." key "=" v
    }'
}

field() { printf '%s\n' "$FIELDS" | "$BB" sed -n "s/^$1=//p" | "$BB" head -n 1; }
is_num() { case "$1" in ''|*[!0123456789]*) return 1 ;; esac; [ "${#1}" -le 10 ]; }
flag() { [ "$1" = true ] && echo 1 || echo 0; }

# The daemon learns the vendor version shortly after start; wait for it.
FIELDS=
i=0
while [ "$i" -lt "$TRIES" ]; do
    json="$(ctl_status 2>/dev/null)" && FIELDS="$(printf '%s\n' "$json" | mcu_fields)"
    [ -n "$(field mcu.version)" ] && break
    i=$((i + 1))
    [ "$i" -lt "$TRIES" ] && "$BB" sleep "$DELAY"
done

version="$(field mcu.version)"
case "$version" in *[!A-Za-z0-9._-]*) version= ;; esac
[ "${#version}" -le 32 ] || version=
installed="$(field mcu.firmware.installed)"; is_num "$installed" || installed=
build="$(field mcu.firmware.buildTag)"; is_num "$build" || build=
features="$(field mcu.firmware.features)"; is_num "$features" || features=
attempts="$(field mcu.firmware.attempts)"; is_num "$attempts" || attempts=
fw="$(field mcu.firmware.status)"
case "$fw" in *[!A-Za-z0-9_-]*) fw= ;; esac
[ "${#fw}" -le 32 ] || fw=
pcm="$(flag "$(field mcu.pcm.available)")"
stream="$(flag "$(field mcu.microphoneStream.available)")"
awaiting="$(flag "$(field mcu.firmware.awaitingVerification)")"
# The clock's identity for a consent: its Wi-Fi MAC, as the launcher checks it.
uid=""
[ -r "$MAC_FILE" ] && IFS= read -r uid < "$MAC_FILE"
uid="$(printf '%s' "$uid" | "$BB" tr -d ':' | "$BB" tr 'ABCDEF' 'abcdef')"
case "$uid" in *[!0123456789abcdef]*) uid= ;; esac
[ "${#uid}" = 12 ] || uid=
read=ok
[ -n "$version" ] || read=failed

consent=none
restart=0
if [ -f "$CONSENT" ]; then
    consent=approved
    [ -n "$fw" ] && [ "$fw" != unbundled ] && consent=published
    # One-shot: the chip now runs the target build and nothing awaits
    # verification, so stop publishing the update.
    if [ "$read" = ok ] && [ -n "$installed" ] && [ "$installed" -ge "$TARGET" ] && [ "$awaiting" = 0 ]; then
        if "$BB" rm -f "$CONSENT" 2>/dev/null; then
            "$BB" sync
            consent=done
            "$BB" rm -f "$MCU_OK" 2>/dev/null
            echo "tc002-mcu-report: chip at build $installed; consent removed" > /dev/kmsg 2>/dev/null || true
        fi
    fi
    # The consent names this clock: the launcher may publish only after the
    # live MAC matched it on this boot. The flag lives in RAM, so every boot
    # (and a drive moved to another clock) starts without it.
    c_uid="$("$BB" sed -n 's/^uid=//p' "$CONSENT" 2>/dev/null | "$BB" head -n 1)"
    if [ -f "$CONSENT" ] && [ -n "$uid" ] && [ "$c_uid" = "$uid" ] && [ ! -f "$MCU_OK" ]; then
        printf '%s\n' "$uid" > "$MCU_OK" && restart=1
    fi
fi

tmp="$FAT/mcu.status.tmp.$$"
if printf 'schema=1\nread=%s\nuid=%s\nversion=%s\ninstalled=%s\nbuild_tag=%s\nfeatures=%s\npcm=%s\nstream=%s\nfirmware=%s\nawaiting=%s\nattempts=%s\nconsent=%s\n' \
    "$read" "$uid" "$version" "$installed" "$build" "$features" "$pcm" "$stream" "$fw" "$awaiting" "$attempts" "$consent" > "$tmp" 2>/dev/null \
    && "$BB" mv -f "$tmp" "$FAT/mcu.status" 2>/dev/null; then
    "$BB" sync
else
    "$BB" rm -f "$tmp" 2>/dev/null
    echo "tc002-mcu-report: could not write mcu.status" > /dev/kmsg 2>/dev/null || true
fi
if [ "$restart" = 1 ]; then
    echo "tc002-mcu-report: clock matches the MCU consent; restarting awtrix to publish the update" > /dev/kmsg 2>/dev/null || true
    $RESTART >/dev/null 2>&1 || "$BB" rm -f "$MCU_OK"
fi
exit 0
