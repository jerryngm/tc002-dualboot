GOLANG_IMAGE := golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34
DIST_DIR := dist
ASSETS_DIR := internal/assets/bins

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

.PHONY: test docker-test embed-assets reset-placeholders cross docker-cross clean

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

reset-placeholders:
	printf 'TC002_PLACEHOLDER_BINARY_DO_NOT_SHIP\n' > "$(ASSETS_DIR)/tc002-dualboot"
	printf 'TC002_PLACEHOLDER_BINARY_DO_NOT_SHIP\n' > "$(ASSETS_DIR)/stage1"
	printf 'TC002_PLACEHOLDER_SHA256SUMS\n' > "$(ASSETS_DIR)/SHA256SUMS"

cross:
	@mkdir -p "$(DIST_DIR)"
	@for plat in $(PLATFORMS); do \
		os="$${plat%/*}"; arch="$${plat#*/}"; \
		ext=""; [ "$$os" = "windows" ] && ext=".exe"; \
		out="$(DIST_DIR)/tc002-tool-$${os}-$${arch}$${ext}"; \
		echo "Building $$out"; \
		CGO_ENABLED=0 GOOS="$$os" GOARCH="$$arch" go build -trimpath -ldflags="-s -w" -o "$$out" ./cmd/tc002-tool; \
	done

docker-cross:
	docker run --rm -v "$(CURDIR):/src" -w /src $(GOLANG_IMAGE) \
		sh -c 'set -eu; mkdir -p $(DIST_DIR); \
		for plat in $(PLATFORMS); do \
			os="$${plat%/*}"; arch="$${plat#*/}"; \
			ext=""; [ "$$os" = "windows" ] && ext=".exe"; \
			out="$(DIST_DIR)/tc002-tool-$${os}-$${arch}$${ext}"; \
			echo "Building $$out"; \
			CGO_ENABLED=0 GOOS="$$os" GOARCH="$$arch" go build -trimpath -ldflags="-s -w" -o "$$out" ./cmd/tc002-tool; \
		done; \
		ls -lh $(DIST_DIR)'

clean:
	rm -rf "$(DIST_DIR)"
