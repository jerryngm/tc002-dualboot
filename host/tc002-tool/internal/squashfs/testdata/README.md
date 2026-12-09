Fixtures made with Debian bookworm squashfs-tools (`mksquashfs -comp xz -b 131072 -all-root -noappend`).
Regenerate from host/tc002-tool: `docker run --rm -v "$PWD/internal/squashfs/testdata:/out" debian:bookworm-slim sh /out/make-fixtures.sh`

- tree.sqsh: nested dirs, a 0755 file, a multi-block file, a fragment file, an empty file.
- symlink.sqsh: contains a symlink (Walk rejects it; WalkAll reports it).
- release.sqsh: the two-file release plus manifest.json used by the installer tests.
