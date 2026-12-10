#!/bin/sh
set -eu

output_dir=$1
tool_version=$2
shift 2
# Opens the built-in drive writer only after the hardware spike passed.
raw_write_gate=${TC002_RAW_WRITE_GATE:-}
case "$raw_write_gate" in
	""|hardware-verified) ;;
	*) echo "TC002_RAW_WRITE_GATE must be empty or hardware-verified" >&2; exit 1 ;;
esac
gui_flags=""
if [ -n "$raw_write_gate" ]; then
	gui_flags="-X tc002-tool/internal/diskwriter.buildGate=$raw_write_gate"
fi

mkdir -p "$output_dir"
build_dir=$(mktemp -d "$output_dir/.tc002-cross.XXXXXX")
trap 'rm -rf "$build_dir"' EXIT

build() {
	program=$1
	output=$2
	linker_flags=$3
	echo "Building $output for $target"
	CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath \
		-ldflags="-s -w -X main.toolVersion=$tool_version $linker_flags" \
		-o "$output" "./cmd/$program"
}

for target do
	os=${target%/*}
	arch=${target#*/}
	cli="$build_dir/tc002-tool-$os-$arch"
	gui="$build_dir/tc002-dualboot-setup-$os-$arch"
	case "$os" in
		windows)
			build tc002-tool "$cli.exe" ""
			build tc002-gui "$gui.exe" "-H windowsgui $gui_flags"
			;;
		darwin)
			build tc002-tool "$cli" ""
			bundle="$build_dir/TC002 Dual-boot Setup.app"
			app="$bundle/Contents"
			mkdir -p "$app/MacOS" "$app/Resources"
			plist_ver=$(printf '%s' "${tool_version#v}" | tr -cd 'A-Za-z0-9._-')
			[ -n "$plist_ver" ] || plist_ver="dev"
			sed "s|__VERSION__|$plist_ver|g" scripts/tc002-setup-info.plist > "$app/Info.plist"
			if [ -f scripts/AppIcon.icns ]; then
				cp scripts/AppIcon.icns "$app/Resources/AppIcon.icns"
			fi
			build tc002-gui "$app/MacOS/tc002-dualboot-setup" "$gui_flags"
			chmod 0755 "$app/MacOS/tc002-dualboot-setup"
			if [ "$(uname -s)" = "Darwin" ] && command -v codesign >/dev/null 2>&1; then
				codesign --force --sign - "$app/MacOS/tc002-dualboot-setup"
				codesign --force --sign - "$bundle"
				ditto -c -k --keepParent "$bundle" "$build_dir/tc002-dualboot-setup-$os-$arch.zip"
			else
				(cd "$build_dir" && python3 -m zipfile -c "tc002-dualboot-setup-$os-$arch.zip" "TC002 Dual-boot Setup.app")
			fi
			rm -r "$bundle"
			;;
		linux)
			build tc002-tool "$cli" ""
			build tc002-gui "$gui" "$gui_flags"
			;;
		*)
			echo "Unsupported desktop target: $target" >&2
			exit 1
			;;
	esac
done

checksum() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$@"
	else
		shasum -a 256 "$@"
	fi
}

(
	cd "$build_dir"
	checksum tc002-tool-* > SHA256SUMS.txt
	checksum tc002-dualboot-setup-* > SHA256SUMS-GUI.txt
)
mv "$build_dir"/* "$output_dir"
