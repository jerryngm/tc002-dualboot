#!/usr/bin/env bash
set -euo pipefail

# Host test of initramfs/tc002-provision (core cases) in a Debian container with a
# synthetic ustar archive. No device, loop mounts or privileges are needed.

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
USB_IMG_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
DOCKER_IMAGE="${TC002_TEST_IMAGE:-debian:bookworm-slim}"

for f in "${USB_IMG_DIR}/initramfs/tc002-provision" "${USB_IMG_DIR}/initramfs/init" \
         "${USB_IMG_DIR}/overlay/usr/local/bin/tc002-usb-awtrix.sh" \
         "${USB_IMG_DIR}/overlay/usr/local/bin/tc002-softboot-confirm.sh"; do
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
    res() { cat "$T/boot/provision/result.txt"; }
    ID1=aaaaaaaaaaaaaaaa; ID2=bbbbbbbbbbbbbbbb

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
    G="$T/data/tc002/apps/gens/$ID1"
    [ "$(st committed)" = legacy ] || fail "committed changed"
    [ "$(st trial)" = $ID1 ] || fail "trial not set"
    [ "$(st trial_attempted)" = 1 ] || fail "trial not marked attempted at launch"
    [ "$(st last_request)" = $ID1 ] || fail "last_request"
    [ "$(cat "$G/app")" = awtrix ] || fail "app marker"
    [ -x "$G/runtime/bin/awtrix-tc002d" ] || fail "daemon missing"
    [ ! -e "$G/runtime/share/mcu" ] && [ -f "$G/withheld/share/mcu/fw.bin" ] || fail "mcu not withheld"
    [ ! -e "$G/runtime/bin/awtrix-tc002-flash" ] && [ -f "$G/withheld/bin/awtrix-tc002-flash" ] || fail "flasher not withheld"
    grep -qx "gen=$ID1" "$T/data/tc002/apps/boot-active" || fail "boot-active gen"
    grep -qx "root=/data/tc002/apps/gens/$ID1/runtime" "$T/data/tc002/apps/boot-active" || fail "boot-active root"
    grep -q "status=staged reason=ok" "$T/boot/provision/result.txt" || fail "result: $(res)"
    [ -f "$T/boot/provision/request.done" ] && [ ! -e "$T/boot/provision/request.txt" ] || fail "request not renamed"
    [ -z "$(ls "$T/boot/provision/pkg")" ] || fail "pkg not cleaned"
    [ ! -e "$T/data/tc002/apps/gens/$ID1.partial" ] || fail "partial left"
    pass "trial staged, active and withheld items moved"

    echo "==> duplicate id is not re-applied"
    # request id already recorded; re-drop it after commit so no trial is pending
    TC002_PROV_DATA="$T/data" TC002_PROV_BOOT="$T/boot" TC002_PROV_BB=/bin/busybox TC002_PROV_LOGDEV=/dev/null sh "$PROV" commit >/dev/null
    grep -q "status=committed" "$T/boot/provision/result.txt" || fail "commit result: $(res)"
    [ "$(st committed)" = $ID1 ] || fail "commit did not promote: $(cat "$T/data/tc002/apps/state.txt")"
    [ "$(st trial)" = "" ] || fail "trial not cleared"
    [ "$(st previous)" = legacy ] || fail "previous not set"
    [ "$(st trial_attempted)" = 0 ] || fail "attempted not reset"
    stage_req $ID1; prov boot
    grep -q "reason=duplicate" "$T/boot/provision/result.txt" || fail "duplicate result: $(res)"
    [ -f "$T/boot/provision/request.done" ] && [ ! -e "$T/boot/provision/request.txt" ] || fail "dup request not renamed"
    [ -z "$(ls "$T/data/tc002/apps/gens")" ] || [ "$(ls "$T/data/tc002/apps/gens")" = "$ID1" ] || fail "dup created a generation"
    grep -qx "gen=$ID1" "$T/data/tc002/apps/boot-active" || fail "committed not active after commit"
    pass "commit promotes the trial and a duplicate id is not re-applied"

    echo "==> unconfirmed trial -> rolled_back"
    newenv; stage_req $ID1; prov boot          # boot 1 runs trial (attempted=1), never confirmed
    prov boot                                  # boot 2
    grep -q "status=rolled_back" "$T/boot/provision/result.txt" || fail "rollback result: $(res)"
    grep -q "reason=unconfirmed" "$T/boot/provision/result.txt" || fail "rollback reason"
    [ "$(st trial)" = "" ] && [ "$(st committed)" = legacy ] || fail "state after rollback"
    grep -qx "gen=legacy" "$T/data/tc002/apps/boot-active" || fail "active after rollback"
    [ -d "$T/data/tc002/apps/gens/$ID1" ] || fail "trial dir should be kept for diagnosis"
    pass "unconfirmed trial rolled back to committed"

    echo "==> digest mismatch leaves committed unchanged"
    newenv; stage_req $ID1 "$(printf "%064d" 0 | tr 0 1)"
    prov boot
    grep -q "status=failed reason=digest_mismatch" "$T/boot/provision/result.txt" || fail "digest result: $(res)"
    [ "$(st committed)" = legacy ] && [ "$(st trial)" = "" ] || fail "state changed on digest mismatch"
    [ ! -e "$T/data/tc002/apps/gens/$ID1" ] && [ ! -e "$T/data/tc002/apps/gens/$ID1.partial" ] || fail "generation left behind"
    pass "digest mismatch fails and committed is unchanged"

    echo "==> hostile archives are rejected before extraction"
    for bad in traversal.tar extra.tar; do
        newenv; use_archive "$T/$bad"; stage_req $ID1
        prov boot
        grep -q "status=failed reason=unexpected_entry" "$T/boot/provision/result.txt" || fail "$bad result: $(res)"
        [ "$(st committed)" = legacy ] && [ "$(st trial)" = "" ] || fail "$bad changed state"
        [ ! -e "$T/data/tc002/apps/gens/$ID1" ] && [ ! -e "$T/data/tc002/apps/gens/$ID1.partial" ] || fail "$bad left a generation"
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

    echo "ALL TC002-PROVISION TESTS PASSED"
'
