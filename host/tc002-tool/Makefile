GOLANG_IMAGE := golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34
DIST_DIR := dist
ASSETS_DIR := internal/assets/bins
USB_IMAGE_DIR := internal/usbimage/bins
USB_IMAGE_PIN := internal/usbimage/pinned.txt
TOOL_VERSION ?= dev

# Built-in USB image writer gate (enabled for GUI builds; marked Experimental
# for Linux and Windows in the UI). Pass RAW_WRITE_GATE= to close it.
RAW_WRITE_GATE ?= hardware-verified

# Optional local USB image for `make embed-usb-image`. It must match the
# digest in pinned.txt unless ALLOW_UNPINNED=1 (development builds only).
USB_IMAGE ?=
ALLOW_UNPINNED ?=

# Optional paths to Phase 1 & Phase 2 static ARMv7 musl binaries for embedding.
DUALBOOT_BIN ?= ../../platform/tc002-dualboot/build/tc002-dualboot
STAGE1_BIN   ?= ../../platform/tc002-stage1/tc002-stage1

PLATFORMS := \
	windows/amd64 \
	windows/arm64 \
	darwin/amd64 \
	darwin/arm64 \
	linux/amd64 \
	linux/arm64

.PHONY: test docker-test embed-assets embed-usb-image reset-placeholders cross docker-cross clean

test:
	go test -v ./...

docker-test:
	docker run --rm -v "$(CURDIR):/src" -w /src $(GOLANG_IMAGE) \
		go test -v ./...

embed-assets:
	@test -f "$(DUALBOOT_BIN)" || (echo "ERROR: missing DUALBOOT_BIN=$(DUALBOOT_BIN)" >&2; exit 1)
	@test -f "$(STAGE1_BIN)"   || (echo "ERROR: missing STAGE1_BIN=$(STAGE1_BIN)" >&2; exit 1)
	cp "$(DUALBOOT_BIN)" "$(ASSETS_DIR)/tc002-dualboot"
	cp "$(STAGE1_BIN)"   "$(ASSETS_DIR)/stage1"
	(cd "$(ASSETS_DIR)" && if command -v sha256sum >/dev/null 2>&1; then sha256sum tc002-dualboot stage1 > SHA256SUMS; else shasum -a 256 tc002-dualboot stage1 > SHA256SUMS; fi)

# Embed the pinned USB image release asset after verifying its SHA-256.
embed-usb-image:
	@set -eu; \
	url=$$(sed -n 's/^url=//p' "$(USB_IMAGE_PIN)"); \
	want=$$(sed -n 's/^sha256=//p' "$(USB_IMAGE_PIN)"); \
	tmp=$$(mktemp); trap 'rm -f "$$tmp"' EXIT; \
	if [ -n "$(USB_IMAGE)" ]; then \
		test -f "$(USB_IMAGE)" || { echo "ERROR: missing USB_IMAGE=$(USB_IMAGE)" >&2; exit 1; }; \
		cp "$(USB_IMAGE)" "$$tmp"; \
	else \
		case "$$url" in https://*/tc002-usb-boot.img.xz) ;; \
			*) echo "ERROR: $(USB_IMAGE_PIN) has no release asset yet; use USB_IMAGE=<path> ALLOW_UNPINNED=1 for a development build" >&2; exit 1;; esac; \
		curl -fsSL --proto '=https' --retry 3 -o "$$tmp" "$$url"; \
	fi; \
	if command -v sha256sum >/dev/null 2>&1; then got=$$(sha256sum "$$tmp" | cut -d' ' -f1); else got=$$(shasum -a 256 "$$tmp" | cut -d' ' -f1); fi; \
	if [ "$$got" != "$$want" ]; then \
		if [ -n "$(USB_IMAGE)" ] && [ "$(ALLOW_UNPINNED)" = "1" ]; then \
			echo "WARNING: embedding an unpinned USB image ($$got)" >&2; \
		else \
			echo "ERROR: USB image SHA-256 $$got does not match $(USB_IMAGE_PIN) ($$want)" >&2; exit 1; \
		fi; \
	fi; \
	cp "$$tmp" "$(USB_IMAGE_DIR)/tc002-usb-boot.img.xz"; \
	printf '%s  tc002-usb-boot.img.xz\n' "$$got" > "$(USB_IMAGE_DIR)/SHA256SUMS"; \
	echo "Embedded tc002-usb-boot.img.xz ($$got)"

reset-placeholders:
	printf 'TC002_PLACEHOLDER_BINARY_DO_NOT_SHIP\n' > "$(ASSETS_DIR)/tc002-dualboot"
	printf 'TC002_PLACEHOLDER_BINARY_DO_NOT_SHIP\n' > "$(ASSETS_DIR)/stage1"
	printf 'TC002_PLACEHOLDER_SHA256SUMS\n' > "$(ASSETS_DIR)/SHA256SUMS"
	printf 'TC002_PLACEHOLDER_USB_IMAGE_DO_NOT_SHIP\n' > "$(USB_IMAGE_DIR)/tc002-usb-boot.img.xz"
	printf 'TC002_PLACEHOLDER_SHA256SUMS\n' > "$(USB_IMAGE_DIR)/SHA256SUMS"

cross:
	TC002_RAW_WRITE_GATE="$(RAW_WRITE_GATE)" sh scripts/cross-build.sh "$(DIST_DIR)" "$(TOOL_VERSION)" $(PLATFORMS)

docker-cross:
	docker run --rm -v "$(CURDIR):/src" -w /src $(GOLANG_IMAGE) \
		make cross DIST_DIR="$(DIST_DIR)" TOOL_VERSION="$(TOOL_VERSION)" PLATFORMS="$(PLATFORMS)" RAW_WRITE_GATE="$(RAW_WRITE_GATE)"

clean:
	rm -rf "$(DIST_DIR)"
