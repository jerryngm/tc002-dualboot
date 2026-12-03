/* SPDX-License-Identifier: GPL-2.0 */
#include <assert.h>
#include <errno.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "../tc002_softboot_logic.h"
#include "../tc002_fdt.h"

/* Compile-time staging layout invariants matching tc002_softboot.c BUILD_BUG_ON */
_Static_assert(sizeof(struct tc002_copy_desc) == 12, "copy_desc must be 12 bytes");
_Static_assert(TC002_DESC_OFF + (unsigned long)TC002_MAX_DESCS * sizeof(struct tc002_copy_desc) <= TC002_ATAG_OFF,
	       "descriptor table must not overlap ATAG_OFF");
_Static_assert(TC002_ATAG_OFF + TC002_ATAG_BUF_SIZE <= TC002_STAGING_SIZE,
	       "ATAG buffer must fit inside staging DDR");
_Static_assert(TC002_R3_SLOT_OFF + 4UL <= TC002_DESC_OFF,
	       "r2/r3 slots must precede DESC_OFF");

static int tests_run = 0;

#define RUN_TEST(fn) do { \
	fn(); \
	tests_run++; \
	printf("[PASS] %s\n", #fn); \
} while (0)

static void write_le32(uint8_t *p, uint32_t v)
{
	p[0] = (uint8_t)(v & 0xFFU);
	p[1] = (uint8_t)((v >> 8) & 0xFFU);
	p[2] = (uint8_t)((v >> 16) & 0xFFU);
	p[3] = (uint8_t)((v >> 24) & 0xFFU);
}

static void write_be32(uint8_t *p, uint32_t v)
{
	p[0] = (uint8_t)((v >> 24) & 0xFFU);
	p[1] = (uint8_t)((v >> 16) & 0xFFU);
	p[2] = (uint8_t)((v >> 8) & 0xFFU);
	p[3] = (uint8_t)(v & 0xFFU);
}

/* Construct a minimal valid v17 FDT containing only the root node "/" */
static size_t make_minimal_dtb(uint8_t *buf, size_t cap)
{
	/*
	 * Layout:
	 *   0x00..0x27: fdt_header (40 bytes)
	 *   0x28..0x37: mem_rsvmap terminator (16 zero bytes)
	 *   0x38..0x4B: dt_struct: FDT_BEGIN_NODE(1), ""(0), FDT_END_NODE(2), FDT_END(9) = 16 bytes
	 *   0x48: dt_strings (0 bytes)
	 */
	const uint32_t off_rsv = 40U;
	const uint32_t off_struct = 56U;
	const uint32_t struct_size = 16U;
	const uint32_t off_strings = off_struct + struct_size;
	const uint32_t totalsize = off_strings;

	assert(cap >= totalsize);
	memset(buf, 0, totalsize);

	write_be32(buf + 0,  0xD00DFEEDU); /* magic */
	write_be32(buf + 4,  totalsize);   /* totalsize */
	write_be32(buf + 8,  off_struct);  /* off_dt_struct */
	write_be32(buf + 12, off_strings); /* off_dt_strings */
	write_be32(buf + 16, off_rsv);     /* off_mem_rsvmap */
	write_be32(buf + 20, 17U);         /* version */
	write_be32(buf + 24, 16U);         /* last_comp_version */
	write_be32(buf + 28, 0U);          /* boot_cpuid_phys */
	write_be32(buf + 32, 0U);          /* size_dt_strings */
	write_be32(buf + 36, struct_size); /* size_dt_struct */

	write_be32(buf + off_struct + 0,  1U); /* FDT_BEGIN_NODE */
	write_be32(buf + off_struct + 4,  0U); /* "" + padding */
	write_be32(buf + off_struct + 8,  2U); /* FDT_END_NODE */
	write_be32(buf + off_struct + 12, 9U); /* FDT_END */

	return totalsize;
}

