#!/usr/bin/env bash
set -euo pipefail

# Host test of initramfs/tc002-rootfs and of the tc002-provision/6 rootfs key in a
# Debian container under BusyBox ash. Directories stand in for the mounts; the
# opaque-flag clearer is stubbed with a sidecar file. No privileges are needed.

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
USB_IMG_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
DOCKER_IMAGE="${TC002_TEST_IMAGE:-debian:bookworm-slim}"

for f in "${USB_IMG_DIR}/initramfs/tc002-rootfs" "${USB_IMG_DIR}/initramfs/tc002-provision" \
         "${USB_IMG_DIR}/initramfs/init" \
         "${USB_IMG_DIR}/overlay/usr/local/bin/tc002-softboot-confirm.sh"; do
    sh -n "$f"
done

docker run --rm -i -v "${USB_IMG_DIR}:/src:ro" "${DOCKER_IMAGE}" bash -euo pipefail -s <<'TEST_EOF'
apt-get update -qq >/dev/null
DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends busybox-static >/dev/null

pass() { echo "  [PASS] $*"; }
fail() { echo "  [FAIL] $*" >&2; exit 1; }

T=/tmp/rfstest
RFS=/src/initramfs/tc002-rootfs
PROV=/src/initramfs/tc002-provision
R="$T/data/tc002/rootfs"
ID1=1111111111111111
ID2=2222222222222222

# Stub for tc002-ovl-opaque: a directory is "opaque" while it holds .fake-opaque.
mkdir -p "$T/bin"
cat > "$T/bin/opaque" <<'EOF'
#!/bin/sh
[ "$1" = clear ] || exit 2
[ -e "$2/.fake-opaque" ] || exit 1
rm -f "$2/.fake-opaque"
exit 0
EOF
printf '#!/bin/sh\nexit 2\n' > "$T/bin/opaque-broken"
chmod 755 "$T/bin/opaque" "$T/bin/opaque-broken"
OPQ="$T/bin/opaque"

newenv() {
    rm -rf "$T/data" "$T/boot" "$T/proj" "$T/rw"
    mkdir -p "$T/data/tc002" "$T/boot/provision" "$T/rw/upper" "$T/rw/work" \
             "$T/proj/etc" "$T/proj/bin" "$T/proj/usr/local/bin"
    touch "$T/data/.tc002data-ready"
    echo project > "$T/proj/etc/init.rc"
    echo project > "$T/proj/bin/ssd_init.sh"
    echo project > "$T/proj/usr/local/bin/tool"
}
mode() { mkdir -p "$R"; echo "$1" > "$R/mode"; }
rfs() { # prints the selected "<upper> <work>"
    TC002_ROOTFS_DATA="$T/data" TC002_ROOTFS_BOOT="$T/boot" TC002_ROOTFS_PROJECT="$T/proj" \
    TC002_ROOTFS_TMPFS="$T/rw" TC002_ROOTFS_BB=/bin/busybox TC002_ROOTFS_PET= \
    TC002_ROOTFS_OPAQUE="${OPAQUE_CMD:-$OPQ}" TC002_ROOTFS_LOGDEV=/dev/null \
    TC002_ROOTFS_MAX="${MAX_ENTRIES:-20000}" /bin/busybox sh "$RFS" "${@:-boot}" 2>/dev/null
}
confirm() { rm -f "$R/pending"; rm -rf "$R/trash"; }   # what tc002-softboot-confirm.sh does
st() { cat "$R/status"; }
res() { cat "$T/boot/provision/result.txt" 2>/dev/null || true; }
TMPSEL="$T/rw/upper $T/rw/work"
PERSEL="$R/upper $R/work"

echo "==> clean default and existing installs"
newenv
[ "$(rfs)" = "$TMPSEL" ] || fail "clean must select the tmpfs upper"
[ ! -e "$R" ] && [ ! -e "$T/boot/provision/result.txt" ] || fail "clean install must write nothing"
rfs >/dev/null; [ ! -e "$R" ] || fail "repeated clean boot must write nothing"
pass "no mode file: tmpfs upper, no ext4 or FAT writes"

