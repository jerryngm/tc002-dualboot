/* SPDX-License-Identifier: GPL-2.0 */
#ifndef TC002_SOFTBOOT_LOGIC_H
#define TC002_SOFTBOOT_LOGIC_H

#ifdef __KERNEL__
#include <linux/errno.h>
#include <linux/string.h>
#include <linux/types.h>
#else
#include <errno.h>
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>
#include <string.h>
#endif

/* Physical DDR and staging layout for SigmaStar SSD210 (TC002, 64 MiB DDR) */
#define TC002_DDR_BASE_PA        0x20000000UL
#define TC002_PAYLOAD_MIN_PA     0x20008000UL
#define TC002_ATAG_LOAD_PA       0x20000100UL
#define TC002_ATAG_DST_SIZE      0x00001000UL

#define TC002_STAGING_PA         0x23FE0000UL
#define TC002_STAGING_SIZE       0x00010000UL
#define TC002_STAGING_GUARD_END  0x24000000UL /* staging + ramlog 0x23FE0000..0x23FFFFFF */

#define TC002_CPU0_TRAMP_OFF     0x0000UL
#define TC002_CPU1_PEN_OFF       0x1000UL
#define TC002_CPU1_FLAG_OFF      0x1F00UL
#define TC002_STAGE_OFF          0x1F04UL
#define TC002_R2_SLOT_OFF        0x1F0CUL
#define TC002_R3_SLOT_OFF        0x1F10UL
#define TC002_DESC_OFF           0x2000UL
#define TC002_ATAG_OFF           0xE000UL
#define TC002_ATAG_BUF_SIZE      0x1000UL
#define TC002_MAX_DESCS          4096U

#define TC002_DEFAULT_KERNEL_PA  0x20008000UL
#define TC002_DEFAULT_DTB_PA     0x21F00000UL
#define TC002_DEFAULT_INITRD_PA  0x22000000UL

#define TC002_WDT_SEC_MIN        10
#define TC002_WDT_SEC_MAX        45
#define TC002_WDT_SEC_DEFAULT    45

#define TC002_MIN_IMAGE_BYTES    (64UL * 1024UL)
#define TC002_MAX_IMAGE_BYTES    (16UL * 1024UL * 1024UL)
#define TC002_MIN_DTB_BYTES      40UL
#define TC002_MAX_DTB_BYTES      (1024UL * 1024UL)
#define TC002_MIN_INITRD_BYTES   16UL
#define TC002_MAX_INITRD_BYTES   (16UL * 1024UL * 1024UL)
#define TC002_MAX_CMDLINE_BYTES  1024UL

#define TC002_PAGE_SIZE          4096UL

/* ARM ATAG constants */
#define TC002_ATAG_NONE          0x00000000U
#define TC002_ATAG_CORE          0x54410001U
#define TC002_ATAG_INITRD2       0x54420005U
#define TC002_ATAG_CMDLINE       0x54410009U

/* ARM zImage magic at offset +0x24 */
#define TC002_ZIMAGE_MAGIC_OFF   0x24U
#define TC002_ZIMAGE_MAGIC       0x016F2818U

/* Non-kernel magic values explicitly rejected */
#define TC002_UIMAGE_MAGIC_LE    0x56190527U /* 27 05 19 56 */
#define TC002_ELF_MAGIC_LE       0x464C457FU /* 7F 45 4C 46 */
#define TC002_FDT_MAGIC_LE       0xEDFE0DD0U /* D0 0D FE ED */

#define TC002_SHA256_DIGEST_LEN  32U
#define TC002_SHA256_HEX_LEN     64U

struct tc002_copy_desc {
	uint32_t src_pa;
	uint32_t dst_pa;
	uint32_t words;
};

struct tc002_interval {
	uint32_t start;
	uint32_t end;
};

enum tc002_image_kind {
	TC002_IMG_INVALID = 0,
	TC002_IMG_ARM_IMAGE = 1,
	TC002_IMG_ZIMAGE = 2,
};

struct tc002_layout_spec {
	uint32_t kernel_addr;
	uint32_t kernel_size;
	bool has_dtb;
	uint32_t dtb_addr;
	uint32_t dtb_size;
	bool has_initrd;
	uint32_t initrd_addr;
	uint32_t initrd_size;
};

struct tc002_sha256_ctx {
	uint32_t state[8];
	uint64_t total_bits;
	uint8_t buf[64];
	size_t buf_len;
	uint32_t w[64];
};

