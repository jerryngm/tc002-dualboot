#!/usr/bin/env bash
set -euo pipefail

# Host test of initramfs/tc002-provision (core cases) in a Debian container with a
# synthetic ustar archive. No device, loop mounts or privileges are needed.

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
USB_IMG_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
DOCKER_IMAGE="${TC002_TEST_IMAGE:-debian:bookworm-slim}"

for f in "${USB_IMG_DIR}/initramfs/tc002-provision" "${USB_IMG_DIR}/initramfs/init" \
         "${USB_IMG_DIR}/overlay/usr/local/bin/tc002-usb-awtrix.sh" \
         "${USB_IMG_DIR}/overlay/usr/local/lib/tc002/awtrix-tc002-flash" \
         "${USB_IMG_DIR}/overlay/usr/local/bin/tc002-softboot-confirm.sh" \
         "${USB_IMG_DIR}/overlay/usr/local/bin/tc002-mcu-report.sh"; do
    sh -n "$f"
done
bash -n "${USB_IMG_DIR}/build-usb-image.sh"

docker run --rm -v "${USB_IMG_DIR}:/src:ro" "${DOCKER_IMAGE}" bash -euo pipefail -c '
    apt-get update -qq >/dev/null
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends \
        busybox-static tar >/dev/null

    pass() { echo "  [PASS] $*"; }
    fail() { echo "  [FAIL] $*" >&2; exit 1; }

    T=/tmp/provtest
    PROV=/src/initramfs/tc002-provision
    rm -rf "$T"; mkdir -p "$T"

    # Synthetic AWTRIX release as a ustar archive plus its file list.
    SRC="$T/src"
    mkdir -p "$SRC/bin" "$SRC/share/mcu" "$SRC/web"
    printf "#!/bin/sh\nexit 0\n" > "$SRC/bin/awtrix-tc002d"; chmod 755 "$SRC/bin/awtrix-tc002d"
    printf "flash" > "$SRC/bin/awtrix-tc002-flash"; chmod 755 "$SRC/bin/awtrix-tc002-flash"
    printf "mcu-blob" > "$SRC/share/mcu/fw.bin"; chmod 644 "$SRC/share/mcu/fw.bin"
    printf "<html/>" > "$SRC/web/index.html"; chmod 644 "$SRC/web/index.html"
    ( cd "$SRC" && find . -mindepth 1 | sed "s|^\./||" | sort | tar --format=ustar --owner=0 --group=0 --numeric-owner --no-recursion -cf "$T/release.tar" -T - )
    ( cd "$SRC" && for f in bin/awtrix-tc002d bin/awtrix-tc002-flash share/mcu/fw.bin web/index.html; do
        echo "$(sha256sum "$f" | cut -d" " -f1) $(stat -c %s "$f") $(stat -c %a "$f") $f"
      done ) > "$T/files.list"
    # Hostile archives: path traversal and an unlisted extra file.
    mkdir -p "$T/evil/sub"
    printf x > "$T/evil/evil"
    ( cd "$SRC" && tar --format=ustar --owner=0 --group=0 -cf "$T/traversal.tar" bin web share \
        --transform="s|^web/index.html|../evil|" )
    cp "$T/release.tar" "$T/extra.tar"
    ( cd "$T/evil" && tar --format=ustar --owner=0 --group=0 -rf "$T/extra.tar" evil )
    ARC="$T/release.tar"
    use_archive() { ARC="$1"; }

    # Fresh environment: data root, FAT dir, and env overrides.
    newenv() {
        rm -rf "$T/data" "$T/boot"
        mkdir -p "$T/data/awtrix-ng" "$T/boot/provision/pkg"
        echo "softboot=1 console=ttyS0" > "$T/cmdline"
    }
    prov() {
        TC002_PROV_DATA="$T/data" TC002_PROV_BOOT="$T/boot" TC002_PROV_BB=/bin/busybox \
        TC002_PROV_PET=true TC002_PROV_CMDLINE="$T/cmdline" \
        TC002_PROV_TMP="$T" TC002_PROV_LOGDEV=/dev/null TC002_PROV_ROOTPFX=/data \
        sh "$PROV" "$@" >/dev/null
    }
    stage_req() { # id [sha]
        local id="$1" asha asize sha
        asha="$(sha256sum "$ARC" | cut -d" " -f1)"; asize="$(stat -c %s "$ARC")"
        sha="${2:-$asha}"
        cp "$ARC" "$T/boot/provision/pkg/${asha}.tar"
        cp "$T/files.list" "$T/boot/provision/pkg/${id}.files"
        printf "schema=tc002-provision/2\nid=%s\napp=awtrix\napp_tag=v1.3.0\napp_archive=pkg/%s.tar\napp_archive_sha256=%s\napp_archive_size=%s\napp_files=pkg/%s.files\ntoolbox=keep\n" \
            "$id" "$asha" "$sha" "$asize" "$id" > "$T/boot/provision/request.txt"
    }
    stage_wifi() { # replace ; appends a Wi-Fi record to the staged request
        { printf "AWNGWIFI\001"; head -c 31 /dev/zero | tr "\0" "x"; } > "$T/wifi.rec"
        local wsha; wsha="$(sha256sum "$T/wifi.rec" | cut -d" " -f1)"
        cp "$T/wifi.rec" "$T/boot/provision/pkg/${wsha:0:32}.wifi"
        printf "wifi=set\nwifi_replace=%s\nwifi_file=pkg/%s.wifi\nwifi_sha256=%s\nwifi_size=%s\n" \
            "$1" "${wsha:0:32}" "$wsha" "$(stat -c %s "$T/wifi.rec")" >> "$T/boot/provision/request.txt"
    }
    stage_ssh() { # id keyfile ; request with app=keep toolbox=keep ssh_key=add
        local id="$1" ksha
        ksha="$(sha256sum "$2" | cut -d" " -f1)"
        cp "$2" "$T/boot/provision/pkg/${ksha:0:32}.pub"
        printf "schema=tc002-provision/2\nid=%s\napp=keep\ntoolbox=keep\nssh_key=add\nssh_key_file=pkg/%s.pub\nssh_key_sha256=%s\nssh_key_size=%s\n" \
            "$id" "${ksha:0:32}" "$ksha" "$(stat -c %s "$2")" > "$T/boot/provision/request.txt"
    }
    KEY1="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAbcdefghijklmnopqrstuvwxyz0123456789ABCDEFGH user@host"
    KEY2="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIZYXWVUTSRQPONMLKJIHGFEDCBA9876543210zyxwvutsr other"
    st() { sed -n "s/^$1=//p" "$T/data/tc002/apps/state.txt"; }
    ba() { sed -n "s/^$1=//p" "$T/data/tc002/apps/boot-active"; }
    res() { cat "$T/boot/provision/result.txt"; }
    ID1=aaaaaaaaaaaaaaaa; ID2=bbbbbbbbbbbbbbbb
    G1="$ID1-awtrix"

    echo "==> no softboot=1 -> no-op"
    newenv; echo "console=ttyS0" > "$T/cmdline"; stage_req $ID1
    prov boot
    [ -f "$T/boot/provision/request.txt" ] || fail "request consumed without softboot=1"
    [ ! -e "$T/data/tc002" ] || fail "data touched without softboot=1"
    [ ! -e "$T/boot/provision/result.txt" ] || fail "result written without softboot=1"
    pass "no softboot=1 leaves everything alone"

    echo "==> legacy resolution and release left untouched"
    newenv; mkdir -p "$T/data/awtrix-ng/release/bin"
    printf "#!/bin/sh\n" > "$T/data/awtrix-ng/release/bin/awtrix-tc002d"; chmod 755 "$T/data/awtrix-ng/release/bin/awtrix-tc002d"
    echo keep > "$T/data/awtrix-ng/settings.json"
    BEFORE="$(cd "$T/data/awtrix-ng" && find . -type f -exec sha256sum {} + | sort)"
    prov boot
    grep -qx "gen=legacy" "$T/data/tc002/apps/boot-active" || fail "legacy gen"
    grep -qx "app=awtrix" "$T/data/tc002/apps/boot-active" || fail "legacy app"
    grep -qx "root=/data/awtrix-ng/release" "$T/data/tc002/apps/boot-active" || fail "legacy root"
    rm "$T/data/awtrix-ng/release/bin/awtrix-tc002d"; prov boot
    grep -qx "app=stock" "$T/data/tc002/apps/boot-active" || fail "legacy without daemon must be stock"
    printf "#!/bin/sh\n" > "$T/data/awtrix-ng/release/bin/awtrix-tc002d"; chmod 755 "$T/data/awtrix-ng/release/bin/awtrix-tc002d"
    # trial run must not modify the legacy tree either
    stage_req $ID1; prov boot
    AFTER="$(cd "$T/data/awtrix-ng" && find . -type f -exec sha256sum {} + | sort)"
    [ "$BEFORE" = "$AFTER" ] || fail "awtrix-ng modified"
    pass "legacy resolves correctly and /data/awtrix-ng is untouched"

    echo "==> awtrix request -> trial staged, withheld moved"
    newenv; stage_req $ID1
    prov boot
    G="$T/data/tc002/apps/gens/$G1"
    [ "$(st awtrix_committed)" = legacy ] || fail "committed changed"
    [ "$(st awtrix_trial)" = $G1 ] || fail "trial not set"
    [ "$(st awtrix_attempted)" = 1 ] || fail "trial not marked attempted at launch"
    [ "$(st last_request)" = $ID1 ] || fail "last_request"
    [ "$(cat "$G/app")" = awtrix ] || fail "app marker"
    [ -x "$G/runtime/bin/awtrix-tc002d" ] || fail "daemon missing"
    [ ! -e "$G/runtime/share/mcu" ] && [ -f "$G/withheld/share/mcu/fw.bin" ] || fail "mcu not withheld"
    [ ! -e "$G/runtime/bin/awtrix-tc002-flash" ] && [ -f "$G/withheld/bin/awtrix-tc002-flash" ] || fail "flasher not withheld"
    grep -qx "gen=$G1" "$T/data/tc002/apps/boot-active" || fail "boot-active gen"
    grep -qx "root=/data/tc002/apps/gens/$G1/runtime" "$T/data/tc002/apps/boot-active" || fail "boot-active root"
    [ "$(cat "$T/boot/usb.app")" = awtrix ] || fail "/2 app=awtrix must write usb.app=awtrix"
    grep -q "status=staged reason=ok" "$T/boot/provision/result.txt" || fail "result: $(res)"
    [ -f "$T/boot/provision/request.done" ] && [ ! -e "$T/boot/provision/request.txt" ] || fail "request not renamed"
    [ -z "$(ls "$T/boot/provision/pkg")" ] || fail "pkg not cleaned"
    [ ! -e "$T/data/tc002/apps/gens/$G1.partial" ] || fail "partial left"
    pass "trial staged, active and withheld items moved"

    echo "==> duplicate id is not re-applied"
    # request id already recorded; re-drop it after commit so no trial is pending
    TC002_PROV_DATA="$T/data" TC002_PROV_BOOT="$T/boot" TC002_PROV_BB=/bin/busybox TC002_PROV_LOGDEV=/dev/null sh "$PROV" commit >/dev/null
    grep -q "status=committed" "$T/boot/provision/result.txt" || fail "commit result: $(res)"
    [ "$(st awtrix_committed)" = $G1 ] || fail "commit did not promote: $(cat "$T/data/tc002/apps/state.txt")"
    [ "$(st awtrix_trial)" = "" ] || fail "trial not cleared"
    [ "$(st awtrix_previous)" = legacy ] || fail "previous not set"
    [ "$(st awtrix_attempted)" = 0 ] || fail "attempted not reset"
    [ "$(st confirmed_app)" = awtrix ] && [ "$(st pending_app)" = "" ] || fail "commit must confirm the app"
    stage_req $ID1; prov boot
    grep -q "reason=duplicate" "$T/boot/provision/result.txt" || fail "duplicate result: $(res)"
    [ -f "$T/boot/provision/request.done" ] && [ ! -e "$T/boot/provision/request.txt" ] || fail "dup request not renamed"
    [ -z "$(ls "$T/data/tc002/apps/gens")" ] || [ "$(ls "$T/data/tc002/apps/gens")" = "$G1" ] || fail "dup created a generation"
    grep -qx "gen=$G1" "$T/data/tc002/apps/boot-active" || fail "committed not active after commit"
    pass "commit promotes the trial and a duplicate id is not re-applied"

    echo "==> unconfirmed trial -> rolled_back"
    newenv; stage_req $ID1; prov boot          # boot 1 runs trial (attempted=1), never confirmed
    prov boot                                  # boot 2
    grep -q "status=rolled_back" "$T/boot/provision/result.txt" || fail "rollback result: $(res)"
    grep -q "reason=unconfirmed" "$T/boot/provision/result.txt" || fail "rollback reason"
    [ "$(st awtrix_trial)" = "" ] && [ "$(st awtrix_committed)" = legacy ] || fail "state after rollback"
    [ "$(ba app)" = stock ] || fail "active after rollback (no legacy release -> stock)"
    [ -d "$T/data/tc002/apps/gens/$G1" ] || fail "trial dir should be kept for diagnosis"
    pass "unconfirmed trial rolled back to committed"

    echo "==> digest mismatch leaves committed unchanged"
    newenv; stage_req $ID1 "$(printf "%064d" 0 | tr 0 1)"
    prov boot
    grep -q "status=failed reason=digest_mismatch" "$T/boot/provision/result.txt" || fail "digest result: $(res)"
    [ "$(st awtrix_committed)" = legacy ] && [ "$(st awtrix_trial)" = "" ] || fail "state changed on digest mismatch"
    [ ! -e "$T/data/tc002/apps/gens/$G1" ] && [ ! -e "$T/data/tc002/apps/gens/$G1.partial" ] || fail "generation left behind"
    [ ! -e "$T/boot/usb.app" ] || fail "usb.app must not name an app that failed to stage"
    pass "digest mismatch fails and committed is unchanged"

    echo "==> hostile archives are rejected before extraction"
    for bad in traversal.tar extra.tar; do
        newenv; use_archive "$T/$bad"; stage_req $ID1
        prov boot
        grep -q "status=failed reason=unexpected_entry" "$T/boot/provision/result.txt" || fail "$bad result: $(res)"
        [ "$(st awtrix_committed)" = legacy ] && [ "$(st awtrix_trial)" = "" ] || fail "$bad changed state"
        [ ! -e "$T/data/tc002/apps/gens/$G1" ] && [ ! -e "$T/data/tc002/apps/gens/$G1.partial" ] || fail "$bad left a generation"
        [ ! -e "$T/data/tc002/evil" ] && [ ! -e "$T/data/tc002/apps/evil" ] && [ ! -e "$T/data/tc002/apps/gens/evil" ] || fail "$bad extracted outside"
    done
    use_archive "$T/release.tar"
    pass "traversal and unlisted entries fail with committed unchanged"

    echo "==> wifi=set on fresh data, then skipped when a credential exists"
    newenv; stage_req $ID1; stage_wifi 0
    prov boot
    W="$T/data/awtrix-ng/network"
    grep -q "status=staged reason=ok toolbox=keep wifi=set" "$T/boot/provision/result.txt" || fail "wifi set result: $(res)"
    cmp "$T/wifi.rec" "$W/wifi.cred" || fail "wifi.cred differs from the record"
    [ "$(stat -c %a "$W/wifi.cred")" = 600 ] && [ "$(stat -c %a "$W")" = 700 ] || fail "wifi modes"
    [ ! -e "$W/wifi.cred.tmp" ] || fail "wifi tmp left"
    [ -z "$(ls "$T/boot/provision/pkg")" ] || fail "staged .wifi left on FAT"
    # accumulate: commit appends and keeps the staging line
    TC002_PROV_DATA="$T/data" TC002_PROV_BOOT="$T/boot" TC002_PROV_BB=/bin/busybox TC002_PROV_LOGDEV=/dev/null sh "$PROV" commit >/dev/null
    grep -q "status=staged reason=ok toolbox=keep wifi=set" "$T/boot/provision/result.txt" || fail "staging line lost: $(res)"
    grep -q "status=committed reason=ok toolbox=keep wifi=keep" "$T/boot/provision/result.txt" || fail "commit line: $(res)"
    newenv; mkdir -p "$T/data/awtrix-ng/network"; printf "old" > "$T/data/awtrix-ng/network/wifi.cred"
    stage_req $ID2; stage_wifi 0
    prov boot
    grep -q "wifi=skipped" "$T/boot/provision/result.txt" || fail "wifi skipped result: $(res)"
    [ "$(cat "$T/data/awtrix-ng/network/wifi.cred")" = old ] || fail "existing wifi.cred changed"
    [ -z "$(ls "$T/boot/provision/pkg")" ] || fail "staged .wifi left on FAT after skip"
    pass "wifi credential written 0600/0700, kept when present, result.txt accumulates"

    echo "==> ssh key: add, present, append, malformed, missing file"
    AK="$T/data/tc002/ssh/authorized_keys"
    newenv; printf "%s\n" "$KEY1" > "$T/key1.pub"; stage_ssh $ID1 "$T/key1.pub"
    prov boot
    grep -q "status=staged reason=ok toolbox=keep wifi=keep ssh=added" "$T/boot/provision/result.txt" || fail "ssh add result: $(res)"
    [ "$(cat "$AK")" = "$KEY1" ] || fail "authorized_keys content"
    [ "$(stat -c %a "$AK")" = 600 ] && [ "$(stat -c %a "$T/data/tc002/ssh")" = 700 ] || fail "ssh modes"
    [ -z "$(ls "$T/boot/provision/pkg")" ] || fail ".pub left on FAT"
    [ -f "$T/boot/provision/request.done" ] || fail "ssh request not renamed"
    [ -z "$(ls -A "$T/data/tc002/ssh" | grep tmp || true)" ] || fail "ssh tmp left"
    stage_ssh $ID2 "$T/key1.pub"; prov boot
    grep -q "ssh=present" "$T/boot/provision/result.txt" || fail "ssh present result: $(res)"
    [ "$(wc -l < "$AK")" = 1 ] && [ "$(cat "$AK")" = "$KEY1" ] || fail "present rewrote file"
    printf "%s\n" "$KEY2" > "$T/key2.pub"; stage_ssh cccccccccccccccc "$T/key2.pub"; prov boot
    [ "$(wc -l < "$AK")" = 2 ] && [ "$(sed -n 1p "$AK")" = "$KEY1" ] && [ "$(sed -n 2p "$AK")" = "$KEY2" ] || fail "append: $(cat "$AK")"
    [ "$(stat -c %a "$AK")" = 600 ] || fail "append mode"
    # existing file without trailing newline gets one before the new key
    newenv; mkdir -p "$T/data/tc002/ssh"; printf "%s" "$KEY1" > "$AK"
    stage_ssh $ID1 "$T/key2.pub"; prov boot
    [ "$(wc -l < "$AK")" = 2 ] && [ "$(sed -n 1p "$AK")" = "$KEY1" ] || fail "append without trailing newline"
    for badkey in "-----BEGIN OPENSSH PRIVATE KEY-----" "command=\"x\" $KEY1" "$KEY1 x