static void test_cmdline_softboot_token(void)
{
	assert(tc002_cmdline_has_token("softboot=1", "softboot=1") == true);
	assert(tc002_cmdline_has_token("console=ttyS0 softboot=1 panic=5", "softboot=1") == true);
	assert(tc002_cmdline_has_token("  \tsoftboot=1\n", "softboot=1") == true);
	assert(tc002_cmdline_has_token("foo=bar softboot=1", "softboot=1") == true);

	/* Must NOT match substrings or different values */
	assert(tc002_cmdline_has_token("softboot=10", "softboot=1") == false);
	assert(tc002_cmdline_has_token("nosoftboot=1", "softboot=1") == false);
	assert(tc002_cmdline_has_token("mysoftboot=1", "softboot=1") == false);
	assert(tc002_cmdline_has_token("softboot=1x", "softboot=1") == false);
	assert(tc002_cmdline_has_token("softboot=0", "softboot=1") == false);
	assert(tc002_cmdline_has_token("", "softboot=1") == false);
	assert(tc002_cmdline_has_token(NULL, "softboot=1") == false);
}

static void test_wdt_bounds_and_clamping(void)
{
	int eff = -1;

	/* Live mode rejects 0 and negative */
	assert(tc002_validate_wdt_sec(0, 0, &eff) == -EINVAL);
	assert(tc002_validate_wdt_sec(-5, 0, &eff) == -EINVAL);

	/* Live mode clamps 1..9 -> 10, keeps 10..45, clamps >45 -> 45 */
	assert(tc002_validate_wdt_sec(1, 0, &eff) == 0 && eff == 10);
	assert(tc002_validate_wdt_sec(9, 0, &eff) == 0 && eff == 10);
	assert(tc002_validate_wdt_sec(10, 0, &eff) == 0 && eff == 10);
	assert(tc002_validate_wdt_sec(30, 0, &eff) == 0 && eff == 30);
	assert(tc002_validate_wdt_sec(45, 0, &eff) == 0 && eff == 45);
	assert(tc002_validate_wdt_sec(120, 0, &eff) == 0 && eff == 45);

	/* Dry-run allows 0 without arming, rejects negative, clamps positive */
	assert(tc002_validate_wdt_sec(0, 1, &eff) == 0 && eff == 0);
	assert(tc002_validate_wdt_sec(-1, 1, &eff) == -EINVAL);
	assert(tc002_validate_wdt_sec(5, 1, &eff) == 0 && eff == 10);
	assert(tc002_validate_wdt_sec(90, 1, &eff) == 0 && eff == 45);
}

