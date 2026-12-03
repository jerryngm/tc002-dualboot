ZIG ?= zig
CC_HOST ?= $(ZIG) cc
CC_ARM  ?= $(ZIG) cc -target arm-linux-musleabihf

CFLAGS_COMMON := -std=c11 -Wall -Wextra -Werror -Os -ffunction-sections -fdata-sections
LDFLAGS_ARM   := -static -Wl,--gc-sections -s

SRCS := main.c cmdline.c stick.c manifest.c state.c sha256.c wdt.c
HDRS := cmdline.h stick.h manifest.h state.h sha256.h wdt.h

TARGET_ARM      := tc002-stage1
TEST_BIN_HOST   := tests/test_stage1
TEST_BIN_ARM    := tests/test_stage1.arm
MAX_BINARY_SIZE := 122880

.PHONY: all arm test test-arm clean

all: arm

arm: $(TARGET_ARM)

$(TARGET_ARM): $(SRCS) $(HDRS)
	$(CC_ARM) $(CFLAGS_COMMON) $(SRCS) $(LDFLAGS_ARM) -o $@
	@sz=$$(wc -c < $@ | tr -d ' '); \
	echo "Built $@ ($${sz} bytes, limit $(MAX_BINARY_SIZE) bytes)"; \
	if [ "$${sz}" -gt "$(MAX_BINARY_SIZE)" ]; then \
		echo "ERROR: $@ exceeds 120 KB limit ($${sz} > $(MAX_BINARY_SIZE))" >&2; \
		exit 1; \
	fi

$(TEST_BIN_HOST): $(SRCS) $(HDRS) tests/test_stage1.c
	$(CC_HOST) $(CFLAGS_COMMON) -DTC002_STAGE1_TEST $(SRCS) tests/test_stage1.c -o $@

$(TEST_BIN_ARM): $(SRCS) $(HDRS) tests/test_stage1.c
	$(CC_ARM) $(CFLAGS_COMMON) -DTC002_STAGE1_TEST $(SRCS) tests/test_stage1.c $(LDFLAGS_ARM) -o $@

test: $(TEST_BIN_HOST)
	./$(TEST_BIN_HOST)

test-arm: $(TARGET_ARM) $(TEST_BIN_ARM)
	docker run --rm --platform linux/arm/v7 -v "$$(pwd):/work" -w /work busybox:musl \
		sh -c './tc002-stage1 --probe && echo "ARMv7 --probe: PASS" && ./tests/test_stage1.arm'

clean:
	rm -f $(TARGET_ARM) $(TEST_BIN_HOST) $(TEST_BIN_ARM)