static inline uint32_t tc002_read_le32(const uint8_t *p)
{
	return ((uint32_t)p[0]) |
	       ((uint32_t)p[1] << 8) |
	       ((uint32_t)p[2] << 16) |
	       ((uint32_t)p[3] << 24);
}

static inline uint32_t tc002_read_be32(const uint8_t *p)
{
	return ((uint32_t)p[0] << 24) |
	       ((uint32_t)p[1] << 16) |
	       ((uint32_t)p[2] << 8) |
	       ((uint32_t)p[3]);
}

static inline void tc002_write_be32(uint8_t *p, uint32_t v)
{
	p[0] = (uint8_t)(v >> 24);
	p[1] = (uint8_t)(v >> 16);
	p[2] = (uint8_t)(v >> 8);
	p[3] = (uint8_t)(v);
}

static inline bool tc002_is_ws(char c)
{
	return c == ' ' || c == '\t' || c == '\n' || c == '\r';
}

/*
 * Exact whitespace-delimited token matcher for kernel command lines.
 * Prevents substring false positives such as "softboot=10" or "nosoftboot=1".
 */
static inline bool tc002_cmdline_has_token(const char *cmdline, const char *token)
{
	size_t tlen;
	const char *p;

	if (!cmdline || !token || token[0] == '\0')
		return false;

	tlen = strlen(token);
	p = cmdline;

	while (*p != '\0') {
		const char *start;
		size_t len;

		while (*p != '\0' && tc002_is_ws(*p))
			p++;
		if (*p == '\0')
			break;

		start = p;
		while (*p != '\0' && !tc002_is_ws(*p))
			p++;
		len = (size_t)(p - start);
		if (len == tlen && memcmp(start, token, tlen) == 0)
			return true;
	}

	return false;
}

/*
 * Validate and clamp wdt_sec:
 * - Live mode (dry_run == 0): reject <= 0 (-EINVAL); clamp 1..9 -> 10, > 45 -> 45.
 * - Dry-run mode (dry_run != 0): reject < 0 (-EINVAL); allow 0 without arming;
 *   clamp positive values to 10..45.
 */
static inline int tc002_validate_wdt_sec(int raw_wdt_sec, int dry_run, int *out_effective)
{
	int eff;

	if (!out_effective)
		return -EINVAL;

	if (!dry_run) {
		if (raw_wdt_sec <= 0)
			return -EINVAL;
		eff = raw_wdt_sec;
		if (eff < TC002_WDT_SEC_MIN)
			eff = TC002_WDT_SEC_MIN;
		else if (eff > TC002_WDT_SEC_MAX)
			eff = TC002_WDT_SEC_MAX;
		*out_effective = eff;
		return 0;
	}

	if (raw_wdt_sec < 0)
		return -EINVAL;
	if (raw_wdt_sec == 0) {
		*out_effective = 0;
		return 0;
	}
	eff = raw_wdt_sec;
	if (eff < TC002_WDT_SEC_MIN)
		eff = TC002_WDT_SEC_MIN;
	else if (eff > TC002_WDT_SEC_MAX)
		eff = TC002_WDT_SEC_MAX;
	*out_effective = eff;
	return 0;
}

/*
 * Detect uncompressed ARM Linux Image (Thumb-2 or ARM mode) or compressed ARM zImage.
 */
static inline enum tc002_image_kind tc002_detect_image_kind(const void *buf, size_t len)
{
	const uint8_t *b = (const uint8_t *)buf;
	uint32_t w0, w1, w_zmagic;

	if (!buf || len < 0x30U)
		return TC002_IMG_INVALID;

	w0 = tc002_read_le32(b + 0);
	w1 = tc002_read_le32(b + 4);
	w_zmagic = tc002_read_le32(b + TC002_ZIMAGE_MAGIC_OFF);

	/* Reject known container/non-raw formats outright */
	if (w0 == TC002_UIMAGE_MAGIC_LE || w0 == TC002_ELF_MAGIC_LE ||
	    w0 == TC002_FDT_MAGIC_LE)
		return TC002_IMG_INVALID;

	/* ARM compressed zImage signature (0x016F2818 at +0x24) */
	if (w_zmagic == TC002_ZIMAGE_MAGIC)
		return TC002_IMG_ZIMAGE;

	/* Uncompressed ARM Thumb-2 kernel Image veneer (add r9, pc, #1; bx r9) */
	if (w0 == 0xE28F9001U && w1 == 0xE12FFF19U)
		return TC002_IMG_ARM_IMAGE;

	/* Uncompressed ARM-mode kernel Image entry patterns (arch/arm/kernel/head.S) */
	if (w0 == 0xE10F9000U ||          /* mrs r9, cpsr (safe_svcmode_maskall) */
	    w0 == 0xE321F0D3U ||          /* msr cpsr_c, #0xd3 (setmode SVC) */
	    (w0 & 0xFF000000U) == 0xEB000000U || /* bl __hyp_stub_install */
	    (w0 & 0xFF000000U) == 0xEA000000U)   /* b stext */
		return TC002_IMG_ARM_IMAGE;

	if (w0 == 0xE1A00000U && w1 != 0U && (w1 & 0xF0000000U) == 0xE0000000U)
		return TC002_IMG_ARM_IMAGE;

	return TC002_IMG_INVALID;
}

