/* SPDX-License-Identifier: GPL-2.0 */
#ifndef TC002_FDT_H
#define TC002_FDT_H

#ifdef __KERNEL__
#include <linux/errno.h>
#include <linux/libfdt.h>
#include <linux/string.h>
#include <linux/types.h>
#else
#include <errno.h>
#include <libfdt.h>
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>
#include <string.h>
#endif

/*
 * Patch /chosen/bootargs and optional /chosen/linux,initrd-{start,end} using libfdt.
 * Operates on a caller-supplied output buffer large enough for the expanded DTB,
 * then packs the FDT cleanly via fdt_pack().
 */
static inline int tc002_fdt_patch_chosen(const void *raw_dtb, size_t raw_size,
					 void *out_buf, size_t out_cap,
					 const char *cmdline,
					 bool has_initrd,
					 uint32_t initrd_start,
					 uint32_t initrd_size,
					 size_t *out_patched_size)
{
	int chosen;
	int fdt_rc;
	uint32_t orig_total;

	if (!raw_dtb || !out_buf || !cmdline || !out_patched_size)
		return -EINVAL;
	if (raw_size < sizeof(struct fdt_header) || out_cap < raw_size ||
	    out_cap > 0x7FFFFFFFUL)
		return -EINVAL;

	if (fdt_check_header(raw_dtb) != 0)
		return -EINVAL;

	orig_total = fdt_totalsize(raw_dtb);
	if (orig_total < sizeof(struct fdt_header) || orig_total > raw_size)
		return -EINVAL;

	fdt_rc = fdt_open_into(raw_dtb, out_buf, (int)out_cap);
	if (fdt_rc != 0)
		return -ENOSPC;

	chosen = fdt_path_offset(out_buf, "/chosen");
	if (chosen == -FDT_ERR_NOTFOUND)
		chosen = fdt_add_subnode(out_buf, 0, "chosen");
	if (chosen < 0)
		return -EINVAL;

	fdt_rc = fdt_setprop(out_buf, chosen, "bootargs",
			     cmdline, (int)strlen(cmdline) + 1);
	if (fdt_rc != 0)
		return -ENOSPC;

	if (has_initrd) {
		uint64_t end64 = (uint64_t)initrd_start + (uint64_t)initrd_size;
		fdt32_t start_be;
		fdt32_t end_be;

		if (initrd_size == 0U || end64 > 0xFFFFFFFFULL)
			return -EINVAL;

		start_be = cpu_to_fdt32(initrd_start);
		end_be = cpu_to_fdt32((uint32_t)end64);

		fdt_rc = fdt_setprop(out_buf, chosen, "linux,initrd-start",
				     &start_be, sizeof(start_be));
		if (fdt_rc != 0)
			return -ENOSPC;

		fdt_rc = fdt_setprop(out_buf, chosen, "linux,initrd-end",
				     &end_be, sizeof(end_be));
		if (fdt_rc != 0)
			return -ENOSPC;
	}

	fdt_rc = fdt_pack(out_buf);
	if (fdt_rc != 0)
		return -EIO;

	*out_patched_size = (size_t)fdt_totalsize(out_buf);
	if (*out_patched_size > out_cap)
		return -ENOSPC;

	return 0;
}

#endif /* TC002_FDT_H */