echo "==> persistent, automatic safe mode, confirm"
newenv; mode persistent
[ "$(rfs)" = "$PERSEL" ] || fail "persistent must select the ext4 upper"
[ -d "$R/upper" ] && [ -d "$R/work" ] && [ -e "$R/pending" ] || fail "persistent dirs and pending"
[ "$(stat -c %a "$R")" = 700 ] || fail "rootfs dir must be 0700"
[ "$(st)" = "rootfs=persistent rootfs_reason=ok rootfs_shadowed=0" ] || fail "status: $(st)"
grep -qx "rootfs=persistent rootfs_reason=ok rootfs_shadowed=0" "$T/boot/provision/result.txt" || fail "first persistent boot must report: $(res)"
echo edit > "$R/upper/new-file"
[ "$(rfs)" = "$TMPSEL" ] || fail "unconfirmed boot must fall back to tmpfs"
[ "$(st)" = "rootfs=safe rootfs_reason=unconfirmed_boot rootfs_shadowed=0" ] || fail "status: $(st)"
[ -f "$R/upper/new-file" ] || fail "safe mode must keep the changes on disk"
confirm
[ "$(rfs)" = "$PERSEL" ] || fail "a confirmed boot re-enables persistent"
confirm
n1="$(res | wc -l)"
for i in 1 2 3; do [ "$(rfs)" = "$PERSEL" ] || fail "repeat $i"; confirm; done
[ "$(res | wc -l)" = "$n1" ] || fail "unchanged persistent boots must not grow result.txt: $(res)"
[ -f "$R/upper/new-file" ] && [ "$(st)" = "rootfs=persistent rootfs_reason=ok rootfs_shadowed=0" ] || fail "idempotent boots"
pass "persistent selection, pending -> safe for one boot, confirm restores, repeated boots are idempotent"

echo "==> FAT safe marker"
newenv; mode persistent; rfs >/dev/null; confirm
touch "$T/boot/rootfs.safe"
[ "$(rfs)" = "$TMPSEL" ] || fail "rootfs.safe must select tmpfs"
[ ! -e "$T/boot/rootfs.safe" ] || fail "rootfs.safe must be consumed"
[ "$(st)" = "rootfs=safe rootfs_reason=safe_marker rootfs_shadowed=0" ] && res | grep -q "rootfs=safe rootfs_reason=safe_marker" || fail "safe marker status: $(st) / $(res)"
[ "$(rfs)" = "$PERSEL" ] || fail "rootfs.safe applies to one boot only"
pass "rootfs.safe gives one tmpfs boot and is consumed"

echo "==> reset"
newenv; mode persistent; rfs >/dev/null; echo mine > "$R/upper/keep-me"
touch "$T/boot/rootfs.reset"
[ "$(rfs)" = "$PERSEL" ] || fail "reset then persistent selects a fresh upper"
[ ! -e "$T/boot/rootfs.reset" ] || fail "rootfs.reset must be consumed"
[ ! -e "$R/upper/keep-me" ] && [ -f "$R/trash/upper.1/keep-me" ] && [ -d "$R/trash/work.1" ] || fail "upper and work must move to trash"
[ -e "$R/pending" ] || fail "the fresh persistent boot is pending"
res | grep -q "rootfs=persistent rootfs_reason=ok" || fail "reset must report: $(res)"
confirm; [ ! -e "$R/trash" ] || fail "confirm empties trash"
touch "$T/boot/rootfs.reset"; rfs >/dev/null; touch "$T/boot/rootfs.reset"; rfs >/dev/null
[ -d "$R/trash/upper.1" ] && [ -d "$R/trash/upper.2" ] || fail "unconfirmed resets must not collide in trash"
newenv; mode clean; mkdir -p "$R/upper"; echo x > "$R/upper/f"; touch "$R/pending" "$T/boot/rootfs.reset"
[ "$(rfs)" = "$TMPSEL" ] && [ -f "$R/trash/upper.1/f" ] && [ ! -e "$R/pending" ] || fail "reset in clean mode discards the old upper"
newenv; mode persistent; rfs >/dev/null; echo mine > "$R/upper/keep-me"; echo x > "$R/trash"
touch "$T/boot/rootfs.reset"
[ "$(rfs)" = "$TMPSEL" ] && grep -q "reason=reset_failed" "$R/status" || fail "failed reset must boot safe: $(st)"
[ -e "$T/boot/rootfs.reset" ] && [ -e "$R/pending" ] && [ -f "$R/upper/keep-me" ] || fail "failed reset must keep the marker, pending and the layer"
rm "$R/trash"
[ "$(rfs)" = "$PERSEL" ] && [ -f "$R/trash/upper.1/keep-me" ] && [ ! -e "$T/boot/rootfs.reset" ] || fail "reset must be retried: $(st)"
pass "rootfs.reset moves upper/work into trash with one rename each and clears pending; a failed reset is retried"

