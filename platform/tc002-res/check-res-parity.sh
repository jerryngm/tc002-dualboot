#!/bin/sh
# Checks that the in-app Go builder (`tc002-tool internal build`) produces the
# same res tree as build-res-image.sh (mksquashfs), from the same inputs.
#
#   check-res-parity.sh <stock-res.bin> <tc002-runtime-*.tar.gz> [work-dir]
#
# Builds both images, extracts each with unsquashfs (Debian squashfs-tools,
# liblzma) and compares names, types, modes, uid/gid, symlink targets and
# file SHA-256s, plus the `unsquashfs -lln` listings (directory sizes and
# dates excluded). The Go image must extract without a single warning. When
# Docker allows a privileged container, the Go image is also loop-mounted by
# the Linux kernel's own squashfs/xz driver and compared again; otherwise
# that step is reported as skipped. Needs Docker; no local Go. Per-unit
# images stay in the work directory and must never be shared.
set -eu

DEBIAN="debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e"
GOIMG="golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34"

[ $# -ge 2 ] && [ $# -le 3 ] || { echo "usage: $0 <stock-res.bin> <runtime.tar.gz> [work-dir]" >&2; exit 2; }
here=$(cd "$(dirname "$0")" && pwd)
tool=$(cd "$here/../../host/tc002-tool" && pwd)
work=${3:-$(mktemp -d "${TMPDIR:-/tmp}/res-parity.XXXXXX")}
mkdir -p "$work/in" "$work/ref" "$work/go"
work=$(cd "$work" && pwd)
# Inputs are copied so that only directories are bind-mounted.
cp "$1" "$work/in/stock-res.bin"
cp "$2" "$work/in/runtime.tar.gz"

echo "== reference build (build-res-image.sh, mksquashfs)"
"$here/build-res-image.sh" "$work/in/stock-res.bin" "$work/in/runtime.tar.gz" "$work/ref"

echo "== Go build (tc002-tool internal build)"
docker run --rm -v "$tool":/src:ro -v "$work":/w -w /src -e GOFLAGS=-buildvcs=false -e GOCACHE=/tmp/gocache "$GOIMG" \
	go run ./cmd/tc002-tool internal build --stock-backup /w/in/stock-res.bin --runtime /w/in/runtime.tar.gz --out /w/go/res-atomicstack.bin

echo "== compare (unsquashfs)"
docker run --rm -v "$work":/w "$DEBIAN" sh -euc '
command -v unsquashfs >/dev/null 2>&1 || { apt-get update -qq >/dev/null && apt-get install -y -qq squashfs-tools >/dev/null 2>&1; }
tree() { (cd "$1" && find . -printf "%y %m %U:%G %p -> %l\n" | LC_ALL=C sort); }
sums() { (cd "$1" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum); }
for n in ref go; do
	img=/w/$n/res-atomicstack.bin
	[ "$(stat -c %s "$img")" -eq 8388608 ] || { echo "$n: image is not 8 MiB" >&2; exit 1; }
	if ! unsquashfs -no-progress -d /tmp/$n "$img" >/w/$n.unsquashfs.log 2>&1; then
		cat /w/$n.unsquashfs.log >&2; echo "$n: unsquashfs failed" >&2; exit 1
	fi
	unsquashfs -s "$img" > /w/$n.superblock
	tree /tmp/$n > /w/$n.tree
	sums /tmp/$n > /w/$n.sums
	# Drop directory sizes (listing encoding) and dates.
	unsquashfs -lln "$img" | awk "{ if (substr(\$1,1,1) == \"d\") \$3 = \"-\"; \$4 = \"\"; \$5 = \"\"; print }" > /w/$n.lln
done
# A clean extraction prints only the summary lines.
if grep -Eiv "^(Parallel unsquashfs|[0-9]+ inodes|created [0-9]+ |$)" /w/go.unsquashfs.log; then
	echo "Go image: unsquashfs printed warnings (above)" >&2; exit 1
fi
rc=0
for k in tree sums lln; do
	if diff -u /w/ref.$k /w/go.$k > /w/diff.$k; then echo "$k: identical ($(wc -l < /w/go.$k) lines)"; else echo "$k: DIFFERS (see $k diff)"; head -40 /w/diff.$k; rc=1; fi
done
echo "reference: $(grep -E "^Filesystem size" /w/ref.superblock)"
echo "go:        $(grep -E "^Filesystem size" /w/go.superblock)"
exit $rc
'

echo "== kernel loop mount of the Go image (privileged container)"
if docker run --rm --privileged -v "$work":/w "$DEBIAN" sh -euc '
mkdir -p /mnt/go
mount -t squashfs -o ro,loop /w/go/res-atomicstack.bin /mnt/go
(cd /mnt/go && find . -printf "%y %m %U:%G %p -> %l\n" | LC_ALL=C sort) > /w/kernel.tree
(cd /mnt/go && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum) > /w/kernel.sums
umount /mnt/go
uname -r > /w/kernel.release
' 2>"$work/kernel.err"; then
	diff -u "$work/go.tree" "$work/kernel.tree" && diff -u "$work/go.sums" "$work/kernel.sums" ||
		{ echo "kernel mount: the kernel reads a different tree" >&2; exit 1; }
	echo "kernel mount: identical tree and contents (kernel $(cat "$work/kernel.release"))"
else
	echo "kernel mount: skipped ($(tr '\n' ' ' < "$work/kernel.err"))"
fi
echo "PARITY OK. Work directory: $work"