static inline bool tc002_intervals_overlap(uint64_t a_start, uint64_t a_end,
					   uint64_t b_start, uint64_t b_end)
{
	return a_start < b_end && b_start < a_end;
}

static inline int tc002_validate_payload_range(uint32_t addr, uint32_t size,
					       uint32_t min_size, uint32_t max_size,
					       struct tc002_interval *out_iv)
{
	uint64_t aligned_size;
	uint64_t end;

	if (size < min_size || size > max_size)
		return -EINVAL;
	if ((addr & 3U) != 0U)
		return -EINVAL;
	if (addr < TC002_PAYLOAD_MIN_PA)
		return -EINVAL;

	aligned_size = ((uint64_t)size + 3ULL) & ~3ULL;
	end = (uint64_t)addr + aligned_size;
	if (end < (uint64_t)addr || end > (uint64_t)TC002_STAGING_PA)
		return -EINVAL;

	out_iv->start = addr;
	out_iv->end = (uint32_t)end;
	return 0;
}

/*
 * Validate kernel, optional DTB (or ATAG), and optional initrd load addresses/sizes
 * against safe DDR bounds [0x20008000, 0x23FE0000) and pairwise disjointness.
 * Populates out_dests[0..*out_ndests-1] with all active destination intervals
 * (always including [ATAG_LOAD_PA, ATAG_LOAD_PA + 0x1000) so alloc_page() can never
 * collide with ATAGs or low-DDR boot structures).
 */
static inline int tc002_validate_layout(const struct tc002_layout_spec *spec,
					struct tc002_interval *out_dests,
					size_t max_dests,
					size_t *out_ndests)
{
	size_t n = 0;
	size_t i, j;
	int rc;

	if (!spec || !out_dests || !out_ndests || max_dests < 4U)
		return -EINVAL;

	/* 1. Kernel interval */
	rc = tc002_validate_payload_range(spec->kernel_addr, spec->kernel_size,
					  (uint32_t)TC002_MIN_IMAGE_BYTES,
					  (uint32_t)TC002_MAX_IMAGE_BYTES,
					  &out_dests[n]);
	if (rc)
		return rc;
	n++;

	/* 2. Always exclude ATAG destination region [0x20000100, 0x20001100) */
	out_dests[n].start = (uint32_t)TC002_ATAG_LOAD_PA;
	out_dests[n].end = (uint32_t)(TC002_ATAG_LOAD_PA + TC002_ATAG_DST_SIZE);
	n++;

	/* 3. Optional DTB interval */
	if (spec->has_dtb) {
		rc = tc002_validate_payload_range(spec->dtb_addr, spec->dtb_size,
						  (uint32_t)TC002_MIN_DTB_BYTES,
						  (uint32_t)TC002_MAX_DTB_BYTES,
						  &out_dests[n]);
		if (rc)
			return rc;
		n++;
	}

	/* 4. Optional initrd interval */
	if (spec->has_initrd) {
		rc = tc002_validate_payload_range(spec->initrd_addr, spec->initrd_size,
						  (uint32_t)TC002_MIN_INITRD_BYTES,
						  (uint32_t)TC002_MAX_INITRD_BYTES,
						  &out_dests[n]);
		if (rc)
			return rc;
		n++;
	}

	/* Verify strict pairwise non-overlap across all active destination intervals */
	for (i = 0; i < n; i++) {
		for (j = i + 1U; j < n; j++) {
			if (tc002_intervals_overlap(out_dests[i].start, out_dests[i].end,
						    out_dests[j].start, out_dests[j].end))
				return -EINVAL;
		}
	}

	*out_ndests = n;
	return 0;
}