static void test_image_vs_zimage_magic(void)
{
	uint8_t buf[64];

	/* Thumb-2 ARM Image */
	memset(buf, 0, sizeof(buf));
	write_le32(buf + 0, 0xE28F9001U);
	write_le32(buf + 4, 0xE12FFF19U);
	assert(tc002_detect_image_kind(buf, sizeof(buf)) == TC002_IMG_ARM_IMAGE);

	/* ARM-mode Image (safe_svcmode_maskall: mrs r9, cpsr) */
	memset(buf, 0, sizeof(buf));
	write_le32(buf + 0, 0xE10F9000U);
	assert(tc002_detect_image_kind(buf, sizeof(buf)) == TC002_IMG_ARM_IMAGE);

	/* ARM-mode Image (bl __hyp_stub_install) */
	memset(buf, 0, sizeof(buf));
	write_le32(buf + 0, 0xEB000012U);
	assert(tc002_detect_image_kind(buf, sizeof(buf)) == TC002_IMG_ARM_IMAGE);

	/* Compressed ARM zImage (0x016F2818 at +0x24) */
	memset(buf, 0, sizeof(buf));
	write_le32(buf + 0, 0xE1A00000U);
	write_le32(buf + 0x24, TC002_ZIMAGE_MAGIC);
	assert(tc002_detect_image_kind(buf, sizeof(buf)) == TC002_IMG_ZIMAGE);

	/* Invalid formats: uImage, ELF, FDT, zeroed, truncated, ASCII */
	memset(buf, 0, sizeof(buf));
	write_le32(buf + 0, TC002_UIMAGE_MAGIC_LE);
	write_le32(buf + 0x24, TC002_ZIMAGE_MAGIC); /* even with stray magic */
	assert(tc002_detect_image_kind(buf, sizeof(buf)) == TC002_IMG_INVALID);

	memset(buf, 0, sizeof(buf));
	write_le32(buf + 0, TC002_ELF_MAGIC_LE);
	assert(tc002_detect_image_kind(buf, sizeof(buf)) == TC002_IMG_INVALID);

	memset(buf, 0, sizeof(buf));
	write_le32(buf + 0, TC002_FDT_MAGIC_LE);
	assert(tc002_detect_image_kind(buf, sizeof(buf)) == TC002_IMG_INVALID);

	memset(buf, 0, sizeof(buf));
	assert(tc002_detect_image_kind(buf, sizeof(buf)) == TC002_IMG_INVALID);
	assert(tc002_detect_image_kind("not a kernel image at all................................", 48) == TC002_IMG_INVALID);
	assert(tc002_detect_image_kind(buf, 16) == TC002_IMG_INVALID);
}

static void test_layout_and_src_dest_disjointness(void)
{
	struct tc002_layout_spec spec;
	struct tc002_interval dests[4];
	size_t ndests = 0;

	/* Valid layout: 2 MiB zImage + 64 KiB DTB + 3 MiB initrd */
	memset(&spec, 0, sizeof(spec));
	spec.kernel_addr = 0x20008000U;
	spec.kernel_size = 2U * 1024U * 1024U;
	spec.has_dtb = true;
	spec.dtb_addr = 0x21F00000U;
	spec.dtb_size = 64U * 1024U;
	spec.has_initrd = true;
	spec.initrd_addr = 0x22000000U;
	spec.initrd_size = 3U * 1024U * 1024U;

	assert(tc002_validate_layout(&spec, dests, 4, &ndests) == 0);
	assert(ndests == 4U);

	/* Source pages overlapping ATAG [0x20000100, 0x20001100) must be rejected */
	assert(tc002_src_page_is_safe(0x20000000U, 4096U, dests, ndests) == false);
	assert(tc002_src_page_is_safe(0x20001000U, 4096U, dests, ndests) == false);

	/* Source pages overlapping kernel [0x20008000, 0x20208000) must be rejected */
	assert(tc002_src_page_is_safe(0x20008000U, 4096U, dests, ndests) == false);
	assert(tc002_src_page_is_safe(0x20100000U, 4096U, dests, ndests) == false);
	assert(tc002_src_page_is_safe(0x20207000U, 4096U, dests, ndests) == false);
	/* Page right after kernel end is SAFE (crucial under stock mma_heap=0x1800000!) */
	assert(tc002_src_page_is_safe(0x20208000U, 4096U, dests, ndests) == true);

	/* Source pages overlapping DTB [0x21F00000, 0x21F10000) must be rejected */
	assert(tc002_src_page_is_safe(0x21EFF000U, 4096U, dests, ndests) == true);
	assert(tc002_src_page_is_safe(0x21F00000U, 4096U, dests, ndests) == false);
	assert(tc002_src_page_is_safe(0x21F0F000U, 4096U, dests, ndests) == false);
	assert(tc002_src_page_is_safe(0x21F10000U, 4096U, dests, ndests) == true);

	/* Source pages overlapping initrd [0x22000000, 0x22300000) must be rejected */
	assert(tc002_src_page_is_safe(0x21FFF000U, 4096U, dests, ndests) == true);
	assert(tc002_src_page_is_safe(0x22000000U, 4096U, dests, ndests) == false);
	assert(tc002_src_page_is_safe(0x22123000U, 4096U, dests, ndests) == false);
	assert(tc002_src_page_is_safe(0x222FF000U, 4096U, dests, ndests) == false);
	assert(tc002_src_page_is_safe(0x22300000U, 4096U, dests, ndests) == true);

	/* Source pages inside staging/ramlog [0x23FE0000, 0x24000000) or below DDR must be rejected */
	assert(tc002_src_page_is_safe(0x23FDF000U, 4096U, dests, ndests) == true);
	assert(tc002_src_page_is_safe(0x23FE0000U, 4096U, dests, ndests) == false);
	assert(tc002_src_page_is_safe(0x23FF0000U, 4096U, dests, ndests) == false);
	assert(tc002_src_page_is_safe(0x1FFFF000U, 4096U, dests, ndests) == false);

	/* Reject kernel overlapping DTB */
	spec.dtb_addr = 0x20100000U;
	assert(tc002_validate_layout(&spec, dests, 4, &ndests) == -EINVAL);
	spec.dtb_addr = 0x21F00000U;

	/* Reject DTB overlapping initrd */
	spec.dtb_size = 1024U * 1024U;
	spec.initrd_addr = 0x21F80000U;
	assert(tc002_validate_layout(&spec, dests, 4, &ndests) == -EINVAL);
	spec.dtb_size = 64U * 1024U;
	spec.initrd_addr = 0x22000000U;

	/* Reject payload encroaching staging 0x23FE0000 */
	spec.initrd_addr = 0x23FD0000U;
	spec.initrd_size = 128U * 1024U;
	assert(tc002_validate_layout(&spec, dests, 4, &ndests) == -EINVAL);

	/* Reject kernel_addr below 0x20008000 or unaligned */
	spec.initrd_addr = 0x22000000U;
	spec.initrd_size = 64U * 1024U;
	spec.kernel_addr = 0x20004000U;
	assert(tc002_validate_layout(&spec, dests, 4, &ndests) == -EINVAL);
	spec.kernel_addr = 0x20008002U;
	assert(tc002_validate_layout(&spec, dests, 4, &ndests) == -EINVAL);
}

