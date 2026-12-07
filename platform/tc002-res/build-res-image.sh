#!/bin/sh
# Builds this clock's Atomicstack res image from its own stock res backup and
# the verified Atomicstack runtime tarball, following the upstream
# runtime/tools/tc002-mkimage.sh steps. The result is a raw SquashFS padded with
# 0xFF to the 8 MiB res partition, ready for `tc002-dualboot write-res`.
#
#   build-res-image.sh <stock-res.bin> <tc002-runtime-*.tar.gz> <out-dir>
#
# Runs on the host through Docker (debian:bookworm-slim with squashfs-tools).
# Inputs are mounted read-only. Writes <out-dir>/res-atomicstack.bin and
# <out-dir>/res-atomicstack.sha256. Per-unit images are never redistributed.
set -eu

IMAGE="debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e"
RES_SIZE=8388608

[ $# -eq 3 ] || { echo "usage: $0 <stock-res.bin> <runtime.tar.gz> <out-dir>" >&2; exit 2; }
stock=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
runtime=$(cd "$(dirname "$2")" && pwd)/$(basename "$2")
mkdir -p "$3"
out=$(cd "$3" && pwd)
[ "$(wc -c < "$stock" | tr -d ' ')" -eq "$RES_SIZE" ] || { echo "stock res must be exactly $RES_SIZE bytes" >&2; exit 1; }

docker run --rm \
    -v "$stock:/in/stock-res.bin:ro" -v "$runtime:/in/runtime.tar.gz:ro" -v "$out:/out" \
    "$IMAGE" sh -euc '
command -v mksquashfs >/dev/null 2>&1 || { apt-get update -qq >/dev/null && apt-get install -y -qq squashfs-tools >/dev/null; }
W=$(mktemp -d)
RES_SIZE='"$RES_SIZE"'
unsquashfs -no-progress -d "$W/res" /in/stock-res.bin >/dev/null
[ -f "$W/res/lib/libzkgui.so" ] || { echo "stock res has no lib/libzkgui.so" >&2; exit 1; }
grep -q "/res/lib/libzkgui.so" "$W/res/etc/EasyUI.cfg" || { echo "EasyUI.cfg does not point at libzkgui.so" >&2; exit 1; }
mkdir "$W/rt" && tar --warning=no-unknown-keyword -xzf /in/runtime.tar.gz -C "$W/rt"
R=$(echo "$W"/rt/*/runtime)
[ -d "$R/zig-out/bin" ] || { echo "runtime tarball has no zig-out/bin" >&2; exit 1; }
LC_ALL=C grep -qa /res/bin "$R/zig-out/bin/tc002-supervisor" || { echo "runtime not built for /res/bin" >&2; exit 1; }
for b in tc002-supervisor tc002d tc002-netd tc002-ntfy tc002-audiod tc002-berryd busybox; do
    cp "$R/zig-out/bin/$b" "$W/res/bin/$b"; chmod 0755 "$W/res/bin/$b"
done
for s in tc002-netup.sh tc002-udhcpc.script; do
    cp "$R/boot/$s" "$W/res/bin/$s"; chmod 0755 "$W/res/bin/$s"; sh -n "$W/res/bin/$s"
done
while read -r ap; do
    [ -n "$ap" ] && [ "$ap" != busybox ] || continue
    case $ap in */*|.|..) echo "odd applet name: $ap" >&2; exit 1 ;; esac
    ln -sf busybox "$W/res/bin/$ap"
done < "$R/zig-out/bin/busybox.applets"
cp "$R/zig-out/lib/libtc002-bootstrap.so" "$W/res/lib/"; chmod 0755 "$W/res/lib/libtc002-bootstrap.so"
chmod 0755 "$W/res" "$W/res/bin" "$W/res/lib" "$W/res/etc"
sed -i "s#/res/lib/libzkgui.so#/res/lib/libtc002-bootstrap.so#" "$W/res/etc/EasyUI.cfg"
grep -q libtc002-bootstrap "$W/res/etc/EasyUI.cfg"
mksquashfs "$W/res" "$W/res.sqsh" -comp xz -b 131072 -no-xattrs -force-uid 1000 -force-gid 1000 -noappend -no-progress >/dev/null
sz=$(stat -c %s "$W/res.sqsh")
[ "$sz" -le "$RES_SIZE" ] || { echo "image is $sz bytes; res holds $RES_SIZE" >&2; exit 1; }
# Pad to the partition with 0xFF (erased NOR), so the write covers all of res.
{ cat "$W/res.sqsh"; head -c $((RES_SIZE - sz)) /dev/zero | tr "\000" "\377"; } > /out/res-atomicstack.bin
sha256sum /out/res-atomicstack.bin | cut -d" " -f1 > /out/res-atomicstack.sha256
echo "squashfs $sz bytes ($((100 * sz / RES_SIZE))% of res)"
'