echo "==> project files always win"
newenv; mode persistent; rfs >/dev/null; confirm
U="$R/upper"
mkdir -p "$U/etc" "$U/bin" "$U/usr/local"
echo user > "$U/etc/init.rc"                     # user copy of a project file
# Whiteout over a project file: a 0/0 char device; a FIFO where mknod is denied
# (some container runtimes), since tc002-rootfs treats every non-directory alike.
mknod "$U/bin/ssd_init.sh" c 0 0 2>/dev/null || mkfifo "$U/bin/ssd_init.sh"
touch "$U/usr/local/.fake-opaque"                # opaque directory over a project dir
echo user > "$U/usr/local/bin"                   # file over a project directory
echo user > "$U/etc/user.conf"                   # not a project path
touch "$U/etc/.fake-opaque-not"                  # unrelated dotfile
[ "$(rfs)" = "$PERSEL" ] || fail "shadowing boot must stay persistent: $(st)"
S="$R/shadowed/1"
[ "$(cat "$S/root/etc/init.rc")" = user ] && { [ -c "$S/root/bin/ssd_init.sh" ] || [ -p "$S/root/bin/ssd_init.sh" ]; } && [ -f "$S/root/usr/local/bin" ] || fail "entries not moved to shadowed: $(ls -R "$R/shadowed")"
[ ! -e "$U/etc/init.rc" ] && [ ! -e "$U/bin/ssd_init.sh" ] && [ ! -e "$U/usr/local/bin" ] || fail "project paths still covered"
[ ! -e "$U/usr/local/.fake-opaque" ] && [ -d "$U/usr/local" ] || fail "opaque flag not cleared"
[ -f "$U/etc/user.conf" ] || fail "non-project user file must stay"
grep -qx "opaque /usr/local" "$S/list" && grep -qx "moved /etc/init.rc" "$S/list" || fail "list: $(cat "$S/list")"
[ "$(st)" = "rootfs=persistent rootfs_reason=ok rootfs_shadowed=4" ] || fail "status: $(st)"
res | grep -q "rootfs_shadowed=4" || fail "shadowing must report: $(res)"
confirm
[ "$(rfs)" = "$PERSEL" ] && [ "$(st)" = "rootfs=persistent rootfs_reason=ok rootfs_shadowed=0" ] && [ ! -e "$R/shadowed/2" ] || fail "second boot must shadow nothing"
confirm
for i in 1 2 3 4 5; do echo user > "$U/etc/init.rc"; rfs >/dev/null; confirm; done
[ "$(ls "$R/shadowed" | sort -n | tr "\n" " ")" = "4 5 6 " ] || fail "only the newest 3 sets are kept: $(ls "$R/shadowed")"
pass "files, whiteouts, opaque dirs and non-dirs over project paths are moved aside; newest 3 sets kept"