static void test_descriptor_coalescing_and_bounds(void)
{
	struct tc002_copy_desc descs[TC002_MAX_DESCS];
	size_t count = 0;

	/* Contiguous src + dst runs coalesce into 1 descriptor */
	assert(tc002_desc_append(descs, TC002_MAX_DESCS, &count, 0x21000000U, 0x20008000U, 1024U) == 0);
	assert(tc002_desc_append(descs, TC002_MAX_DESCS, &count, 0x21001000U, 0x20009000U, 1024U) == 0);
	assert(tc002_desc_append(descs, TC002_MAX_DESCS, &count, 0x21002000U, 0x2000A000U, 512U) == 0);
	assert(count == 1U);
	assert(descs[0].src_pa == 0x21000000U);
	assert(descs[0].dst_pa == 0x20008000U);
	assert(descs[0].words == 2560U);

	/* Non-contiguous src splits into a new descriptor */
	assert(tc002_desc_append(descs, TC002_MAX_DESCS, &count, 0x21005000U, 0x2000A800U, 1024U) == 0);
	assert(count == 2U);

	/* Non-contiguous dst splits into a new descriptor */
	assert(tc002_desc_append(descs, TC002_MAX_DESCS, &count, 0x21006000U, 0x22000000U, 1024U) == 0);
	assert(count == 3U);

	/* Bound enforcement: reserve final slot for {0,0,0} terminator */
	{
		struct tc002_copy_desc small[4];
		size_t sc = 0;
		assert(tc002_desc_append(small, 4, &sc, 0x21000000U, 0x20008000U, 1024U) == 0);
		assert(tc002_desc_append(small, 4, &sc, 0x21002000U, 0x20009000U, 1024U) == 0);
		assert(tc002_desc_append(small, 4, &sc, 0x21004000U, 0x2000A000U, 1024U) == 0);
		/* 4th non-contiguous entry must fail with -ENOSPC to keep terminator slot */
		assert(tc002_desc_append(small, 4, &sc, 0x21006000U, 0x2000B000U, 1024U) == -ENOSPC);
		assert(tc002_desc_terminate(small, 4, &sc) == 0);
		assert(sc == 4U);
		assert(small[3].src_pa == 0U && small[3].dst_pa == 0U && small[3].words == 0U);
	}
}

