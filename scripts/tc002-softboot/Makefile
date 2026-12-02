obj-m += tc002-softboot.o
tc002-softboot-objs := tc002_softboot.o softboot_tramp.o

ccflags-y := -Wall

KDIR ?= /kernel

all:
	$(MAKE) -C $(KDIR) M=$(CURDIR) ARCH=arm CROSS_COMPILE=arm-linux-gnueabihf- modules

clean:
	$(MAKE) -C $(KDIR) M=$(CURDIR) ARCH=arm CROSS_COMPILE=arm-linux-gnueabihf- clean