/*
 * Check whether an allocated source page [src_pa, src_pa + page_size) is completely
 * collision-free with respect to staging/ramlog DDR and ALL active destination intervals.
 */
static inline bool tc002_src_page_is_safe(uint32_t src_pa, uint32_t page_size,
					  const struct tc002_interval *dests,
					  size_t ndests)
{
	uint64_t page_start = (uint64_t)src_pa;
	uint64_t page_end = page_start + (uint64_t)page_size;
	size_t i;

	if (page_size == 0U || page_end < page_start)
		return false;
	if (page_start < (uint64_t)TC002_DDR_BASE_PA ||
	    page_end > (uint64_t)TC002_STAGING_PA)
		return false;

	for (i = 0; i < ndests; i++) {
		if (tc002_intervals_overlap(page_start, page_end,
					    (uint64_t)dests[i].start,
					    (uint64_t)dests[i].end))
			return false;
	}

	return true;
}

/*
 * Append a copy descriptor, coalescing contiguous physical source and destination runs
 * into a single multi-word descriptor. Reserves at least one slot for the {0,0,0} terminator
 * by checking (*count + 1 < max_descs) when emitting a new entry.
 */
static inline int tc002_desc_append(struct tc002_copy_desc *descs,
				    size_t max_descs,
				    size_t *count,
				    uint32_t src_pa,
				    uint32_t dst_pa,
				    uint32_t words)
{
	if (!descs || !count || words == 0U || max_descs < 2U)
		return -EINVAL;

	if (*count > 0U) {
		struct tc002_copy_desc *prev = &descs[*count - 1U];
		uint64_t prev_bytes = (uint64_t)prev->words * 4ULL;
		if ((uint64_t)prev->src_pa + prev_bytes == (uint64_t)src_pa &&
		    (uint64_t)prev->dst_pa + prev_bytes == (uint64_t)dst_pa &&
		    (uint64_t)prev->words + (uint64_t)words <= 0xFFFFFFFFULL) {
			prev->words += words;
			return 0;
		}
	}

	if (*count + 1U >= max_descs)
		return -ENOSPC;

	descs[*count].src_pa = src_pa;
	descs[*count].dst_pa = dst_pa;
	descs[*count].words = words;
	(*count)++;
	return 0;
}

static inline int tc002_desc_terminate(struct tc002_copy_desc *descs,
				       size_t max_descs,
				       size_t *count)
{
	if (!descs || !count || *count >= max_descs)
		return -ENOSPC;

	descs[*count].src_pa = 0U;
	descs[*count].dst_pa = 0U;
	descs[*count].words = 0U;
	(*count)++;
	return 0;
}

/*
 * Build ARM ATAG list: ATAG_CORE + ATAG_CMDLINE + optional ATAG_INITRD2 + ATAG_NONE.
 * Returns total byte size (multiple of 4), or 0 on error.
 */
static inline size_t tc002_build_atags(uint32_t *buf, size_t buf_bytes,
				       const char *cmdline, size_t cmdline_len,
				       bool has_initrd,
				       uint32_t initrd_start, uint32_t initrd_size)
{
	uint32_t *p = buf;
	uint32_t cmd_words;
	uint32_t total_words;

	if (!buf || !cmdline || cmdline_len == 0U || buf_bytes < 64U)
		return 0U;
	if (has_initrd && initrd_size == 0U)
		return 0U;

	cmd_words = (uint32_t)((cmdline_len + 1U + 3U) >> 2);
	total_words = 5U + (2U + cmd_words) + (has_initrd ? 4U : 0U) + 2U;

	if ((size_t)total_words * 4U > buf_bytes)
		return 0U;

	memset(buf, 0, buf_bytes);

	/* ATAG_CORE (5 words) */
	*p++ = 5U;
	*p++ = TC002_ATAG_CORE;
	*p++ = 0U;               /* flags */
	*p++ = TC002_PAGE_SIZE;  /* pagesize = 4096 */
	*p++ = 0U;               /* rootdev */

	/* ATAG_CMDLINE */
	*p++ = 2U + cmd_words;
	*p++ = TC002_ATAG_CMDLINE;
	memcpy(p, cmdline, cmdline_len);
	((char *)p)[cmdline_len] = '\0';
	p += cmd_words;

	/* Optional ATAG_INITRD2 (4 words: hdr + start + size) */
	if (has_initrd) {
		*p++ = 4U;
		*p++ = TC002_ATAG_INITRD2;
		*p++ = initrd_start;
		*p++ = initrd_size;
	}

	/* ATAG_NONE */
	*p++ = 0U;
	*p++ = TC002_ATAG_NONE;

	return (size_t)((p - buf) * 4U);
}

