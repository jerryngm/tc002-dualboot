ZIG ?= zig
PYTHON ?= python3
DOCKER ?= docker
DOCKER_ARMV7_IMAGE ?= busybox:musl

UNAME_S := $(shell uname -s)
UNAME_M := $(shell uname -m)
ifeq ($(UNAME_S),Linux)
  ifeq ($(UNAME_M),x86_64)
    HOST_CC ?= $(ZIG) cc -target x86_64-linux-musl -static
  else ifeq ($(UNAME_M),aarch64)
    HOST_CC ?= $(ZIG) cc -target aarch64-linux-musl -static
  else
    HOST_CC ?= $(ZIG) cc
  endif
else
  HOST_CC ?= $(ZIG) cc
endif
ARMV7_CC := $(ZIG) cc -target arm-linux-musleabihf

CFLAGS_COMMON := -std=c11 -Wall -Wextra -Werror -Os
LDFLAGS_ARMV7 := -static -s

CORE_SRCS := sha256.c env.c mtd.c ramlog.c
BIN_SRCS  := main.c $(CORE_SRCS)
TEST_SRCS := tests/test_env.c sha256.c env.c mtd.c

BUILD_DIR := build
FIXTURES_DIR := tests/fixtures

HOST_BIN := $(BUILD_DIR)/tc002-dualboot-host
ARMV7_BIN := $(BUILD_DIR)/tc002-dualboot
HOST_TEST := $(BUILD_DIR)/test_env-host
ARMV7_TEST := $(BUILD_DIR)/test_env-armv7

.PHONY: all armv7 host fixtures test test-armv7 clean

all: armv7

$(BUILD_DIR):
	mkdir -p $(BUILD_DIR)

fixtures:
	$(PYTHON) tests/gen_fixtures.py --out-dir $(FIXTURES_DIR)

host: $(BUILD_DIR)
	$(HOST_CC) $(CFLAGS_COMMON) -o $(HOST_BIN) $(BIN_SRCS)

armv7: $(BUILD_DIR)
	$(ARMV7_CC) $(CFLAGS_COMMON) $(LDFLAGS_ARMV7) -o $(ARMV7_BIN) $(BIN_SRCS)
	@size=$$(wc -c < $(ARMV7_BIN)); \
	echo "Built $(ARMV7_BIN): $$size bytes"; \
	if [ $$size -gt 153600 ]; then \
		echo "ERROR: binary size $$size exceeds 150 KB (153600 bytes)" >&2; \
		exit 1; \
	fi

$(HOST_TEST): $(BUILD_DIR) $(TEST_SRCS) sha256.h env.h mtd.h
	$(HOST_CC) $(CFLAGS_COMMON) -I. -o $(HOST_TEST) $(TEST_SRCS)

$(ARMV7_TEST): $(BUILD_DIR) $(TEST_SRCS) sha256.h env.h mtd.h
	$(ARMV7_CC) $(CFLAGS_COMMON) $(LDFLAGS_ARMV7) -I. -o $(ARMV7_TEST) $(TEST_SRCS)

test: fixtures host $(HOST_TEST)
	$(HOST_TEST) $(FIXTURES_DIR) $(HOST_BIN)

test-armv7: fixtures armv7 $(ARMV7_TEST)
	$(DOCKER) run --rm --platform linux/arm/v7 \
		-v "$(CURDIR):/work" -w /work \
		$(DOCKER_ARMV7_IMAGE) \
		/work/$(ARMV7_TEST) /work/$(FIXTURES_DIR) /work/$(ARMV7_BIN)

clean:
	rm -rf $(BUILD_DIR)
