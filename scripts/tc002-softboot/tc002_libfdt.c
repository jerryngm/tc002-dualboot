// SPDX-License-Identifier: GPL-2.0
/*
 * Reuse Linux kernel's scripts/dtc/libfdt/ (the exact sources compiled by
 * lib/fdt*.c under CONFIG_LIBFDT=y) inside tc002-softboot.ko, because Linux
 * 4.9 does not EXPORT_SYMBOL() the fdt_* functions for out-of-tree modules.
 */
#include <linux/libfdt_env.h>
#include <fdt.c>
#include <fdt_ro.c>
#include <fdt_wip.c>
#include <fdt_rw.c>