/* ---- FIPS 180-4 SHA-256 (self-contained, zero external deps) ---- */

static inline uint32_t tc002_rotr32(uint32_t x, unsigned int n)
{
	return (x >> n) | (x << (32U - n));
}

static inline void tc002_sha256_init(struct tc002_sha256_ctx *ctx)
{
	ctx->state[0] = 0x6a09e667U;
	ctx->state[1] = 0xbb67ae85U;
	ctx->state[2] = 0x3c6ef372U;
	ctx->state[3] = 0xa54ff53aU;
	ctx->state[4] = 0x510e527fU;
	ctx->state[5] = 0x9b05688cU;
	ctx->state[6] = 0x1f83d9abU;
	ctx->state[7] = 0x5be0cd19U;
	ctx->total_bits = 0ULL;
	ctx->buf_len = 0U;
}

static inline void tc002_sha256_compress(struct tc002_sha256_ctx *ctx, const uint8_t block[64])
{
	static const uint32_t k[64] = {
		0x428a2f98U, 0x71374491U, 0xb5c0fbcfU, 0xe9b5dba5U,
		0x3956c25bU, 0x59f111f1U, 0x923f82a4U, 0xab1c5ed5U,
		0xd807aa98U, 0x12835b01U, 0x243185beU, 0x550c7dc3U,
		0x72be5d74U, 0x80deb1feU, 0x9bdc06a7U, 0xc19bf174U,
		0xe49b69c1U, 0xefbe4786U, 0x0fc19dc6U, 0x240ca1ccU,
		0x2de92c6fU, 0x4a7484aaU, 0x5cb0a9dcU, 0x76f988daU,
		0x983e5152U, 0xa831c66dU, 0xb00327c8U, 0xbf597fc7U,
		0xc6e00bf3U, 0xd5a79147U, 0x06ca6351U, 0x14292967U,
		0x27b70a85U, 0x2e1b2138U, 0x4d2c6dfcU, 0x53380d13U,
		0x650a7354U, 0x766a0abbU, 0x81c2c92eU, 0x92722c85U,
		0xa2bfe8a1U, 0xa81a664bU, 0xc24b8b70U, 0xc76c51a3U,
		0xd192e819U, 0xd6990624U, 0xf40e3585U, 0x106aa070U,
		0x19a4c116U, 0x1e376c08U, 0x2748774cU, 0x34b0bcb5U,
		0x391c0cb3U, 0x4ed8aa4aU, 0x5b9cca4fU, 0x682e6ff3U,
		0x748f82eeU, 0x78a5636fU, 0x84c87814U, 0x8cc70208U,
		0x90befffaU, 0xa4506cebU, 0xbef9a3f7U, 0xc67178f2U
	};
	uint32_t *w = ctx->w;
	uint32_t a, b, c, d, e, f, g, h;
	unsigned int i;

	for (i = 0; i < 16U; i++)
		w[i] = tc002_read_be32(block + i * 4U);
	for (i = 16U; i < 64U; i++) {
		uint32_t s0 = tc002_rotr32(w[i - 15U], 7U) ^
			      tc002_rotr32(w[i - 15U], 18U) ^
			      (w[i - 15U] >> 3U);
		uint32_t s1 = tc002_rotr32(w[i - 2U], 17U) ^
			      tc002_rotr32(w[i - 2U], 19U) ^
			      (w[i - 2U] >> 10U);
		w[i] = w[i - 16U] + s0 + w[i - 7U] + s1;
	}

	a = ctx->state[0];
	b = ctx->state[1];
	c = ctx->state[2];
	d = ctx->state[3];
	e = ctx->state[4];
	f = ctx->state[5];
	g = ctx->state[6];
	h = ctx->state[7];

	for (i = 0; i < 64U; i++) {
		uint32_t S1 = tc002_rotr32(e, 6U) ^ tc002_rotr32(e, 11U) ^ tc002_rotr32(e, 25U);
		uint32_t ch = (e & f) ^ ((~e) & g);
		uint32_t temp1 = h + S1 + ch + k[i] + w[i];
		uint32_t S0 = tc002_rotr32(a, 2U) ^ tc002_rotr32(a, 13U) ^ tc002_rotr32(a, 22U);
		uint32_t maj = (a & b) ^ (a & c) ^ (b & c);
		uint32_t temp2 = S0 + maj;

		h = g;
		g = f;
		f = e;
		e = d + temp1;
		d = c;
		c = b;
		b = a;
		a = temp1 + temp2;
	}

	ctx->state[0] += a;
	ctx->state[1] += b;
	ctx->state[2] += c;
	ctx->state[3] += d;
	ctx->state[4] += e;
	ctx->state[5] += f;
	ctx->state[6] += g;
	ctx->state[7] += h;
}