echo "==> fallbacks never block the boot"
newenv; mode persistent; rm "$T/data/.tc002data-ready"
[ "$(rfs)" = "$TMPSEL" ] && [ "$(st)" = "rootfs=safe rootfs_reason=data_unusable rootfs_shadowed=0" ] || fail "unready data: $(st)"
newenv; mode persistent; echo x > "$R/upper"
[ "$(rfs)" = "$TMPSEL" ] && grep -q "reason=data_unusable" "$R/status" || fail "unusable upper path: $(st)"
newenv; mode persistent; rfs >/dev/null; confirm; mkdir -p "$R/upper/usr/local"; touch "$R/upper/usr/local/.fake-opaque"
OPAQUE_CMD="$T/bin/opaque-broken"
[ "$(rfs)" = "$TMPSEL" ] && grep -q "reason=shadow_failed" "$R/status" || fail "opaque tool failure: $(st)"
OPAQUE_CMD=
newenv; mode bogus
[ "$(rfs)" = "$TMPSEL" ] && [ "$(st)" = "rootfs=clean rootfs_reason=bad_mode rootfs_shadowed=0" ] || fail "bad mode: $(st)"
newenv; mode persistent; rm -rf "$T/boot"
[ "$(rfs)" = "$PERSEL" ] || fail "missing FAT dir must not matter"
newenv; mode persistent; rfs >/dev/null; mode clean
[ "$(rfs)" = "$TMPSEL" ] && [ -d "$R/upper" ] && [ ! -e "$R/pending" ] || fail "persistent -> clean keeps upper, drops pending"
res | grep -q "rootfs=clean rootfs_reason=ok" || fail "mode change must report: $(res)"
newenv; mode persistent; rm "$T/data/.tc002data-ready"
for i in 1 2 3; do rfs >/dev/null; done
[ "$(res | grep -c data_unusable)" = 1 ] || fail "a repeating state is reported once: $(res)"
newenv; mode persistent
MAX_ENTRIES=2
[ "$(rfs)" = "$TMPSEL" ] && grep -q "reason=shadow_failed" "$R/status" || fail "entry cap must not skip project paths: $(st)"
MAX_ENTRIES=
newenv; mode persistent; [ "$(rfs)" = "$PERSEL" ] || fail "persistent before demote"
rfs demote overlay_mount_failed >/dev/null
[ "$(st)" = "rootfs=safe rootfs_reason=overlay_mount_failed rootfs_shadowed=0" ] && [ ! -e "$R/pending" ] || fail "demote: $(st)"
res | grep -q "rootfs=safe rootfs_reason=overlay_mount_failed" || fail "demote must report: $(res)"
[ "$(rfs)" = "$PERSEL" ] || fail "the boot after a demote tries persistent again"
pass "missing/unusable ext4, opaque tool failure, entry cap, bad mode file, missing FAT and a failed overlay mount fall back safely and report once"