static void test_sha256_vectors_and_mismatch(void)
{
	struct tc002_sha256_ctx ctx;
	uint8_t digest[TC002_SHA256_DIGEST_LEN];
	uint8_t want[TC002_SHA256_DIGEST_LEN];
	char hex[TC002_SHA256_HEX_LEN + 1];

	/* NIST empty string vector */
	tc002_sha256_init(&ctx);
	tc002_sha256_final(&ctx, digest);
	tc002_format_sha256_hex(digest, hex);
	assert(strcmp(hex, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855") == 0);

	/* NIST "abc" vector */
	tc002_sha256_init(&ctx);
	tc002_sha256_update(&ctx, "a", 1);
	tc002_sha256_update(&ctx, "bc", 2);
	tc002_sha256_final(&ctx, digest);
	assert(tc002_parse_sha256_hex(
		"BA7816BF8F01CFEA414140DE5DAE2223B00361A396177A9CB410FF61F20015AD", want) == 0);
	assert(tc002_sha256_equal(digest, want) == true);

	/* Flip 1 bit -> mismatch must be rejected */
	want[31] ^= 0x01U;
	assert(tc002_sha256_equal(digest, want) == false);

	/* Invalid hex strings must be rejected */
	assert(tc002_parse_sha256_hex("", want) == -EINVAL);
	assert(tc002_parse_sha256_hex("deadbeef", want) == -EINVAL);
	assert(tc002_parse_sha256_hex(
		"zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz", want) == -EINVAL);
}

static void test_atag_and_initrd2_layout(void)
{
	uint32_t buf[TC002_ATAG_BUF_SIZE / 4U];
	const char *cmd = "softboot=1 console=ttyS0,115200 panic=5";
	size_t bytes;
	uint32_t *p;

	/* Without initrd */
	bytes = tc002_build_atags(buf, sizeof(buf), cmd, strlen(cmd), false, 0, 0);
	assert(bytes > 0 && (bytes & 3U) == 0);
	p = buf;
	assert(p[0] == 5U && p[1] == TC002_ATAG_CORE && p[3] == 4096U);
	p += p[0];
	assert(p[1] == TC002_ATAG_CMDLINE);
	assert(strcmp((const char *)(p + 2), cmd) == 0);
	p += p[0];
	assert(p[0] == 0U && p[1] == TC002_ATAG_NONE);
	assert((size_t)((p + 2) - buf) * 4U == bytes);

	/* With ATAG_INITRD2 */
	bytes = tc002_build_atags(buf, sizeof(buf), cmd, strlen(cmd),
				  true, 0x22000000U, 0x00234567U);
	assert(bytes > 0 && (bytes & 3U) == 0);
	p = buf;
	assert(p[0] == 5U && p[1] == TC002_ATAG_CORE);
	p += p[0];
	assert(p[1] == TC002_ATAG_CMDLINE);
	assert(strcmp((const char *)(p + 2), cmd) == 0);
	p += p[0];
	assert(p[0] == 4U && p[1] == TC002_ATAG_INITRD2);
	assert(p[2] == 0x22000000U && p[3] == 0x00234567U);
	p += p[0];
	assert(p[0] == 0U && p[1] == TC002_ATAG_NONE);
	assert((size_t)((p + 2) - buf) * 4U == bytes);

	/* Oversized buffer rejection */
	assert(tc002_build_atags(buf, 32, cmd, strlen(cmd), false, 0, 0) == 0);
}

static void test_libfdt_chosen_patching(void)
{
	uint8_t raw_dtb[256];
	uint8_t patched1[4096];
	uint8_t patched2[4096];
	size_t raw_sz, sz1 = 0, sz2 = 0;
	const char *cmd1 = "softboot=1 console=ttyS0,115200 panic=5";
	const char *cmd2 = "softboot=1 console=ttyS0,115200 mtdparts=NOR_FLASH:320k(BOOT)ro panic=5";
	int chosen, len;
	const char *got_cmd;
	const fdt32_t *prop;

	raw_sz = make_minimal_dtb(raw_dtb, sizeof(raw_dtb));
	assert(fdt_check_header(raw_dtb) == 0);

	/* Patch DTB without /chosen -> creates /chosen + bootargs + initrd-start/end */
	assert(tc002_fdt_patch_chosen(raw_dtb, raw_sz, patched1, sizeof(patched1),
				      cmd1, true, 0x22000000U, 0x00150000U, &sz1) == 0);
	assert(sz1 > raw_sz && sz1 <= sizeof(patched1));
	assert(fdt_check_header(patched1) == 0);

	chosen = fdt_path_offset(patched1, "/chosen");
	assert(chosen >= 0);
	got_cmd = (const char *)fdt_getprop(patched1, chosen, "bootargs", &len);
	assert(got_cmd != NULL && len == (int)strlen(cmd1) + 1 && strcmp(got_cmd, cmd1) == 0);

	prop = (const fdt32_t *)fdt_getprop(patched1, chosen, "linux,initrd-start", &len);
	assert(prop != NULL && len == 4 && fdt32_to_cpu(*prop) == 0x22000000U);

	prop = (const fdt32_t *)fdt_getprop(patched1, chosen, "linux,initrd-end", &len);
	assert(prop != NULL && len == 4 && fdt32_to_cpu(*prop) == 0x22150000U);

	/* Re-patch existing /chosen with updated bootargs and new initrd bounds */
	assert(tc002_fdt_patch_chosen(patched1, sz1, patched2, sizeof(patched2),
				      cmd2, true, 0x22100000U, 0x00080000U, &sz2) == 0);
	chosen = fdt_path_offset(patched2, "/chosen");
	assert(chosen >= 0);
	got_cmd = (const char *)fdt_getprop(patched2, chosen, "bootargs", &len);
	assert(got_cmd != NULL && strcmp(got_cmd, cmd2) == 0);
	prop = (const fdt32_t *)fdt_getprop(patched2, chosen, "linux,initrd-start", &len);
	assert(prop != NULL && fdt32_to_cpu(*prop) == 0x22100000U);
	prop = (const fdt32_t *)fdt_getprop(patched2, chosen, "linux,initrd-end", &len);
	assert(prop != NULL && fdt32_to_cpu(*prop) == 0x22180000U);

	/* Reject corrupt DTB magic */
	raw_dtb[0] ^= 0xFFU;
	assert(tc002_fdt_patch_chosen(raw_dtb, raw_sz, patched1, sizeof(patched1),
				      cmd1, false, 0, 0, &sz1) == -EINVAL);
}

int main(void)
{
	RUN_TEST(test_cmdline_softboot_token);
	RUN_TEST(test_wdt_bounds_and_clamping);
	RUN_TEST(test_image_vs_zimage_magic);
	RUN_TEST(test_layout_and_src_dest_disjointness);
	RUN_TEST(test_descriptor_coalescing_and_bounds);
	RUN_TEST(test_sha256_vectors_and_mismatch);
	RUN_TEST(test_atag_and_initrd2_layout);
	RUN_TEST(test_libfdt_chosen_patching);

	printf("ALL %d LOADER LOGIC TESTS PASSED\n", tests_run);
	return 0;
}