static inline void tc002_sha256_update(struct tc002_sha256_ctx *ctx,
				       const void *data, size_t len)
{
	const uint8_t *p = (const uint8_t *)data;

	ctx->total_bits += (uint64_t)len * 8ULL;

	if (ctx->buf_len > 0U) {
		size_t need = 64U - ctx->buf_len;
		size_t take = len < need ? len : need;
		memcpy(ctx->buf + ctx->buf_len, p, take);
		ctx->buf_len += take;
		p += take;
		len -= take;
		if (ctx->buf_len == 64U) {
			tc002_sha256_compress(ctx, ctx->buf);
			ctx->buf_len = 0U;
		}
	}

	while (len >= 64U) {
		tc002_sha256_compress(ctx, p);
		p += 64U;
		len -= 64U;
	}

	if (len > 0U) {
		memcpy(ctx->buf, p, len);
		ctx->buf_len = len;
	}
}

static inline void tc002_sha256_final(struct tc002_sha256_ctx *ctx,
				      uint8_t out[TC002_SHA256_DIGEST_LEN])
{
	unsigned int i;

	ctx->buf[ctx->buf_len++] = 0x80U;
	if (ctx->buf_len > 56U) {
		memset(ctx->buf + ctx->buf_len, 0, 64U - ctx->buf_len);
		tc002_sha256_compress(ctx, ctx->buf);
		ctx->buf_len = 0U;
	}
	memset(ctx->buf + ctx->buf_len, 0, 56U - ctx->buf_len);
	tc002_write_be32(ctx->buf + 56, (uint32_t)(ctx->total_bits >> 32));
	tc002_write_be32(ctx->buf + 60, (uint32_t)(ctx->total_bits & 0xFFFFFFFFULL));
	tc002_sha256_compress(ctx, ctx->buf);

	for (i = 0; i < 8U; i++)
		tc002_write_be32(out + i * 4U, ctx->state[i]);
}

static inline int tc002_hex_nibble(char c)
{
	if (c >= '0' && c <= '9')
		return c - '0';
	if (c >= 'a' && c <= 'f')
		return 10 + (c - 'a');
	if (c >= 'A' && c <= 'F')
		return 10 + (c - 'A');
	return -1;
}

static inline int tc002_parse_sha256_hex(const char *hex,
					 uint8_t out[TC002_SHA256_DIGEST_LEN])
{
	unsigned int i;

	if (!hex || !out)
		return -EINVAL;
	if (strlen(hex) != TC002_SHA256_HEX_LEN)
		return -EINVAL;

	for (i = 0; i < TC002_SHA256_DIGEST_LEN; i++) {
		int hi = tc002_hex_nibble(hex[i * 2U]);
		int lo = tc002_hex_nibble(hex[i * 2U + 1U]);
		if (hi < 0 || lo < 0)
			return -EINVAL;
		out[i] = (uint8_t)((hi << 4) | lo);
	}
	return 0;
}

static inline bool tc002_sha256_equal(const uint8_t a[TC002_SHA256_DIGEST_LEN],
				      const uint8_t b[TC002_SHA256_DIGEST_LEN])
{
	uint8_t diff = 0U;
	unsigned int i;

	for (i = 0; i < TC002_SHA256_DIGEST_LEN; i++)
		diff |= (uint8_t)(a[i] ^ b[i]);

	return diff == 0U;
}

static inline void tc002_format_sha256_hex(const uint8_t digest[TC002_SHA256_DIGEST_LEN],
					   char out[TC002_SHA256_HEX_LEN + 1])
{
	static const char hex_chars[] = "0123456789abcdef";
	unsigned int i;

	for (i = 0; i < TC002_SHA256_DIGEST_LEN; i++) {
		out[i * 2U] = hex_chars[digest[i] >> 4];
		out[i * 2U + 1U] = hex_chars[digest[i] & 0x0FU];
	}
	out[TC002_SHA256_HEX_LEN] = '\0';
}

#endif /* TC002_SOFTBOOT_LOGIC_H */
