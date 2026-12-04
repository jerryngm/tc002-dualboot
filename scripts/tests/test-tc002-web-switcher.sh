#!/usr/bin/env bash
set -euo pipefail

tests_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
stage1_dir="$(cd "$tests_dir/../../platform/tc002-stage1" && pwd)"
case "$(docker info --format '{{.Architecture}}')" in
    aarch64|arm64) linux_target=aarch64-linux-musl ;;
    x86_64|amd64) linux_target=x86_64-linux-musl ;;
    *) echo "Unsupported Docker host architecture" >&2; exit 1 ;;
esac

scratch="$(mktemp -d)"
cleanup() {
    for binary in "$scratch/stage1-$linux_target" "$scratch/stage1-arm-linux-musleabihf"; do
        if [[ -f "$binary" ]]; then
            unlink "$binary"
        fi
    done
    rmdir "$scratch"
}
trap cleanup EXIT
chmod 755 "$scratch"

zig=${ZIG:-zig}
for target in "$linux_target" arm-linux-musleabihf; do
    binary="$scratch/stage1-$target"
    extra_make_args=()
    if [[ "$target" == "$linux_target" ]]; then
        extra_make_args+=(SKIP_SIZE_CHECK=1)
    fi
    make -C "$stage1_dir" TARGET_ARM="$binary" \
        CC_ARM="$zig cc -target $target -DTC002_SWITCHER_TEST" \
        ${extra_make_args[@]+"${extra_make_args[@]}"} arm
    chmod 755 "$binary"
done

# Use the same pinned Linux builder as the Go host tool. Its Python client
# exercises both ELF binaries inside a disposable container and on loopback.
image="golang:1.23-bookworm@sha256:167053a2bb901972bf2c1611f8f52c44d5fe7e762e5cab213708d82c421614db"
docker run --rm --network none --cap-drop ALL --user 65534:65534 \
    -v "$tests_dir:/tests:ro" -v "$scratch:/bins:ro" "$image" \
    python3 /tests/test-tc002-web-switcher.py "/bins/stage1-$linux_target" "$@"
docker run --rm --network none --cap-drop ALL --user 65534:65534 \
    -v "$tests_dir:/tests:ro" -v "$scratch:/bins:ro" "$image" \
    python3 /tests/test-tc002-web-switcher.py "/bins/stage1-arm-linux-musleabihf" "$@"
