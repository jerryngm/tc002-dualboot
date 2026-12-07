#!/bin/sh
# Regenerates the SquashFS fixtures. Run inside debian:bookworm-slim:
#   docker run --rm -v "$PWD/internal/squashfs/testdata:/out" debian:bookworm-slim sh /out/make-fixtures.sh
set -eu
apt-get update -qq >/dev/null
apt-get install -y -qq squashfs-tools >/dev/null
w=$(mktemp -d)
mkdir -p "$w/m/bin" "$w/t/a/b" "$w/t/bin" "$w/s/x" "$w/i/bin" "$w/i/share"
seq 1 60000 > "$w/t/a/b/big.txt"
printf 'hello fragment\n' > "$w/t/a/small.txt"
printf '#!/bin/sh\necho hi\n' > "$w/t/bin/run"
chmod 0755 "$w/t/bin/run"
: > "$w/t/empty"
printf 'x' > "$w/s/x/file"
ln -s file "$w/s/x/link"
printf 'daemon-binary' > "$w/i/bin/awtrix-tc002d"
chmod 0755 "$w/i/bin/awtrix-tc002d"
printf 'config' > "$w/i/share/app.cfg"
chmod 0644 "$w/i/share/app.cfg"
printf '{}\n' > "$w/i/manifest.json"
printf 'daemon-binary' > "$w/m/bin/awtrix-tc002d"
chmod 0755 "$w/m/bin/awtrix-tc002d"
printf '{"release":"9.9.9-test","counter":42}\n' > "$w/m/manifest.json"
for n in t:tree s:symlink i:release m:awup; do
	mksquashfs "$w/${n%%:*}" "/out/${n##*:}.sqsh" -comp xz -b 131072 -all-root -noappend -no-progress >/dev/null
done
ls -l /out
