ZIG ?= zig
UNAME_S := $(shell uname -s)
UNAME_M := $(shell uname -m)
ifeq ($(UNAME_S),Linux)
  ifeq ($(UNAME_M),x86_64)
    CC_HOST ?= $(ZIG) cc -target x86_64-linux-musl -static
  else ifeq ($(UNAME_M),aarch64)
    CC_HOST ?= $(ZIG) cc -target aarch64-linux-musl -static
  else
    CC_HOST ?= $(ZIG) cc
  endif
else
  CC_HOST ?= $(ZIG) cc
endif
CC_ARM  ?= $(ZIG) cc -target arm-linux-musleabihf

CFLAGS_COMMON := -std=c11 -Wall -Wextra -Werror -Os -ffunction-sections -fdata-sections
LDFLAGS_ARM   := -static -Wl,--gc-sections -s

SRCS := main.c cmdline.c stick.c manifest.c state.c sha256.c wdt.c switcher.c switcher-handoff.c web.c
HDRS := cmdline.h stick.h manifest.h state.h sha256.h wdt.h switcher.h

TARGET_ARM      := tc002-stage1
TEST_BIN_HOST   := tests/test_stage1
TEST_BIN_ARM    := tests/test_stage1.arm
MAX_BINARY_SIZE := 131072

DOCKER_IMAGE  ?= busybox:musl

.PHONY: all arm test test-arm test-linux clean

all: arm

arm: $(TARGET_ARM)

$(TARGET_ARM): $(SRCS) $(HDRS)
	$(CC_ARM) $(CFLAGS_COMMON) $(SRCS) $(LDFLAGS_ARM) -o $@
	@sz=$$(wc -c < $@ | tr -d ' '); \
	echo "Built $@ ($${sz} bytes, limit $(MAX_BINARY_SIZE) bytes)"; \
	if [ -z "$(SKIP_SIZE_CHECK)" ] && [ "$${sz}" -gt "$(MAX_BINARY_SIZE)" ]; then \
		echo "ERROR: $@ exceeds 128 KB limit ($${sz} > $(MAX_BINARY_SIZE))" >&2; \
		exit 1; \
	fi

$(TEST_BIN_HOST): $(SRCS) $(HDRS) tests/test_stage1.c
	$(CC_HOST) $(CFLAGS_COMMON) -DTC002_STAGE1_TEST $(SRCS) tests/test_stage1.c -o $@

$(TEST_BIN_ARM): $(SRCS) $(HDRS) tests/test_stage1.c
	$(CC_ARM) $(CFLAGS_COMMON) -DTC002_STAGE1_TEST $(SRCS) tests/test_stage1.c $(LDFLAGS_ARM) -o $@

test: $(TEST_BIN_HOST)
	./$(TEST_BIN_HOST)

test-arm: $(TARGET_ARM) $(TEST_BIN_ARM)
	docker run --rm --platform linux/arm/v7 -v "$$(pwd):/work" -w /work $(DOCKER_IMAGE) \
		sh -c './tc002-stage1 --probe && echo "ARMv7 --probe: PASS" && ./tests/test_stage1.arm'

# Native Linux executes the memfd image directly. User-mode QEMU implements
# execve via its interpreter and does not reproduce the kernel handoff.
test-linux: $(SRCS) $(HDRS) tests/test_stage1.c
	@set -eu; case "$$(docker info --format '{{.Architecture}}')" in \
	  arm64|aarch64) target=aarch64-linux-musl ;; \
	  amd64|x86_64) target=x86_64-linux-musl ;; \
	  *) exit 1 ;; esac; \
	  $(ZIG) cc -target "$$target" -static $(CFLAGS_COMMON) -DTC002_STAGE1_TEST -DTC002_SWITCHER_TEST \
	    -DTC002_HANDOFF_TEST $(SRCS) tests/test_stage1.c -o tests/test_stage1.linux; \
	  docker run --rm --network none -v "$$(pwd):/work:ro" -w /work $(DOCKER_IMAGE) ./tests/test_stage1.linux

clean:
	rm -f $(TARGET_ARM) $(TEST_BIN_HOST) $(TEST_BIN_ARM) tests/test_stage1.linux
