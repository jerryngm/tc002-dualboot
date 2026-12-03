obj-m += tc002-softboot.o
tc002-softboot-objs := tc002_softboot.o tc002_libfdt.o softboot_tramp.o

ccflags-y := -Wall -I$(srctree)/scripts/dtc/libfdt

KDIR ?= /kernel
HOSTCC ?= cc

ifneq ($(wildcard /opt/homebrew/include/libfdt.h),)
TEST_CFLAGS ?= -I/opt/homebrew/include
TEST_LDFLAGS ?= -L/opt/homebrew/lib -lfdt
else ifneq ($(wildcard /usr/include/libfdt.h),)
TEST_CFLAGS ?=
TEST_LDFLAGS ?= -lfdt
else ifneq ($(wildcard $(KDIR)/scripts/dtc/libfdt/fdt.c),)
TEST_CFLAGS ?= -I$(KDIR)/scripts/dtc/libfdt
TEST_EXTRA_SRCS ?= $(KDIR)/scripts/dtc/libfdt/fdt.c $(KDIR)/scripts/dtc/libfdt/fdt_ro.c $(KDIR)/scripts/dtc/libfdt/fdt_wip.c $(KDIR)/scripts/dtc/libfdt/fdt_rw.c
TEST_LDFLAGS ?=
endif

all:
	$(MAKE) -C $(KDIR) M=$(CURDIR) ARCH=arm CROSS_COMPILE=arm-linux-gnueabihf- modules

clean:
	$(MAKE) -C $(KDIR) M=$(CURDIR) ARCH=arm CROSS_COMPILE=arm-linux-gnueabihf- clean
	rm -f tests/test_loader_logic tests/*.o

test:
	$(HOSTCC) -Wall -Wextra -Werror -std=c11 -I. $(TEST_CFLAGS) -c tests/test_loader_logic.c -o tests/test_loader_logic.o
	$(HOSTCC) -Wall -D_POSIX_C_SOURCE=200809L -I. $(TEST_CFLAGS) tests/test_loader_logic.o $(TEST_EXTRA_SRCS) -o tests/test_loader_logic $(TEST_LDFLAGS)
	./tests/test_loader_logic
	rm -f tests/test_loader_logic.o

.PHONY: all clean test