echo "==> tc002-provision/6 rootfs key"
pnew() { rm -rf "$T/data" "$T/boot"; mkdir -p "$T/data/awtrix-ng" "$T/boot/provision/pkg"; echo "softboot=1" > "$T/cmdline"; }
prov() {
    TC002_PROV_DATA="$T/data" TC002_PROV_BOOT="$T/boot" TC002_PROV_BB=/bin/busybox \
    TC002_PROV_PET=true TC002_PROV_CMDLINE="$T/cmdline" TC002_PROV_TMP="$T" \
    TC002_PROV_LOGDEV=/dev/null TC002_PROV_ROOTPFX=/data /bin/busybox sh "$PROV" "$@" >/dev/null
}
req() { printf "schema=tc002-provision/%s\nid=%s\napps=\ndefault_app=keep\ntoolbox=keep\nrootfs=%s\n" "$1" "$2" "$3" > "$T/boot/provision/request.txt"; }
pnew; req 6 $ID1 persistent; prov boot
[ "$(cat "$R/mode")" = persistent ] && [ "$(stat -c %a "$R")" = 700 ] || fail "mode not recorded"
grep -q "id=$ID1 gen=- status=staged reason=ok toolbox=keep wifi=keep ssh=keep rootfs_mode=persistent" "$T/boot/provision/result.txt" || fail "rootfs-only request: $(res)"
req 6 $ID2 clean; prov boot
[ "$(cat "$R/mode")" = clean ] && grep -q "id=$ID2 .*rootfs_mode=clean" "$T/boot/provision/result.txt" || fail "switch to clean: $(res)"
pnew; req 5 $ID1 persistent; prov boot
[ ! -e "$R/mode" ] && grep -q "reason=bad_request" "$T/boot/provision/result.txt" || fail "/5 must refuse rootfs: $(res)"
pnew; req 6 $ID1 bogus; prov boot
[ ! -e "$R/mode" ] && grep -q "reason=bad_request" "$T/boot/provision/result.txt" || fail "unknown rootfs value: $(res)"
pnew; req 6 $ID1 keep; prov boot
[ ! -e "$R/mode" ] && grep -q "status=noop" "$T/boot/provision/result.txt" || fail "rootfs=keep alone is a noop: $(res)"
pass "/6 records clean|persistent, reports rootfs_mode, and /5 or bad values are refused"

echo "==> rc.local.d service step"
printf "#!/bin/sh\necho stock\nsetprop ctl.start zkdisp\n" > "$T/ssd_init.sh"
/bin/busybox awk -v target=ssd_init.sh -f /src/overlay/usr/local/share/tc002/rc.patch.awk "$T/ssd_init.sh" > "$T/ssd.out"
/bin/busybox sh -n "$T/ssd.out" || fail "patched ssd_init.sh syntax"
grep -q "/data/etc/rc.local.d/\*" "$T/ssd.out" && grep -q "rootfs=safe" "$T/ssd.out" || fail "rc.local.d step missing"
[ "$(grep -n "rc.local.d/\*" "$T/ssd.out" | cut -d: -f1)" -gt "$(grep -n "tc002-softboot-confirm.sh >" "$T/ssd.out" | cut -d: -f1)" ] || fail "rc.local.d must follow the project services"
# Run the generated step against a fake /data.
rm -rf /data; mkdir -p /data/etc/rc.local.d /data/tc002/rootfs /tmp/log
printf "#!/bin/sh\necho ran-b >> /tmp/rcl.out\n" > /data/etc/rc.local.d/20-b
printf "#!/bin/sh\necho ran-a >> /tmp/rcl.out\nexit 3\n" > /data/etc/rc.local.d/10-a
printf "#!/bin/sh\necho never >> /tmp/rcl.out\n" > /data/etc/rc.local.d/30-not-exec
chmod 755 /data/etc/rc.local.d/10-a /data/etc/rc.local.d/20-b
mkdir -p /usr/local/bin; ln -sf /bin/busybox /usr/local/bin/busybox
sed -n "/# User startup scripts/,/^    fi$/p" "$T/ssd.out" > "$T/step.sh"
rm -f /tmp/rcl.out; /bin/busybox sh "$T/step.sh"; sleep 1
[ "$(cat /tmp/rcl.out | tr "\n" " ")" = "ran-a ran-b " ] && grep -q "10-a exited 3" /tmp/log/rc.local.d.log || fail "rc.local.d order/failure: $(cat /tmp/rcl.out) / $(cat /tmp/log/rc.local.d.log)"
echo "rootfs=safe rootfs_reason=unconfirmed_boot rootfs_shadowed=0" > /data/tc002/rootfs/status
rm -f /tmp/rcl.out; /bin/busybox sh "$T/step.sh"; sleep 1
[ ! -e /tmp/rcl.out ] || fail "safe mode must skip rc.local.d"
pass "rc.local.d runs executable scripts in name order after project services, logs failures, skipped in safe mode"

echo "ALL TC002-ROOTFS TESTS PASSED"
TEST_EOF