$KEY2"; do
        newenv; printf "%s\n" "$badkey" > "$T/bad.pub"; stage_ssh $ID1 "$T/bad.pub"
        prov boot
        grep -q "status=failed reason=ssh_failed toolbox=keep wifi=keep ssh=failed" "$T/boot/provision/result.txt" || fail "bad key result: $(res)"
        [ ! -e "$AK" ] || fail "bad key written"
        [ -f "$T/boot/provision/request.done" ] && [ -z "$(ls "$T/boot/provision/pkg")" ] || fail "bad key cleanup"
    done
    newenv; printf "%s\n" "$KEY1" > "$T/key1.pub"; stage_ssh $ID1 "$T/key1.pub"
    grep -v "^ssh_key_file=" "$T/boot/provision/request.txt" > "$T/req.tmp"; cp "$T/req.tmp" "$T/boot/provision/request.txt"
    prov boot
    grep -q "reason=bad_request" "$T/boot/provision/result.txt" && [ -f "$T/boot/provision/request.rejected" ] || fail "missing ssh_key_file: $(res)"
    pass "ssh key added, deduplicated, appended; malformed rejected; missing file is bad_request"


    # ---------------------------------------------------------------- revision 3
    # Synthetic Atomicstack runtime: the flat bin/ archive the host stages.
    ASRC="$T/assrc"; mkdir -p "$ASRC/bin"
    for b in busybox tc002-audiod tc002-berryd tc002-netd tc002-ntfy tc002-supervisor tc002d tc002-netup.sh tc002-udhcpc.script; do
        printf "#!/bin/sh\necho %s\n" "$b" > "$ASRC/bin/$b"; chmod 755 "$ASRC/bin/$b"
    done
    ( cd "$ASRC" && find . -mindepth 1 | sed "s|^\./||" | sort | tar --format=ustar --owner=0 --group=0 --numeric-owner --no-recursion -cf "$T/atomicstack.tar" -T - )
    ( cd "$ASRC" && for f in bin/*; do echo "$(sha256sum "$f" | cut -d" " -f1) $(stat -c %s "$f") 755 $f"; done ) > "$T/atomicstack.list"
    cp "$T/release.tar" "$T/awtrix.tar"; cp "$T/files.list" "$T/awtrix.list"

    stage3() { # id apps default [extra request lines...]
        local id="$1" apps="$2" def="$3" a asha lsha; shift 3
        {
            printf "schema=tc002-provision/3\nid=%s\napps=%s\ndefault_app=%s\n" "$id" "$apps" "$def"
            for a in ${apps//,/ }; do
                asha="$(sha256sum "$T/$a.tar" | cut -d" " -f1)"; lsha="$(sha256sum "$T/$a.list" | cut -d" " -f1)"
                cp "$T/$a.tar" "$T/boot/provision/pkg/$asha.tar"; cp "$T/$a.list" "$T/boot/provision/pkg/$lsha.files"
                printf "%s_tag=v1.0.0\n%s_archive=pkg/%s.tar\n%s_archive_sha256=%s\n%s_archive_size=%s\n%s_files=pkg/%s.files\n" \
                    "$a" "$a" "$asha" "$a" "$asha" "$a" "$(stat -c %s "$T/$a.tar")" "$a" "$lsha"
            done
            printf "toolbox=keep\n"
            for a in "$@"; do printf "%s\n" "$a"; done
        } > "$T/boot/provision/request.txt"
    }
    # Real AWNGWIFI record: magic, version, flags, ssid_len, psk_len, 4 zero, ssid, psk, SHA-1.
    mkrec() { # out ssid open(0|1)
        local h
        if [ "$3" = 1 ]; then
            { printf "AWNGWIFI\001\001\\x$(printf %02x ${#2})\000\000\000\000\000%s" "$2"; } > "$1.body"
        else
            { printf "AWNGWIFI\001\000\\x$(printf %02x ${#2})\040\000\000\000\000%s" "$2"
              for i in $(seq 1 32); do printf "\\x$(printf %02x "$i")"; done; } > "$1.body"
        fi
        h="$(sha1sum "$1.body" | cut -d" " -f1)"
        { cat "$1.body"; printf "$(echo "$h" | sed "s/../\\\\x&/g")"; } > "$1"
    }
    add_wifi() { # record replace
        local wsha; wsha="$(sha256sum "$1" | cut -d" " -f1)"
        cp "$1" "$T/boot/provision/pkg/${wsha:0:32}.wifi"
        printf "wifi=set\nwifi_replace=%s\nwifi_file=pkg/%s.wifi\nwifi_sha256=%s\nwifi_size=%s\n" \
            "$2" "${wsha:0:32}" "$wsha" "$(stat -c %s "$1")" >> "$T/boot/provision/request.txt"
    }
    commit() { TC002_PROV_DATA="$T/data" TC002_PROV_BOOT="$T/boot" TC002_PROV_BB=/bin/busybox TC002_PROV_LOGDEV=/dev/null sh "$PROV" commit >/dev/null; }
    apps_file() { cat "$T/boot/usb.apps"; }
    GA="$ID1-atomicstack"; GW="$ID1-awtrix"
    PSKHEX="$(for i in $(seq 1 32); do printf %02x "$i"; done)"
    WPA="$T/data/misc/wifi/wpa_supplicant.conf"
    ASD="$T/data/tc002/apps/atomicstack-state"

    echo "==> /3 both apps: two trials, default_app picked and pending"
    newenv; mkrec "$T/psk.rec" MyNet 0
    stage3 $ID1 awtrix,atomicstack atomicstack atomicstack_timezone=Australia/Melbourne atomicstack_ntp=162.159.200.123
    add_wifi "$T/psk.rec" 0
    prov boot
    grep -qx "id=$ID1 gen=$GW status=staged reason=ok toolbox=keep wifi=set ssh=keep" "$T/boot/provision/result.txt" || fail "awtrix line: $(res)"
    grep -qx "id=$ID1 gen=$GA status=staged reason=ok toolbox=keep wifi=set ssh=keep" "$T/boot/provision/result.txt" || fail "atomicstack line: $(res)"
    [ "$(st awtrix_trial)" = $GW ] && [ "$(st awtrix_attempted)" = 0 ] || fail "awtrix trial state"
    [ "$(st atomicstack_trial)" = $GA ] && [ "$(st atomicstack_attempted)" = 1 ] || fail "atomicstack trial state"
    [ "$(st pending_app)" = atomicstack ] && [ "$(st confirmed_app)" = "" ] || fail "pending_app"
    [ "$(cat "$T/boot/usb.app")" = atomicstack ] || fail "usb.app"
    [ "$(cat "$T/data/tc002/apps/gens/$GA/app")" = atomicstack ] || fail "app marker"
    [ ! -e "$T/data/tc002/apps/gens/$GA/withheld" ] || fail "atomicstack has nothing withheld"
    [ "$(cat "$T/data/tc002/apps/boot-active")" = "gen=$GA
app=atomicstack
root=/data/tc002/apps/gens/$GA/runtime
state=/data/tc002/apps/atomicstack-state" ] || fail "boot-active: $(cat "$T/data/tc002/apps/boot-active")"
    [ "$(apps_file)" = "schema=1
current=atomicstack
available=awtrix,atomicstack,stock" ] || fail "usb.apps: $(apps_file)"
    [ "$(cat "$ASD/config/config.json")" = "{\"schema\":1,\"timezone\":\"Australia/Melbourne\",\"ntp_server\":\"162.159.200.123\"}" ] || fail "config.json: $(cat "$ASD/config/config.json")"
    [ "$(stat -c %a "$ASD")" = 700 ] && [ "$(stat -c %a "$ASD/config")" = 700 ] && [ "$(stat -c %a "$ASD/config/config.json")" = 600 ] || fail "settings modes"
    [ "$(cat "$WPA")" = "ctrl_interface=/dev/socket/
update_config=1

network={
	ssid=4d794e6574
	psk=$PSKHEX
}" ] || fail "wpa conf: $(cat "$WPA")"
    [ "$(stat -c %a "$WPA")" = 600 ] || fail "wpa mode"
    cmp -s "$T/psk.rec" "$T/data/awtrix-ng/network/wifi.cred" || fail "awtrix wifi.cred"
    [ -z "$(ls "$T/boot/provision/pkg")" ] || fail "pkg not cleaned: $(ls "$T/boot/provision/pkg")"
    ! grep -q "MyNet\|$PSKHEX\|/" "$T/boot/provision/result.txt" || fail "result leaks ssid, key or paths"
    pass "two trials, usb.app=atomicstack, boot-active state=, usb.apps, config, wpa conf"

    echo "==> commit confirms the app and GC keeps every app trial"
    commit
    [ "$(st atomicstack_committed)" = $GA ] && [ "$(st atomicstack_trial)" = "" ] || fail "atomicstack not promoted"
    [ "$(st confirmed_app)" = atomicstack ] && [ "$(st pending_app)" = "" ] || fail "confirmed_app"
    [ "$(st awtrix_trial)" = $GW ] && [ -d "$T/data/tc002/apps/gens/$GW" ] || fail "GC dropped the awtrix trial"
    grep -qx "id=$ID1 gen=$GA status=committed reason=ok toolbox=keep wifi=keep ssh=keep" "$T/boot/provision/result.txt" || fail "commit line: $(res)"
    prov boot
    [ "$(ba gen)" = $GA ] && [ "$(st pending_app)" = "" ] || fail "committed atomicstack reboot"
    pass "commit sets confirmed_app; the other app trial survives GC"

    echo "==> unconfirmed switch reverts usb.app and records reverted"
    echo awtrix > "$T/boot/usb.app"; prov boot
    [ "$(ba gen)" = $GW ] && [ "$(st awtrix_attempted)" = 1 ] && [ "$(st pending_app)" = awtrix ] || fail "switch boot"
    grep -qx "current=awtrix" "$T/boot/usb.apps" || fail "usb.apps current after switch"
    prov boot                                  # never confirmed
    [ "$(cat "$T/boot/usb.app")" = atomicstack ] || fail "usb.app not reverted"
    [ "$(st pending_app)" = "" ] && [ "$(st awtrix_trial)" = "" ] || fail "state after revert"
    [ "$(ba gen)" = $GA ] || fail "not back on atomicstack"
    [ "$(apps_file)" = "schema=1
current=atomicstack
available=atomicstack,stock
reverted=awtrix" ] || fail "usb.apps after revert: $(apps_file)"
    grep -q "status=rolled_back reason=unconfirmed" "$T/boot/provision/result.txt" || fail "revert result: $(res)"
    prov boot
    ! grep -q "^reverted=" "$T/boot/usb.apps" || fail "reverted must only appear on the reverting boot"
    pass "failed switch goes back to the confirmed app"

    echo "==> switching to stock and confirming"
    echo stock > "$T/boot/usb.app"; prov boot
    [ "$(ba app)" = stock ] && [ "$(st pending_app)" = stock ] || fail "stock switch"
    commit
    [ "$(st confirmed_app)" = stock ] && [ "$(st pending_app)" = "" ] || fail "stock not confirmed"
    pass "stock pick is confirmed by commit"

    echo "==> two new versions: a failed switch boots the committed app, not its trial"
    newenv
    stage3 $ID1 awtrix awtrix; prov boot; commit           # AWTRIX committed and confirmed
    stage3 $ID2 awtrix,atomicstack atomicstack; prov boot  # boot 1: Atomicstack trial
    [ "$(ba app)" = atomicstack ] && [ "$(st awtrix_trial)" = "$ID2-awtrix" ] || fail "setup of double trial"
    prov boot                                              # boot 2: Atomicstack never confirmed
    [ "$(ba app)" = awtrix ] && [ "$(ba gen)" = "$ID1-awtrix" ] || fail "revert must boot committed AWTRIX, got $(ba gen)"
    [ "$(st awtrix_trial)" = "$ID2-awtrix" ] && [ "$(st awtrix_attempted)" = 0 ] || fail "AWTRIX trial must wait"
    commit
    prov boot                                              # boot 3: the AWTRIX trial runs now
    [ "$(ba gen)" = "$ID2-awtrix" ] && [ "$(st awtrix_attempted)" = 1 ] || fail "deferred AWTRIX trial did not run"
    pass "failed switch boots the committed app; its own trial runs on a later boot"

    echo "==> selecting an app that is not available falls back"
    newenv; mkdir -p "$T/data/awtrix-ng/release/bin"
    printf "#!/bin/sh\n" > "$T/data/awtrix-ng/release/bin/awtrix-tc002d"; chmod 755 "$T/data/awtrix-ng/release/bin/awtrix-tc002d"
    echo atomicstack > "$T/boot/usb.app"; prov boot
    [ "$(ba app)" = awtrix ] && [ "$(ba gen)" = legacy ] || fail "fallback to legacy awtrix"
    [ "$(apps_file)" = "schema=1
current=awtrix
available=awtrix,stock" ] || fail "usb.apps fallback: $(apps_file)"
    [ "$(st pending_app)" = awtrix ] || fail "fallback app is pending until confirmed"
    commit
    echo bogus > "$T/boot/usb.app"; prov boot
    [ "$(ba app)" = awtrix ] && [ "$(st pending_app)" = "" ] || fail "invalid usb.app"
    stage3 $ID2 awtrix atomicstack; prov boot
    grep -q "id=$ID2 gen=- status=failed reason=bad_request" "$T/boot/provision/result.txt" || fail "unavailable default: $(res)"
    [ -f "$T/boot/provision/request.rejected" ] || fail "unavailable default not rejected"
    pass "unavailable pick falls back; unavailable default_app is bad_request"

    echo "==> revision 2 state migration keeps the existing AWTRIX"
    OLD=b1279003588d1085
    newenv; mkdir -p "$T/data/tc002/apps/gens/$OLD/runtime/bin"
    printf awtrix > "$T/data/tc002/apps/gens/$OLD/app"
    printf "#!/bin/sh\n" > "$T/data/tc002/apps/gens/$OLD/runtime/bin/awtrix-tc002d"; chmod 755 "$T/data/tc002/apps/gens/$OLD/runtime/bin/awtrix-tc002d"
    printf "committed=%s\nprevious=legacy\ntrial=\ntrial_attempted=0\nlast_request=%s\n" $OLD $OLD > "$T/data/tc002/apps/state.txt"
    printf "gen=%s\napp=awtrix\nroot=/data/tc002/apps/gens/%s/runtime\n" $OLD $OLD > "$T/data/tc002/apps/boot-active"
    prov boot
    [ "$(ba gen)" = $OLD ] && [ "$(ba app)" = awtrix ] || fail "migrated boot-active: $(cat "$T/data/tc002/apps/boot-active")"
    [ "$(st awtrix_committed)" = $OLD ] && [ "$(st awtrix_previous)" = legacy ] && [ "$(st last_request)" = $OLD ] || fail "migrated state: $(cat "$T/data/tc002/apps/state.txt")"
    [ "$(st confirmed_app)" = awtrix ] && [ "$(st pending_app)" = "" ] || fail "migrated confirmation"
    ! grep -q "^committed=\|^trial=" "$T/data/tc002/apps/state.txt" || fail "revision 2 keys left"
    [ ! -e "$T/boot/usb.app" ] && grep -qx "current=awtrix" "$T/boot/usb.apps" || fail "migrated usb.app/usb.apps"
    stage3 $ID1 atomicstack keep; prov boot
    [ "$(ba gen)" = $OLD ] || fail "keep must stay on awtrix"
    echo atomicstack > "$T/boot/usb.app"; prov boot; commit
    [ "$(st atomicstack_committed)" = $GA ] && [ "$(st awtrix_committed)" = $OLD ] && [ -d "$T/data/tc002/apps/gens/$OLD" ] || fail "GC removed the awtrix generation"
    pass "revision 2 state carries over; bare 16-hex AWTRIX generation kept"

    echo "==> atomicstack config seeding only when absent; Wi-Fi keep/open cases"
    newenv; mkdir -p "$ASD/config" "${WPA%/*}"; printf "user" > "$ASD/config/config.json"
    printf "ctrl_interface=/dev/socket/\nupdate_config=1\n\nnetwork={\n\tssid=\"home\"\n}\n" > "$WPA"; cp "$WPA" "$T/wpa.before"
    mkrec "$T/open.rec" Open 1
    stage3 $ID1 atomicstack atomicstack atomicstack_timezone=UTC; add_wifi "$T/open.rec" 0
    prov boot
    [ "$(cat "$ASD/config/config.json")" = user ] || fail "existing config.json changed"
    cmp -s "$WPA" "$T/wpa.before" || fail "wifi_replace=0 changed an existing network"
    grep -q "status=staged reason=ok toolbox=keep wifi=skipped" "$T/boot/provision/result.txt" || fail "skipped: $(res)"
    [ ! -e "$T/data/awtrix-ng/network/wifi.cred" ] || fail "awtrix wifi.cred written without awtrix in apps"
    newenv; mkrec "$T/open.rec" Open 1
    stage3 $ID1 atomicstack atomicstack; add_wifi "$T/open.rec" 0
    prov boot
    [ "$(cat "$WPA")" = "ctrl_interface=/dev/socket/
update_config=1

network={
	ssid=4f70656e
	key_mgmt=NONE
}" ] || fail "open wpa conf: $(cat "$WPA")"
    [ ! -e "$ASD/config" ] && [ -d "$ASD" ] || fail "config seeded without time settings"
    printf "ctrl_interface=/dev/socket/\n" > "$WPA"; chmod 640 "$WPA"
    mkrec "$T/psk.rec" MyNet 0; stage3 $ID2 atomicstack keep; add_wifi "$T/psk.rec" 0; prov boot
    grep -q "psk=$PSKHEX" "$WPA" && [ "$(stat -c %a "$WPA")" = 640 ] || fail "file without network must be replaced, keeping its mode"
    newenv; mkrec "$T/psk.rec" MyNet 0; head -c -1 "$T/psk.rec" > "$T/bad.rec"; printf "\377" >> "$T/bad.rec"
    stage3 $ID1 atomicstack atomicstack; add_wifi "$T/bad.rec" 1; prov boot
    grep -q "wifi=failed" "$T/boot/provision/result.txt" && [ ! -e "$WPA" ] || fail "bad SHA-1 record: $(res)"
    pass "config.json never overwritten; wpa conf: keep, open, replace and bad record"

    echo "==> /2 request mapping and /3 key separation"
    newenv; stage_req $ID1; sed -i "s/^app=awtrix$/app=atomicstack/" "$T/boot/provision/request.txt"; prov boot
    grep -q "status=failed reason=unsupported_app" "$T/boot/provision/result.txt" || fail "/2 atomicstack: $(res)"
    newenv; stage3 $ID1 awtrix awtrix app=keep; prov boot
    grep -q "reason=bad_request" "$T/boot/provision/result.txt" || fail "/3 with app= key"
    newenv; stage3 $ID1 awtrix,awtrix awtrix; prov boot
    grep -q "reason=bad_request" "$T/boot/provision/result.txt" || fail "duplicate app in apps"
    newenv; stage3 $ID1 awtrix stock; prov boot
    [ "$(cat "$T/boot/usb.app")" = stock ] && [ "$(ba app)" = stock ] && [ "$(st awtrix_attempted)" = 0 ] || fail "default stock"
    stage3 $ID2 awtrix awtrix; prov boot
    [ "$(st awtrix_trial)" = "$ID2-awtrix" ] && [ "$(ba gen)" = "$ID2-awtrix" ] || fail "new generation must replace an untried trial"
    pass "/2 mapping, strict /3 keys, stock default, untried trial replaced"

    echo "==> launcher input discovery and fallback (stubbed paths)"
    L=/src/overlay/usr/local/bin/tc002-usb-awtrix.sh
    LR=/data/tc002/apps/gens/$GA/runtime
    rm -rf /data "$T/sys" "$T/dev"; mkdir -p "$LR" /data/tc002/apps/atomicstack-state "$T/sys/event0/device" "$T/sys/event1/device" "$T/sys/event2/device" "$T/dev"
    cp -a "$ASRC/bin" "$LR/bin"
    printf "#!/bin/sh\necho \"SUP \$*\"\n" > "$LR/bin/tc002-supervisor"
    echo knob_key > "$T/sys/event0/device/name"; echo soc:gpio_keys_1 > "$T/sys/event1/device/name"; echo other > "$T/sys/event2/device/name"
    for n in 0 1 2; do mknod "$T/dev/event$n" c 13 $((64 + n)); done
    printf "gen=%s\napp=atomicstack\nroot=%s\nstate=/data/tc002/apps/atomicstack-state\n" $GA "$LR" > "$T/ba"
    printf "x /sys/devices/soc0/soc/soc:usbotg/otg_role none rw 0 0\n" > "$T/mounts"
    printf "#!/bin/sh\necho ZKGUI\n" > "$T/zkgui"; chmod 755 "$T/zkgui"
    launch() { TC002_LAUNCH_BOOT_ACTIVE="$T/ba" TC002_LAUNCH_MOUNTS="$T/mounts" TC002_LAUNCH_SYS_INPUT="$T/sys" \
        TC002_LAUNCH_DEV_INPUT="$T/dev" TC002_LAUNCH_ZKGUI="$T/zkgui" TC002_LAUNCH_RUNDIR="$T/run" \
        TC002_LAUNCH_EASYUI_RES="$T/res-easyui.cfg" TC002_LAUNCH_EASYUI_TMP="$T/tmp-easyui.cfg" \
        TC002_LAUNCH_BB=/bin/busybox ANDROID_PROPERTY_WORKSPACE="${APW-9,0}" \
        TC002_LAUNCH_FAIL_DELAY=0 TC002_LAUNCH_REBOOT="echo REBOOT" timeout 3 sh "$L"; }
    out="$(launch)"
    [ "$out" = "SUP --bin-dir $LR/bin --dir $T/run --state /data/tc002/apps/atomicstack-state --keys $T/dev/event1 --knob $T/dev/event0 --usb-role keep --netup-dir $LR/bin" ] || fail "launcher args: $out"
    [ "$(stat -c %a "$T/run")" = 711 ] || fail "run dir mode"
    : > "$T/mounts"; [ "$(launch)" = REBOOT ] || fail "no OTG protection must restart"
    printf "x /sys/devices/soc0/soc/soc:usbotg/otg_role none rw 0 0\n" > "$T/mounts"
    echo nope > "$T/sys/event0/device/name"; [ "$(launch)" = REBOOT ] || fail "missing knob must restart"
    echo knob_key > "$T/sys/event0/device/name"; APW= ; [ "$(APW= launch)" = REBOOT ] || fail "missing property workspace must restart"
    rm "$LR/bin/tc002-netup.sh"; [ "$(launch)" = REBOOT ] || fail "missing netup must restart"
    printf "gen=legacy\napp=stock\nroot=\n" > "$T/ba"; [ "$(launch)" = ZKGUI ] || fail "stock"
    printf "{\n\t\"startupLibPath\":\"/res/lib/libzkgui.so\",\n\t\"resPath\":\"/res/ui/\"\n}\n" > "$T/res-easyui.cfg"
    [ "$(launch)" = ZKGUI ] && [ ! -e "$T/tmp-easyui.cfg" ] || fail "stock res must not get a /tmp override"
    sed -i "s#libzkgui.so#libtc002-bootstrap.so#" "$T/res-easyui.cfg"
    [ "$(launch)" = ZKGUI ] || fail "stock with internal atomicstack"
    grep -q "\"startupLibPath\":\"/res/lib/libzkgui.so\"," "$T/tmp-easyui.cfg" && grep -q resPath "$T/tmp-easyui.cfg" \
        || fail "internal atomicstack res: the stock UI must be selected through /tmp: $(cat "$T/tmp-easyui.cfg" 2>/dev/null)"
    rm -rf /data
    pass "launcher finds inputs by name, passes the agreed arguments, restarts when the app cannot start, stock runs zkgui (also over an internal atomicstack res)"

    echo "==> confirm script atomicstack health check (stub HTTP server)"
    C=/src/overlay/usr/local/bin/tc002-softboot-confirm.sh
    sed -n "/^pet_wdt() {/,/^}/p;/^app_process_running() {/,/^}/p;/^atomicstack_health() {/,/^}/p" "$C" > "$T/health.sh"
    [ -s "$T/health.sh" ] || fail "health function not found"
    # Wrapper busybox: no real sleeping, and drop wget -T SEC (Debian busybox 1.35
    # segfaults on it; the device Alpine busybox handles it).
    cat > "$T/bbw" <<BBW
#!/bin/sh
[ "\$1" = sleep ] && exit 0
if [ "\$1" = wget ]; then
    n=\$#; skip=0
    for x in "\$@"; do
        if [ \$skip = 1 ]; then skip=0; continue; fi
        [ "\$x" = -T ] && { skip=1; continue; }
        set -- "\$@" "\$x"
    done
    shift \$n
fi
exec /bin/busybox "\$@"
BBW
    chmod 755 "$T/bbw"
    TOK="$(printf "%064d" 7 | tr 0 c)"
    cat > "$T/http.sh" <<HTTP
#!/bin/sh
auth=
while IFS= read -r l; do l=\$(printf %s "\$l" | tr -d "\r"); [ -z "\$l" ] && break
  case "\$l" in "Authorization: Bearer $TOK") auth=1 ;; esac; done
if [ -f "$T/zkgui-mode" ]; then printf "HTTP/1.0 200 OK\r\nContent-Length: 6\r\n\r\n\001\002ZKUI"; elif [ -n "\$auth" ]; then printf "HTTP/1.0 200 OK\r\nContent-Length: 24\r\n\r\n{\"build\":\"v0.3.8\",\"x\":1}"; else printf "HTTP/1.0 401 Unauthorized\r\nContent-Length: 0\r\n\r\n"; fi
HTTP
    chmod 755 "$T/http.sh"
    busybox nc -ll -p 18080 -e "$T/http.sh" & NCPID=$!
    sleep 1
    # A running "supervisor" from the generation root: a sleep under a symlink name.
    mkdir -p "$T/gen/bin"; printf "#!/bin/sh\nexec sleep 300\n" > "$T/gen/bin/tc002-supervisor"; chmod 755 "$T/gen/bin/tc002-supervisor"
    bash -c "exec -a $T/gen/bin/tc002-supervisor sleep 300" & SUPPID=$!
    sleep 0.3
    health() { ( BB="$T/bbw"; . "$T/health.sh"; atomicstack_health "$1" http://127.0.0.1:18080 "${2:-$T/gen}" ) 2>&1; }
    mkdir -p "$T/as/credentials"
    printf "control=%s\nadmin=%s\n" "$TOK" "$(printf "%064d" 1)" > "$T/as/credentials/tokens"
    out="$(health "$T/as")" || fail "health with the control token must pass: $out"
    [ -z "$out" ] || fail "health printed output"
    printf "control=%s\n" "$(printf "%064d" 2)" > "$T/as/credentials/tokens"
    ! health "$T/as" >/dev/null || fail "a 401 must fail"
    printf "control=%s\n" "$TOK" > "$T/as/credentials/tokens"
    touch "$T/zkgui-mode"
    ! health "$T/as" >/dev/null || fail "a 200 non-JSON page (the Ulanzi UI on port 80) must fail"
    rm "$T/zkgui-mode"
    ! health "$T/as" "$T/other-gen" >/dev/null || fail "no supervisor from the active generation must fail"
    rm "$T/as/credentials/tokens"
    ! health "$T/as" >/dev/null || fail "missing tokens must fail"
    kill $NCPID $SUPPID 2>/dev/null || true
    ! grep -n "echo.*tok\|log.*tok" "$C" | grep -vi "token is never" || fail "confirm script may print the token"
    ! grep -n "wget.*Bearer\|--header" "$C" || fail "the token must not be passed as a command argument"
    grep -q "cat .*ah_req.*| .*nc -w 5" "$C" || fail "the request must reach nc on stdin"
    [ ! -e "$T/as/credentials/tokens" ] && ! ls /tmp/.tc002-health-req.* >/dev/null 2>&1 || fail "request file left behind"
    pass "health needs the control token, Atomicstack JSON and its own supervisor; the Ulanzi UI on port 80 fails"

    echo "==> /4 web update flag, incoming web update (stub unpacker), stand-in helper"
    export TC002_PROV_AWUP="$T/awup-stub"
    cat > "$T/awup-stub" <<STUB
#!/bin/sh
echo "\$*" > "$T/awup-args"
[ -n "\${STUB_RC:-}" ] && exit "\$STUB_RC"
cp "$T/release.tar" "\$2" && cp "$T/files.list" "\$3"
STUB
    chmod 755 "$T/awup-stub"
    newenv
    printf "schema=tc002-provision/4\nid=%s\napps=\ndefault_app=keep\ntoolbox=keep\nawtrix_web_update=on\n" $ID1 > "$T/boot/provision/request.txt"
    prov boot
    [ "$(cat "$T/data/tc002/apps/awtrix-web-update")" = on ] || fail "/4 awtrix_web_update=on must write the flag"
    res | grep -q "id=$ID1 gen=- status=staged reason=ok" || fail "flag-only request must be staged: $(res)"
    printf "schema=tc002-provision/4\nid=%s\napps=\ndefault_app=keep\ntoolbox=keep\nawtrix_web_update=off\n" $ID2 > "$T/boot/provision/request.txt"
    prov boot
    [ ! -e "$T/data/tc002/apps/awtrix-web-update" ] || fail "awtrix_web_update=off must remove the flag"
    printf "schema=tc002-provision/3\nid=%s\napps=\ndefault_app=keep\ntoolbox=keep\nawtrix_web_update=on\n" cccccccccccccccc > "$T/boot/provision/request.txt"
    prov boot
    res | grep -q "id=cccccccccccccccc gen=- status=failed reason=bad_request" || fail "/3 must refuse awtrix_web_update"

    # Incoming release staged by the helper -> trial generation.
    W=dddddddddddddddd
    stage_incoming() { # id [sha-override]
        local inc="$T/data/tc002/apps/incoming" sha
        rm -rf "$inc"; mkdir -p "$inc"
        { printf hsqs; head -c 5000 /dev/urandom; } > "$inc/payload.img"
        sha="$(sha256sum "$inc/payload.img" | cut -d" " -f1)"
        printf "id=%s\nrelease=1.3.0-gabc-def\ncounter=1795821053\nsha256=%s\nsize=%s\n" "$1" "${2:-$sha}" "$(stat -c %s "$inc/payload.img")" > "$inc/request"
    }
    newenv; stage_incoming $W
    prov boot
    [ "$(st awtrix_trial)" = "$W-awtrix" ] && [ "$(st awtrix_attempted)" = 1 ] || fail "incoming must become the attempted trial"
    [ "$(ba gen)" = "$W-awtrix" ] || fail "incoming trial must be active"
    [ ! -e "$T/data/tc002/apps/incoming" ] || fail "incoming must be removed"
    [ -e "$T/data/tc002/apps/gens/$W-awtrix/withheld/bin/awtrix-tc002-flash" ] && [ ! -e "$T/data/tc002/apps/gens/$W-awtrix/runtime/share/mcu" ] || fail "withheld rules must apply"
    grep -q -- "--release 1.3.0-gabc-def --counter 1795821053" "$T/awup-args" || fail "unpacker args: $(cat "$T/awup-args")"
    res | grep -q "id=$W gen=$W-awtrix status=staged reason=ok" || fail "incoming result: $(res)"
    stage_incoming $W; prov boot
    res | grep -q "id=$W gen=- status=noop reason=duplicate" || fail "duplicate incoming id"
    [ ! -e "$T/data/tc002/apps/incoming" ] || fail "duplicate incoming must be removed"
    newenv; stage_incoming eeeeeeeeeeeeeeee "$(printf "%064d" 0)"; prov boot
    res | grep -q "id=eeeeeeeeeeeeeeee gen=eeeeeeeeeeeeeeee-awtrix status=failed reason=digest_mismatch" || fail "bad digest: $(res)"
    [ -z "$(st awtrix_trial)" ] && [ ! -e "$T/data/tc002/apps/incoming" ] || fail "bad digest must leave no trial and no incoming"
    newenv; stage_incoming ffffffffffffffff; STUB_RC=3 prov boot
    res | grep -q "id=ffffffffffffffff gen=ffffffffffffffff-awtrix status=failed reason=awup_bad" || fail "unpacker exit 3: $(res)"
    newenv; stage_incoming 1111111111111111; echo "extra=1" >> "$T/data/tc002/apps/incoming/request"; prov boot
    res | grep -q "id=1111111111111111 gen=- status=failed reason=awup_bad" || fail "bad incoming request: $(res)"
    [ ! -e "$T/data/tc002/apps/incoming" ] || fail "bad request must be removed"

    # Stand-in flash helper.
    H=/src/overlay/usr/local/lib/tc002/awtrix-tc002-flash
    cat > "$T/hbb" <<HBB
#!/bin/sh
case "\$1" in sleep) exit 0 ;; reboot) echo "REBOOT \$*" >> "$T/hlog"; exit 0 ;; esac
exec /bin/busybox "\$@"
HBB
    chmod 755 "$T/hbb"
    newenv; rm -rf "$T/upd" "$T/hlog"; mkdir -p "$T/upd" "$T/data/awtrix-ng/state"
    { head -c 147 /dev/urandom; printf hsqs; head -c 70000 /dev/urandom; } > "$T/upd/package.awup"
    HLEN=70004; HSHA="$(tail -c +148 "$T/upd/package.awup" | sha256sum | cut -d" " -f1)"
    helper() { TC002_AWUP_APPS="$T/data/tc002/apps" TC002_AWUP_PKGDIR="$T/upd" TC002_AWUP_BB="$T/hbb" \
        TC002_AWUP_REBOOT="echo REBOOTCMD" sh "$H" write-slot "$T/upd/package.awup" "$@" 2>/dev/null; }
    RESF="$T/data/awtrix-ng/state/update-result"
    TC002_AWUP_APPS="$T/data/tc002/apps" TC002_AWUP_PKGDIR="$T/upd" TC002_AWUP_BB="$T/hbb" TC002_AWUP_REBOOT="echo REBOOTCMD" \
        sh "$H" write-slot "$T/upd/package.awup" --offset 147 --length $HLEN --sha256 "$HSHA" --release 1.3.0-gabc-def \
        --counter 1795821053 --mount /tmp/awtrix-release --result "/data/awtrix-ng/state/update-result" --reboot > "$T/hout" 2>/dev/null \
        || fail "helper must succeed"
    grep -q REBOOTCMD "$T/hout" || fail "helper must reboot after success"
    I="$T/data/tc002/apps/incoming"
    [ "$(sha256sum "$I/payload.img" | cut -d" " -f1)" = "$HSHA" ] || fail "staged payload differs"
    grep -qx "release=1.3.0-gabc-def" "$I/request" && grep -qx "sha256=$HSHA" "$I/request" && grep -qx "size=$HLEN" "$I/request" \
        && grep -qx "counter=1795821053" "$I/request" && grep -Eqx "id=[0-9a-f]{16}" "$I/request" && [ "$(wc -l < "$I/request")" = 5 ] \
        || fail "helper request: $(cat "$I/request")"
    # The helper request is accepted by the provisioner (real format round trip).
    HID="$(sed -n "s/^id=//p" "$I/request")"
    prov boot
    [ "$(st awtrix_trial)" = "$HID-awtrix" ] && [ "$(st last_request)" = "$HID" ] || fail "helper request must stage a trial: $(res)"
    rm -rf "$T/hlog"
    helper --offset 147 --length $HLEN --sha256 "$(printf "%064d" 0)" --release 1.3.0-gabc-def --counter 5 --mount /x --result "$RESF" --reboot > "$T/hout" \
        && fail "bad sha must fail"
    grep -q REBOOTCMD "$T/hout" || fail "helper must reboot after a failure too"
    [ ! -e "$T/data/tc002/apps/incoming" ] && [ ! -e "$T/data/tc002/apps/incoming.partial" ] || fail "failed helper must leave no incoming"
    helper --offset 147 --length $HLEN --sha256 "$HSHA" --release "../x" --counter 5 --mount /x --result "$RESF" >/dev/null && fail "bad release name must fail"
    helper --offset 146 --length $HLEN --sha256 "$HSHA" --release r1 --counter 5 --mount /x --result "$RESF" >/dev/null && fail "non-SquashFS offset must fail"
    helper --offset 147 --length $HLEN --sha256 "$HSHA" --release r1 --counter 5 --bogus 1 --result "$RESF" >/dev/null && fail "unknown option must fail"
    ! grep -n "/dev/mtd\|mtdblock\|flash_erase\|nandwrite" "$H" | grep -v "^[0-9]*:#" || fail "helper must never reference an MTD device"
    pass "/4 web update flag; helper stages verified releases and reboots; incoming becomes a trial, bad input is refused and cleaned up"

    echo "==> launcher web update namespace (stubbed busybox)"
    L=/src/overlay/usr/local/bin/tc002-usb-awtrix.sh
    LG=bbbbbbbbbbbbbbbb-awtrix
    LR=/data/tc002/apps/gens/$LG/runtime
    rm -rf /data "$T/lw"; mkdir -p "$LR/bin" "$T/lw/rel/bin" "$T/lw/devmtd" "$T/lw/helper"
    printf "#!/bin/sh\n" > "$LR/bin/awtrix-tc002d"; chmod 755 "$LR/bin/awtrix-tc002d"
    printf "#!/bin/sh\necho \"DAEMON \$*\"\n" > "$T/lw/rel/bin/awtrix-tc002d"; chmod 755 "$T/lw/rel/bin/awtrix-tc002d"
    printf "#!/bin/sh\n" > "$T/lw/helper/flash"; chmod 755 "$T/lw/helper/flash"
    printf "x /sys/devices/soc0/soc/soc:usbotg/otg_role none rw 0 0\n" > "$T/lw/mounts"
    printf "gen=%s\napp=awtrix\nroot=%s\n" $LG "$LR" > "$T/lw/ba"
    cat > "$T/lbb" <<LBB
#!/bin/sh
case "\$1" in
    unshare) echo "UNSHARE \$2 \$3 \$4" >> "$T/lw/log"; shift 4; exec "\$@" ;;
    mount) shift; echo "MOUNT \$*" >> "$T/lw/log"
        [ "\$2" = overlay ] && echo "overlay $T/lw/rel overlay ro 0 0" >> "$T/lw/mounts"
        exit 0 ;;
    mountpoint) exit 1 ;;
esac
exec /bin/busybox "\$@"
LBB
    chmod 755 "$T/lbb"
    wlaunch() { TC002_LAUNCH_BOOT_ACTIVE="$T/lw/ba" TC002_LAUNCH_MOUNTS="$T/lw/mounts" TC002_LAUNCH_BB="$T/lbb" \
        TC002_LAUNCH_WEBUPDATE="$T/lw/flag" TC002_LAUNCH_AWUP_HELPER="$T/lw/helper/flash" TC002_LAUNCH_AWUP_DIR="$T/lw/awup" \
        TC002_LAUNCH_RELMNT="$T/lw/rel" TC002_LAUNCH_DEVMTD="$T/lw/devmtd" TC002_LAUNCH_PROCMTD="$T/lw/procmtd" \
        TC002_LAUNCH_FAIL_DELAY=0 TC002_LAUNCH_REBOOT="echo REBOOT" timeout 3 sh "$L"; }
    out="$(wlaunch)"
    [ "$out" = "DAEMON --root $T/lw/rel --data /data/awtrix-ng --boot" ] || fail "web update off: daemon args: $out"
    ! grep -q "UNSHARE\|MOUNT -t overlay" "$T/lw/log" || fail "web update off must not unshare: $(cat "$T/lw/log")"
    grep -q "MOUNT --bind $LR $T/lw/rel" "$T/lw/log" || fail "web update off keeps the read-only bind"
    echo on > "$T/lw/flag"; : > "$T/lw/log"; printf "x /sys/devices/soc0/soc/soc:usbotg/otg_role none rw 0 0\n" > "$T/lw/mounts"
    out="$(wlaunch)"
    [ "$out" = "DAEMON --root $T/lw/rel --data /data/awtrix-ng --boot" ] || fail "web update on: daemon args: $out"
    grep -qx "UNSHARE -m --propagation private" "$T/lw/log" || fail "must unshare a private mount namespace: $(cat "$T/lw/log")"
    grep -q "MOUNT -t tmpfs -o mode=755,size=64k tmpfs $T/lw/devmtd" "$T/lw/log" || fail "must hide /dev/mtd"
    grep -q "MOUNT --bind $T/lw/awup/mtd $T/lw/procmtd" "$T/lw/log" || fail "must bind the fake /proc/mtd"
    grep -q "MOUNT -t overlay overlay -o lowerdir=$T/lw/awup/shim:$LR $T/lw/rel" "$T/lw/log" || fail "must overlay the helper"
    ! grep -q "MOUNT --bind $LR" "$T/lw/log" || fail "overlay replaces the plain bind"
    [ "$(cat "$T/lw/awup/mtd")" = "mtd9: 01000000 00010000 \"res\"" ] || fail "fake /proc/mtd line"
    [ "$(stat -c %s "$T/lw/devmtd/mtd9ro")" = 96 ] && [ "$(head -c 4 "$T/lw/devmtd/mtd9ro")" = hsqs ] \
        && [ "$(od -An -tu1 -j40 -N8 "$T/lw/devmtd/mtd9ro" | tr -s " ")" = " 96 0 0 0 0 0 0 0" ] || fail "fake superblock"
    [ -x "$T/lw/awup/shim/bin/awtrix-tc002-flash" ] || fail "helper shim"
    : > "$T/lw/log"; printf "gen=legacy\napp=awtrix\nroot=%s\n" "$LR" > "$T/lw/ba"; wlaunch >/dev/null
    ! grep -q UNSHARE "$T/lw/log" || fail "legacy must never get web update"
    rm -rf /data
    pass "launcher: web update off keeps todays bind; on runs the daemon in a private namespace with a fake slot and the helper overlay"


    echo "==> /5 MCU consent request (approve, refuse, revoke)"
    MSHA=$(printf "%064d" 1); ESHA=$(printf "%064d" 2)
    stage_mcu() { # id record-body [schema]
        printf "%s" "$2" > "$T/mcu.rec"
        local s; s="$(sha256sum "$T/mcu.rec" | cut -d" " -f1)"
        cp "$T/mcu.rec" "$T/boot/provision/pkg/$1.mcu"
        printf "schema=tc002-provision/%s\nid=%s\napps=\ndefault_app=keep\ntoolbox=keep\nawtrix_mcu=approve\nawtrix_mcu_file=pkg/%s.mcu\nawtrix_mcu_sha256=%s\nawtrix_mcu_size=%s\n" \
            "${3:-5}" "$1" "$1" "$s" "$(stat -c %s "$T/mcu.rec")" > "$T/boot/provision/request.txt"
    }
    GOODREC="$(printf "schema=1\nuid=ccc4b277a6e3\nvendor=V1.0.17\ntarget=13\nmanifest_sha256=%s\nextension_sha256=%s\n" $MSHA $ESHA)"
    CONS="$T/data/tc002/apps/awtrix-mcu-consent"
    newenv; stage_mcu $ID1 "$GOODREC"; prov boot
    [ "$(cat "$CONS")" = "$GOODREC" ] || fail "consent not installed: $(res)"
    grep -q "id=$ID1 gen=- status=staged reason=ok toolbox=keep wifi=keep ssh=keep mcu=approved" "$T/boot/provision/result.txt" || fail "approve result: $(res)"
    [ -z "$(ls "$T/boot/provision/pkg")" ] || fail "consent record left on FAT"
    newenv; stage_mcu $ID1 "$(printf "%s\n" "$GOODREC" | sed s/V1.0.17/V1.0.15/)"; prov boot
    [ ! -e "$CONS" ] || fail "consent for an ineligible vendor version installed"
    grep -q "status=failed reason=mcu_failed .* mcu=failed" "$T/boot/provision/result.txt" || fail "bad record result: $(res)"
    newenv; stage_mcu $ID1 "$GOODREC$(printf "\nextra=1\n")"; prov boot
    [ ! -e "$CONS" ] || fail "record with an unknown key installed"
    newenv; stage_mcu $ID1 "$GOODREC" 4; prov boot
    [ ! -e "$CONS" ] && grep -q "reason=bad_request" "$T/boot/provision/result.txt" || fail "/4 must refuse awtrix_mcu: $(res)"
    newenv; printf "schema=tc002-provision/5\nid=%s\napps=\ndefault_app=keep\ntoolbox=keep\nawtrix_mcu=revoke\n" $ID2 > "$T/boot/provision/request.txt"
    prov boot
    [ ! -e "$CONS" ] && grep -q "reason=bad_request" "$T/boot/provision/result.txt" || fail "unknown awtrix_mcu value: $(res)"
    newenv; stage_req $ID1; prov boot; prov commit
    G="$T/data/tc002/apps/gens/$G1"
    [ ! -e "$G/runtime/share/mcu" ] && [ -f "$G/withheld/share/mcu/fw.bin" ] || fail "share/mcu must stay withheld in every generation"
    pass "/5 consent is validated and stored, refused on /4, a bad record or an unknown value, and never published by the provisioner"

    echo "==> launcher MCU publication gate (stubbed busybox)"
    MG=cccccccccccccccc-awtrix
    MR=/data/tc002/apps/gens/$MG/runtime
    MW=/data/tc002/apps/gens/$MG/withheld/share/mcu
    rm -rf /data "$T/lw"; mkdir -p "$MR/bin" "$MW" "$T/lw/rel/bin" "$T/lw/devmtd" "$T/lw/helper"
    printf "#!/bin/sh\n" > "$MR/bin/awtrix-tc002d"; chmod 755 "$MR/bin/awtrix-tc002d"
    printf "#!/bin/sh\necho \"DAEMON \$*\"\n" > "$T/lw/rel/bin/awtrix-tc002d"; chmod 755 "$T/lw/rel/bin/awtrix-tc002d"
    printf "#!/bin/sh\n" > "$T/lw/helper/flash"; chmod 755 "$T/lw/helper/flash"
    printf "{\"version\":13}\n" > "$MW/manifest.json"; printf "ext" > "$MW/extension.bin"; printf "lic" > "$MW/LICENSE.txt"
    printf "x /sys/devices/soc0/soc/soc:usbotg/otg_role none rw 0 0\n" > "$T/lw/mounts"
    printf "gen=%s\napp=awtrix\nroot=%s\n" $MG "$MR" > "$T/lw/ba"
    printf "awtrix_committed=%s\n" $MG > "$T/lw/state"
    echo ccc4b277a6e3 > "$T/lw/ok"
    mkcons() { # manifest-sha extension-sha uid
        printf "schema=1\nuid=%s\nvendor=V1.0.17\ntarget=13\nmanifest_sha256=%s\nextension_sha256=%s\n" "$3" "$1" "$2" > "$T/lw/consent"
    }
    MS="$(sha256sum "$MW/manifest.json" | cut -d" " -f1)"; ES="$(sha256sum "$MW/extension.bin" | cut -d" " -f1)"
    mlaunch() { : > "$T/lw/log"; rm -rf "$T/lw/awup"; printf "x /sys/devices/soc0/soc/soc:usbotg/otg_role none rw 0 0\n" > "$T/lw/mounts"
        TC002_LAUNCH_STATE="$T/lw/state" TC002_LAUNCH_MCU_CONSENT="$T/lw/consent" TC002_LAUNCH_MCU_OK="$T/lw/ok" wlaunch; }
    published() { grep -q "MOUNT -t overlay overlay -o lowerdir=$T/lw/awup/shim:$MR $T/lw/rel" "$T/lw/log" && [ -f "$T/lw/awup/shim/share/mcu/manifest.json" ]; }
    out="$(mlaunch)"
    [ "$out" = "DAEMON --root $T/lw/rel --data /data/awtrix-ng --boot" ] || fail "no consent: daemon args: $out"
    ! grep -q "UNSHARE" "$T/lw/log" || fail "no consent must keep the plain bind"
    mkcons "$MS" "$ES" ccc4b277a6e3
    out="$(mlaunch)"
    [ "$out" = "DAEMON --root $T/lw/rel --data /data/awtrix-ng --boot" ] && published || fail "approved, committed, matching: must publish: $(cat "$T/lw/log")"
    cmp -s "$T/lw/awup/shim/share/mcu/extension.bin" "$MW/extension.bin" && [ ! -e "$T/lw/awup/shim/bin/awtrix-tc002-flash" ] \
        || fail "shim must hold the withheld files and no web update helper when web update is off"
    ! grep -q "MOUNT -t tmpfs" "$T/lw/log" || fail "MCU alone must not fake the res slot"
    printf "awtrix_committed=%s\nawtrix_trial=%s\n" bbbbbbbbbbbbbbbb-awtrix $MG > "$T/lw/state"; mlaunch >/dev/null
    ! published || fail "a trial generation must never publish"
    printf "awtrix_committed=%s\n" $MG > "$T/lw/state"
    mkcons "$(printf "%064d" 3)" "$ES" ccc4b277a6e3; mlaunch >/dev/null
    ! published || fail "manifest digest mismatch must not publish"
    mkcons "$MS" "$ES" 001122334455; mlaunch >/dev/null
    ! published || fail "another clock must not publish"
    mkcons "$MS" "$ES" ccc4b277a6e3; rm "$T/lw/ok"; mlaunch >/dev/null
    ! published || fail "without this boot clock match the launcher must not publish"
    echo 001122334455 > "$T/lw/ok"; mlaunch >/dev/null
    ! published || fail "a clock match for another uid must not publish"
    echo ccc4b277a6e3 > "$T/lw/ok"
    rm "$MW/LICENSE.txt"; mlaunch >/dev/null
    ! published || fail "incomplete withheld set must not publish"
    printf "lic" > "$MW/LICENSE.txt"
    echo on > "$T/lw/flag"; mlaunch >/dev/null
    published && [ -x "$T/lw/awup/shim/bin/awtrix-tc002-flash" ] && grep -q "MOUNT -t tmpfs" "$T/lw/log" \
        || fail "web update and MCU together share one shim: $(cat "$T/lw/log")"
    rm -f "$T/lw/flag"
    printf "gen=legacy\napp=awtrix\nroot=%s\n" "$MR" > "$T/lw/ba"; mlaunch >/dev/null
    ! grep -q UNSHARE "$T/lw/log" || fail "legacy must never publish"
    rm -rf /data
    pass "launcher publishes share/mcu only for a committed generation, matching digests and this boot clock match"

    echo "==> MCU state report and one-shot consent removal"
    R=/src/overlay/usr/local/bin/tc002-mcu-report.sh
    rm -rf "$T/mr"; mkdir -p "$T/mr/fat"
    printf "gen=x\napp=awtrix\n" > "$T/mr/ba"; printf "CC:C4:B2:77:A6:E3\n" > "$T/mr/mac"
    mkjson() { # installed-or-empty awaiting fwstatus pcm
        local ext=""
        [ -n "$1" ] && ext=",\"installed\":$1,\"buildTag\":3690530934,\"abi\":1,\"features\":11"
        printf "{\"daemon\":{\"version\":\"1.3.0\"},\"mcu\":{\"path\":\"/dev/ttyS1\",\"version\":\"V1.0.17\",\"pcm\":{\"available\":%s,\"error\":\"\"},\"microphoneStream\":{\"available\":%s},\"firmware\":{\"status\":\"%s\",\"target\":13,\"attempts\":0,\"awaitingVerification\":%s%s},\"usbRaw\":1},\"runtime\":{\"version\":\"9.9.9\",\"uid\":\"ccc4b277a6e3\"}}\n" \
            "$4" "$4" "$3" "$2" "$ext" > "$T/mr/json"
    }
    report() { TC002_MCU_BB=/bin/busybox TC002_MCU_BOOT_ACTIVE="$T/mr/ba" TC002_MCU_CONSENT="$T/mr/consent" \
        TC002_MCU_CTL="cat $T/mr/json" TC002_MCU_MAC="$T/mr/mac" TC002_MCU_OK="$T/mr/ok" TC002_MCU_RESTART="touch $T/mr/restarted" TC002_MCU_TRIES=1 TC002_MCU_DELAY=0 sh "$R" "$T/mr/fat"; }
    ms() { sed -n "s/^$1=//p" "$T/mr/fat/mcu.status"; }
    mkjson "" false unbundled false; report
    [ "$(head -n1 "$T/mr/fat/mcu.status")" = schema=1 ] && [ "$(ms read)" = ok ] && [ "$(ms version)" = V1.0.17 ] && [ "$(ms uid)" = ccc4b277a6e3 ] && [ -z "$(ms installed)" ] \
        && [ "$(ms pcm)" = 0 ] && [ "$(ms stream)" = 0 ] && [ "$(ms firmware)" = unbundled ] && [ "$(ms consent)" = none ] \
        || fail "stock report: $(cat "$T/mr/fat/mcu.status")"
    printf "schema=1\nuid=001122334455\n" > "$T/mr/consent"; report
    [ ! -e "$T/mr/ok" ] && [ ! -e "$T/mr/restarted" ] || fail "another clock must not be marked or restarted"
    printf "schema=1\nuid=ccc4b277a6e3\n" > "$T/mr/consent"; report
    [ "$(cat "$T/mr/ok")" = ccc4b277a6e3 ] && [ -e "$T/mr/restarted" ] && [ "$(ms consent)" = approved ] || fail "matching clock must be marked and restarted once"
    rm "$T/mr/restarted"; report
    [ ! -e "$T/mr/restarted" ] || fail "restart must happen once per boot"
    rm -f "$T/mr/ok"; rm "$T/mr/mac"; report
    [ ! -e "$T/mr/ok" ] && [ ! -e "$T/mr/restarted" ] || fail "no MAC must not mark the clock"
    printf "CC:C4:B2:77:A6:E3\n" > "$T/mr/mac"; echo ccc4b277a6e3 > "$T/mr/ok"
    mkjson "" true ready false; report
    [ -f "$T/mr/consent" ] && [ "$(ms consent)" = published ] && [ "$(ms awaiting)" = 1 ] || fail "pending update must keep the consent: $(cat "$T/mr/fat/mcu.status")"
    mkjson 13 true verifying true; report
    [ -f "$T/mr/consent" ] || fail "awaiting verification must keep the consent"
    mkjson 13 false current true; report
    [ ! -e "$T/mr/consent" ] && [ ! -e "$T/mr/ok" ] && [ "$(ms consent)" = done ] && [ "$(ms installed)" = 13 ] && [ "$(ms build_tag)" = 3690530934 ] \
        && [ "$(ms pcm)" = 1 ] && [ "$(ms stream)" = 1 ] || fail "verified chip must end the consent: $(cat "$T/mr/fat/mcu.status")"
    printf "garbage" > "$T/mr/json"; report
    [ "$(ms read)" = failed ] && [ -z "$(ms version)" ] || fail "unreadable status must report read=failed"
    printf "gen=x\napp=atomicstack\n" > "$T/mr/ba"; rm "$T/mr/fat/mcu.status"; report
    [ ! -e "$T/mr/fat/mcu.status" ] || fail "no report unless AWTRIX runs"
    pass "mcu.status reports facts only; a live MAC match marks the clock in RAM and restarts awtrix once; consent ends once the chip is verified"

    echo "ALL TC002-PROVISION TESTS PASSED"
'
