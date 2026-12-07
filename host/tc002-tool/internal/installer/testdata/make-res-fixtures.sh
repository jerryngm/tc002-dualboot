#!/bin/sh
# Regenerates the small res fixtures used by res_test.go. Run inside debian:bookworm-slim:
#   docker run --rm -v "$PWD/internal/installer/testdata:/out" debian:bookworm-slim sh /out/make-res-fixtures.sh
set -eu
apt-get update -qq >/dev/null
apt-get install -y -qq squashfs-tools >/dev/null
w=$(mktemp -d)
mkdir -p "$w/stock/lib" "$w/stock/etc" "$w/atomic/lib" "$w/atomic/etc" "$w/other/lib" "$w/other/etc"
printf 'zkgui' > "$w/stock/lib/libzkgui.so"
printf 'startupLibPath = "/res/lib/libzkgui.so"\n' > "$w/stock/etc/EasyUI.cfg"
printf 'zkgui' > "$w/atomic/lib/libzkgui.so"
printf 'boot' > "$w/atomic/lib/libtc002-bootstrap.so"
printf 'startupLibPath = "/res/lib/libtc002-bootstrap.so"\n' > "$w/atomic/etc/EasyUI.cfg"
printf 'x' > "$w/other/lib/other.so"
printf 'startupLibPath = "/res/lib/other.so"\n' > "$w/other/etc/EasyUI.cfg"
for n in stock atomic other; do
	mksquashfs "$w/$n" "/out/res-$n.sqsh" -comp xz -b 131072 -all-root -noappend -no-progress >/dev/null
done
ls -l /out
