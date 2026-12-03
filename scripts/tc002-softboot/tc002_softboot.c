// SPDX-License-Identifier: GPL-2.0
#include <linux/cpumask.h>
#include <linux/delay.h>
#include <linux/fs.h>
#include <linux/gfp.h>
#include <linux/init.h>
#include <linux/io.h>
#include <linux/kallsyms.h>
#include <linux/kernel.h>
#include <linux/mm.h>
#include <linux/module.h>
#include <linux/of.h>
#include <linux/sched.h>
#include <linux/slab.h>
#include <linux/smp.h>
#include <linux/string.h>
#include <linux/vmalloc.h>
#include <asm/barrier.h>
#include <asm/irqflags.h>
#include <asm/memory.h>
#include <asm/page.h>
#include <asm/processor.h>

#include "tc002_softboot_logic.h"
#include "tc002_fdt.h"

#define CPU1_PARKED_MAGIC   0xCAFE1111U

#define RIU_SMP_BASE_PA     0x1F204000UL
#define RIU_SMP_SIZE        0x100UL
#define SECOND_MAGIC_OFF    0x58U

#define GIC_BASE_PA         0x16001000UL
#define GIC_SIZE            0x2000UL
#define GICD_CTLR_OFF       0x000U
#define GICD_ICENABLER_OFF  0x180U
#define GICD_ICPENDR_OFF    0x280U
#define GICD_ICACTIVER_OFF  0x380U
#define GICC_CTLR_OFF       0x1000U

#define UHC0_BASE_PA        0x1F284800UL
#define UHC0_SIZE           0x100UL
#define UHC_USBCMD_OFF      0x20U
#define UHC_USBSTS_OFF      0x28U
#define UHC_USBINTR_OFF     0x30U

#define WDT_BASE_PA         0x1F006000UL
#define WDT_SIZE            0x100UL
#define WDT_CLR_OFF         0x00U
#define WDT_MAX_PRD_L_OFF   0x10U
#define WDT_MAX_PRD_H_OFF   0x14U
#define WDT_CLK_HZ          12000000U

#define MAX_DISCARD_PAGES   16384UL

struct page_entry {
	struct page *page;
	u32 pa;
};

struct page_node {
	struct page *page;
	struct page_node *next;
};

extern const u8 tc002_cpu0_tramp_start[];
extern const u8 tc002_cpu0_tramp_end[];
extern const u8 tc002_cpu1_pen_start[];
extern const u8 tc002_cpu1_pen_end[];

/* Frozen module parameters (Contract #2) */
static char *image_path = "";
module_param(image_path, charp, 0444);
MODULE_PARM_DESC(image_path, "Path to ARM Linux zImage or uncompressed Image");

static char *image_sha256 = "";
module_param(image_sha256, charp, 0444);
MODULE_PARM_DESC(image_sha256, "Expected 64-hex SHA-256 of image_path");

static char *cmdline_path = "";
module_param(cmdline_path, charp, 0444);
MODULE_PARM_DESC(cmdline_path, "Path to kernel command line file");

static char *dtb_path = "";
module_param(dtb_path, charp, 0444);
MODULE_PARM_DESC(dtb_path, "Optional path to external DTB (patched via kernel libfdt)");

static char *dtb_sha256 = "";
module_param(dtb_sha256, charp, 0444);
MODULE_PARM_DESC(dtb_sha256, "Expected 64-hex SHA-256 of dtb_path (required if dtb_path set)");

static char *initrd_path = "";
module_param(initrd_path, charp, 0444);
MODULE_PARM_DESC(initrd_path, "Optional path to initramfs/initrd image");

static char *initrd_sha256 = "";
module_param(initrd_sha256, charp, 0444);
MODULE_PARM_DESC(initrd_sha256, "Expected 64-hex SHA-256 of initrd_path (required if initrd_path set)");

static ulong kernel_addr = TC002_DEFAULT_KERNEL_PA;
module_param(kernel_addr, ulong, 0444);
MODULE_PARM_DESC(kernel_addr, "Physical load/entry address for kernel (default 0x20008000)");

static ulong dtb_addr = TC002_DEFAULT_DTB_PA;
module_param(dtb_addr, ulong, 0444);
MODULE_PARM_DESC(dtb_addr, "Physical load address for external DTB (default 0x21f00000)");

static ulong initrd_addr = TC002_DEFAULT_INITRD_PA;
module_param(initrd_addr, ulong, 0444);
MODULE_PARM_DESC(initrd_addr, "Physical load address for initrd (default 0x22000000)");

static int wdt_sec = TC002_WDT_SEC_DEFAULT;
module_param(wdt_sec, int, 0444);
MODULE_PARM_DESC(wdt_sec, "SoC WDT timeout in seconds (clamped 10..45, default 45; 0 rejected in live mode)");

static int dry_run;
module_param(dry_run, int, 0444);
MODULE_PARM_DESC(dry_run, "1 = validate payload, SHA-256, DDR staging, descriptors, and exit without arming WDT");

static void (*fn_kernel_restart_prepare)(char *cmd);
static void (*fn_syscore_shutdown)(void);
static void (*fn___soft_restart)(void *addr);
static void (*fn__soft_restart)(unsigned long addr, bool disable_l2);
static void (*fn_v7_flush_kern_cache_all)(void);

static inline bool param_is_set(const char *s)
{
	return s && s[0] != '\0';
}

static inline unsigned long thumb_addr(unsigned long addr)
{
#ifdef CONFIG_THUMB2_KERNEL
	return addr | 1UL;
#else
	return addr;
#endif
}

/*
 * M3: Refuse loading under softboot=1 before touching staging DDR or hardware.
 * Inspects saved_command_line (when available via kallsyms), /proc/cmdline
 * (which prints saved_command_line directly), and OF /chosen/bootargs.
 * Fails closed (-EPERM) if softboot=1 is matched or if no cmdline source is readable.
 */
static int check_not_softbooted(void)
{
	bool checked = false;
	unsigned long sym_addr;
	struct file *f;
	struct device_node *chosen;
	const char *bootargs = NULL;

	sym_addr = kallsyms_lookup_name("saved_command_line");
	if (sym_addr) {
		const char *const *p = (const char *const *)sym_addr;
		if (*p) {
			checked = true;
			if (tc002_cmdline_has_token(*p, "softboot=1")) {
				pr_err("tc002_softboot: refusing load under softboot=1 (saved_command_line)\n");
				return -EPERM;
			}
		}
	}

	f = filp_open("/proc/cmdline", O_RDONLY, 0);
	if (!IS_ERR(f)) {
		char *buf = kzalloc(2048, GFP_KERNEL);
		if (!buf) {
			filp_close(f, NULL);
			return -ENOMEM;
		}
		{
			int n = kernel_read(f, 0, buf, 2047);
			filp_close(f, NULL);
			if (n > 0) {
				buf[n] = '\0';
				checked = true;
				if (tc002_cmdline_has_token(buf, "softboot=1")) {
					kfree(buf);
					pr_err("tc002_softboot: refusing load under softboot=1 (/proc/cmdline)\n");
					return -EPERM;
				}
			}
		}
		kfree(buf);
	}

	chosen = of_find_node_by_path("/chosen");
	if (chosen) {
		if (of_property_read_string(chosen, "bootargs", &bootargs) == 0 && bootargs) {
			checked = true;
			if (tc002_cmdline_has_token(bootargs, "softboot=1")) {
				of_node_put(chosen);
				pr_err("tc002_softboot: refusing load under softboot=1 (/chosen/bootargs)\n");
				return -EPERM;
			}
		}
		of_node_put(chosen);
	}

	if (!checked) {
		pr_err("tc002_softboot: unable to inspect running kernel cmdline; refusing load\n");
		return -EPERM;
	}

	return 0;
}

static int resolve_one(const char *name, unsigned long *out_va)
{
	unsigned long addr = kallsyms_lookup_name(name);

	if (!addr) {
		pr_err("tc002_softboot: kallsyms_lookup_name(%s) failed\n", name);
		return -ENOENT;
	}
	*out_va = addr;
	pr_info("tc002_softboot: sym %-26s = 0x%08lx\n", name, addr);
	return 0;
}

static int resolve_all_symbols(void)
{
	unsigned long a;
	int rc = 0;

	rc |= resolve_one("kernel_restart_prepare", &a);
	if (!rc)
		fn_kernel_restart_prepare = (void (*)(char *))thumb_addr(a);

	rc |= resolve_one("syscore_shutdown", &a);
	if (!rc)
		fn_syscore_shutdown = (void (*)(void))thumb_addr(a);

	rc |= resolve_one("__soft_restart", &a);
	if (!rc)
		fn___soft_restart = (void (*)(void *))thumb_addr(a);

	rc |= resolve_one("_soft_restart", &a);
	if (!rc)
		fn__soft_restart = (void (*)(unsigned long, bool))thumb_addr(a);

	rc |= resolve_one("v7_flush_kern_cache_all", &a);
	if (!rc)
		fn_v7_flush_kern_cache_all = (void (*)(void))thumb_addr(a);

	return rc ? -ENOENT : 0;
}

static void write_io_words(void __iomem *dst, const void *src, size_t bytes)
{
	const u32 *s = (const u32 *)src;
	size_t i;
	size_t words = (bytes + 3U) / 4U;

	for (i = 0; i < words; i++) {
		u32 w = 0;
		size_t off = i * 4U;

		if (off + 4U <= bytes)
			w = s[i];
		else
			memcpy(&w, (const u8 *)src + off, bytes - off);
		writel(w, (u8 __iomem *)dst + off);
	}
}

static int verify_io_words(void __iomem *dst, const void *src, size_t bytes)
{
	size_t i;
	size_t words = (bytes + 3U) / 4U;

	for (i = 0; i < words; i++) {
		u32 w = 0, got;
		size_t off = i * 4U;

		if (off + 4U <= bytes)
			w = ((const u32 *)src)[i];
		else
			memcpy(&w, (const u8 *)src + off, bytes - off);
		got = readl((u8 __iomem *)dst + off);
		if (got != w) {
			pr_err("tc002_softboot: staging verify mismatch at +0x%zx: got=0x%08x want=0x%08x\n",
			       off, got, w);
			return -EIO;
		}
	}
	return 0;
}

static void free_page_list(struct page_node *head)
{
	while (head) {
		struct page_node *n = head->next;

		if (head->page)
			__free_page(head->page);
		kfree(head);
		head = n;
	}
}

static void free_page_array(struct page_entry *arr, unsigned long count)
{
	unsigned long i;

	if (!arr)
		return;
	for (i = 0; i < count; i++) {
		if (arr[i].page)
			__free_page(arr[i].page);
	}
	vfree(arr);
}

/* Iterative O(N log N) heapsort of kept pages by physical address ascending */
static void sort_pages_by_pa(struct page_entry *arr, unsigned long n)
{
	unsigned long i;

	if (n < 2)
		return;

	for (i = n / 2; i > 0; i--) {
		unsigned long root = i - 1;
		while (root * 2 + 1 < n) {
			unsigned long child = root * 2 + 1;
			unsigned long swap_idx = root;

			if (arr[swap_idx].pa < arr[child].pa)
				swap_idx = child;
			if (child + 1 < n && arr[swap_idx].pa < arr[child + 1].pa)
				swap_idx = child + 1;
			if (swap_idx == root)
				break;
			{
				struct page_entry tmp = arr[root];
				arr[root] = arr[swap_idx];
				arr[swap_idx] = tmp;
			}
			root = swap_idx;
		}
	}

	for (i = n - 1; i > 0; i--) {
		struct page_entry tmp = arr[0];
		unsigned long root = 0;

		arr[0] = arr[i];
		arr[i] = tmp;

		while (root * 2 + 1 < i) {
			unsigned long child = root * 2 + 1;
			unsigned long swap_idx = root;

			if (arr[swap_idx].pa < arr[child].pa)
				swap_idx = child;
			if (child + 1 < i && arr[swap_idx].pa < arr[child + 1].pa)
				swap_idx = child + 1;
			if (swap_idx == root)
				break;
			tmp = arr[root];
			arr[root] = arr[swap_idx];
			arr[swap_idx] = tmp;
			root = swap_idx;
		}
	}
}

static int read_exact_file_to_buf(struct file *f, loff_t size, void *buf)
{
	loff_t off = 0;

	while (off < size) {
		size_t chunk = (size_t)min_t(loff_t, PAGE_SIZE, size - off);
		int n = kernel_read(f, off, (char *)buf + off, (unsigned long)chunk);

		if (n != (int)chunk)
			return n < 0 ? n : -EIO;
		off += chunk;
	}
	return 0;
}

static int read_cmdline_file(const char *path, char *out_buf, size_t max_len, size_t *out_len)
{
	struct file *f;
	loff_t size;
	int n;
	size_t len;

	f = filp_open(path, O_RDONLY, 0);
	if (IS_ERR(f)) {
		pr_err("tc002_softboot: open cmdline %s failed: %ld\n", path, PTR_ERR(f));
		return PTR_ERR(f);
	}

	size = i_size_read(file_inode(f));
	if (size <= 0 || size >= (loff_t)max_len) {
		pr_err("tc002_softboot: invalid cmdline size %lld (max %zu)\n",
		       (long long)size, max_len - 1);
		filp_close(f, NULL);
		return -EINVAL;
	}

	memset(out_buf, 0, max_len);
	n = kernel_read(f, 0, out_buf, (unsigned long)size);
	filp_close(f, NULL);
	if (n != (int)size) {
		pr_err("tc002_softboot: read cmdline failed: %d\n", n);
		return n < 0 ? n : -EIO;
	}

	len = (size_t)n;
	while (len > 0 && (out_buf[len - 1] == '\n' || out_buf[len - 1] == '\r' ||
			   out_buf[len - 1] == '\0' || out_buf[len - 1] == ' ')) {
		out_buf[--len] = '\0';
	}
	if (len == 0) {
		pr_err("tc002_softboot: empty cmdline in %s\n", path);
		return -EINVAL;
	}

	*out_len = len;
	return 0;
}

static int stage_file_with_sha256(struct file *f,
				  loff_t file_size,
				  const char *label,
				  const u8 expected_sha[TC002_SHA256_DIGEST_LEN],
				  bool validate_kernel_hdr,
				  struct page_entry *pages,
				  unsigned long *page_idx,
				  unsigned long total_pages,
				  u32 dst_base_pa,
				  struct tc002_copy_desc *descs,
				  size_t *num_descs,
				  struct tc002_sha256_ctx *sha_ctx,
				  enum tc002_image_kind *out_kind)
{
	loff_t offset = 0;
	u32 dst_pa = dst_base_pa;
	bool first_page = true;
	u8 actual_sha[TC002_SHA256_DIGEST_LEN];
	int rc;

	tc002_sha256_init(sha_ctx);

	while (offset < file_size) {
		size_t chunk = (size_t)min_t(loff_t, PAGE_SIZE, file_size - offset);
		void *va;
		int n;

		if (*page_idx >= total_pages)
			return -ENOMEM;

		va = page_address(pages[*page_idx].page);
		if (chunk < PAGE_SIZE)
			memset(va, 0, PAGE_SIZE);

		n = kernel_read(f, offset, va, (unsigned long)chunk);
		if (n != (int)chunk) {
			pr_err("tc002_softboot: %s read at %lld got %d (want %zu)\n",
			       label, (long long)offset, n, chunk);
			return n < 0 ? n : -EIO;
		}

		/* Hash exact bytes resident in staged high page (closes USB TOCTOU) */
		tc002_sha256_update(sha_ctx, va, chunk);

		if (validate_kernel_hdr && first_page) {
			enum tc002_image_kind kind = tc002_detect_image_kind(va, chunk);
			if (kind == TC002_IMG_INVALID) {
				u32 w0 = tc002_read_le32((const u8 *)va);
				u32 w1 = tc002_read_le32((const u8 *)va + 4);
				u32 wz = chunk >= 0x28 ? tc002_read_le32((const u8 *)va + 0x24) : 0;
				pr_err("tc002_softboot: unsupported kernel image header (w0=%08x w1=%08x +0x24=%08x)\n",
				       w0, w1, wz);
				return -EINVAL;
			}
			if (out_kind)
				*out_kind = kind;
			pr_info("tc002_softboot: detected %s payload (%lld bytes)\n",
				kind == TC002_IMG_ZIMAGE ? "ARM zImage" : "ARM Image",
				(long long)file_size);
			first_page = false;
		}

		rc = tc002_desc_append(descs, TC002_MAX_DESCS, num_descs,
				       pages[*page_idx].pa, dst_pa,
				       (u32)((chunk + 3U) >> 2));
		if (rc) {
			pr_err("tc002_softboot: copy descriptor table overflow (%zu/%u)\n",
			       *num_descs, TC002_MAX_DESCS);
			return rc;
		}

		offset += chunk;
		dst_pa += (u32)PAGE_SIZE;
		(*page_idx)++;
	}

	tc002_sha256_final(sha_ctx, actual_sha);
	if (!tc002_sha256_equal(actual_sha, expected_sha)) {
		char got_hex[TC002_SHA256_HEX_LEN + 1];
		char want_hex[TC002_SHA256_HEX_LEN + 1];

		tc002_format_sha256_hex(actual_sha, got_hex);
		tc002_format_sha256_hex(expected_sha, want_hex);
		pr_err("tc002_softboot: %s SHA-256 mismatch: got=%s want=%s\n",
		       label, got_hex, want_hex);
		return -EIO;
	}

	pr_info("tc002_softboot: %s SHA-256 verified (%lld bytes)\n",
		label, (long long)file_size);
	return 0;
}

static int stage_buffer_to_pages(const void *buf,
				 size_t size,
				 struct page_entry *pages,
				 unsigned long *page_idx,
				 unsigned long total_pages,
				 u32 dst_base_pa,
				 struct tc002_copy_desc *descs,
				 size_t *num_descs)
{
	size_t offset = 0;
	u32 dst_pa = dst_base_pa;
	int rc;

	while (offset < size) {
		size_t chunk = min_t(size_t, PAGE_SIZE, size - offset);
		void *va;

		if (*page_idx >= total_pages)
			return -ENOMEM;

		va = page_address(pages[*page_idx].page);
		if (chunk < PAGE_SIZE)
			memset(va, 0, PAGE_SIZE);
		memcpy(va, (const u8 *)buf + offset, chunk);

		rc = tc002_desc_append(descs, TC002_MAX_DESCS, num_descs,
				       pages[*page_idx].pa, dst_pa,
				       (u32)((chunk + 3U) >> 2));
		if (rc)
			return rc;

		offset += chunk;
		dst_pa += (u32)PAGE_SIZE;
		(*page_idx)++;
	}

	return 0;
}

static void arm_soc_wdt(void __iomem *wdt_va, unsigned int seconds)
{
	u32 ticks = (u32)seconds * WDT_CLK_HZ;

	writew(1U, (u8 __iomem *)wdt_va + WDT_CLR_OFF);
	writew((u16)(ticks >> 16), (u8 __iomem *)wdt_va + WDT_MAX_PRD_H_OFF);
	writew((u16)(ticks & 0xFFFFU), (u8 __iomem *)wdt_va + WDT_MAX_PRD_L_OFF);
	writew(1U, (u8 __iomem *)wdt_va + WDT_CLR_OFF);
	dsb(sy);
}

static void cpu1_park_fn(void *info)
{
	raw_local_irq_disable();
	local_fiq_disable();

	/* __soft_restart lives in vmlinux (0xc000xxxx, mapped by idmap_pgd) */
	fn___soft_restart((void *)(TC002_STAGING_PA + TC002_CPU1_PEN_OFF));
}

static void halt_uhc0(void __iomem *uhc0_va)
{
	u16 cmd;
	int tries = 100;

	writew(0U, (u8 __iomem *)uhc0_va + UHC_USBINTR_OFF);
	cmd = readw((u8 __iomem *)uhc0_va + UHC_USBCMD_OFF);
	writew(cmd & (u16)~0x0031U, (u8 __iomem *)uhc0_va + UHC_USBCMD_OFF);
	while (tries-- > 0) {
		if (readw((u8 __iomem *)uhc0_va + UHC_USBSTS_OFF) & 0x1000U)
			break;
		udelay(50);
	}
	writew(0x003FU, (u8 __iomem *)uhc0_va + UHC_USBSTS_OFF);
	dsb(sy);
}

static void quiesce_gic(void __iomem *gic_va)
{
	int i;

	writel(0U, (u8 __iomem *)gic_va + GICD_CTLR_OFF);
	for (i = 0; i < 8; i++) {
		writel(0xFFFFFFFFU, (u8 __iomem *)gic_va + GICD_ICENABLER_OFF + i * 4);
		writel(0xFFFFFFFFU, (u8 __iomem *)gic_va + GICD_ICPENDR_OFF + i * 4);
		writel(0xFFFFFFFFU, (u8 __iomem *)gic_va + GICD_ICACTIVER_OFF + i * 4);
	}
	writel(0U, (u8 __iomem *)gic_va + GICC_CTLR_OFF);
	dsb(sy);
}

static int __init tc002_softboot_init(void)
{
	void __iomem *staging_va = NULL;
	void __iomem *riu_smp_va = NULL;
	void __iomem *gic_va = NULL;
	void __iomem *uhc0_va = NULL;
	void __iomem *wdt_va = NULL;
	struct file *img_file = NULL;
	struct file *dtb_file = NULL;
	struct file *initrd_file = NULL;
	loff_t img_size = 0;
	loff_t dtb_raw_size = 0;
	loff_t initrd_size = 0;
	void *raw_dtb = NULL;
	void *patched_dtb = NULL;
	size_t patched_dtb_size = 0;
	char *cmdline_buf = NULL;
	size_t cmdline_len = 0;
	u32 *atag_buf = NULL;
	size_t atag_bytes = 0;
	struct tc002_copy_desc *descs = NULL;
	size_t num_descs = 0;
	struct tc002_sha256_ctx *sha_ctx = NULL;
	struct page_entry *keep_pages = NULL;
	struct page_node *disc_head = NULL;
	unsigned long keep_count = 0, disc_count = 0;
	unsigned long pages_needed = 0, page_idx = 0;
	struct tc002_layout_spec layout;
	struct tc002_interval dests[4];
	size_t ndests = 0;
	u8 want_img_sha[TC002_SHA256_DIGEST_LEN];
	u8 want_dtb_sha[TC002_SHA256_DIGEST_LEN];
	u8 want_initrd_sha[TC002_SHA256_DIGEST_LEN];
	bool has_dtb = param_is_set(dtb_path);
	bool has_initrd = param_is_set(initrd_path);
	int effective_wdt = 0;
	enum tc002_image_kind img_kind = TC002_IMG_INVALID;
	size_t tramp0_len = (size_t)(tc002_cpu0_tramp_end - tc002_cpu0_tramp_start);
	size_t pen1_len = (size_t)(tc002_cpu1_pen_end - tc002_cpu1_pen_start);
	u32 r2_boot_pa, r3_kernel_pa;
	u32 saved_staging0 = 0;
	unsigned int online_cpus;
	int rc = 0;

	/* Compile-time layout invariants */
	BUILD_BUG_ON(sizeof(struct tc002_copy_desc) != 12);
	BUILD_BUG_ON(TC002_DESC_OFF + (unsigned long)TC002_MAX_DESCS * sizeof(struct tc002_copy_desc) > TC002_ATAG_OFF);
	BUILD_BUG_ON(TC002_ATAG_OFF + TC002_ATAG_BUF_SIZE > TC002_STAGING_SIZE);
	BUILD_BUG_ON(TC002_R3_SLOT_OFF + 4UL > TC002_DESC_OFF);

	/* M3: First check — refuse loading under softboot=1 before touching anything */
	rc = check_not_softbooted();
	if (rc)
		return rc;

	pr_info("tc002_softboot: init v2 (dry_run=%d wdt_sec=%d kernel=0x%lx dtb=%s initrd=%s)\n",
		dry_run, wdt_sec, kernel_addr,
		has_dtb ? dtb_path : "<atag>",
		has_initrd ? initrd_path : "<none>");

	/* M2: Validate and clamp WDT timeout (10..45, reject 0 in live mode) */
	rc = tc002_validate_wdt_sec(wdt_sec, dry_run, &effective_wdt);
	if (rc) {
		pr_err("tc002_softboot: invalid wdt_sec=%d (live requires >0, clamped to 10..45)\n",
		       wdt_sec);
		return rc;
	}
	if (effective_wdt != wdt_sec)
		pr_warn("tc002_softboot: clamped wdt_sec %d -> %d\n", wdt_sec, effective_wdt);

	/* Validate required parameters and SHA-256 hex strings */
	if (!param_is_set(image_path) || !param_is_set(cmdline_path)) {
		pr_err("tc002_softboot: image_path and cmdline_path are required\n");
		return -EINVAL;
	}
	if (tc002_parse_sha256_hex(image_sha256, want_img_sha) != 0) {
		pr_err("tc002_softboot: invalid or missing image_sha256\n");
		return -EINVAL;
	}
	if (has_dtb && tc002_parse_sha256_hex(dtb_sha256, want_dtb_sha) != 0) {
		pr_err("tc002_softboot: invalid or missing dtb_sha256\n");
		return -EINVAL;
	}
	if (has_initrd && tc002_parse_sha256_hex(initrd_sha256, want_initrd_sha) != 0) {
		pr_err("tc002_softboot: invalid or missing initrd_sha256\n");
		return -EINVAL;
	}

	if (tramp0_len == 0 || tramp0_len > TC002_CPU1_PEN_OFF ||
	    pen1_len == 0 || pen1_len > (TC002_CPU1_FLAG_OFF - TC002_CPU1_PEN_OFF)) {
		pr_err("tc002_softboot: invalid trampoline sizes (%zu, %zu)\n",
		       tramp0_len, pen1_len);
		return -EINVAL;
	}

	rc = resolve_all_symbols();
	if (rc)
		return rc;

	cmdline_buf = kzalloc(TC002_MAX_CMDLINE_BYTES, GFP_KERNEL);
	atag_buf = kzalloc(TC002_ATAG_BUF_SIZE, GFP_KERNEL);
	sha_ctx = kzalloc(sizeof(*sha_ctx), GFP_KERNEL);
	descs = vzalloc(TC002_MAX_DESCS * sizeof(*descs));
	if (!cmdline_buf || !atag_buf || !sha_ctx || !descs) {
		rc = -ENOMEM;
		goto out_err;
	}

	rc = read_cmdline_file(cmdline_path, cmdline_buf, TC002_MAX_CMDLINE_BYTES, &cmdline_len);
	if (rc)
		goto out_err;

	/* Open kernel image and check size */
	img_file = filp_open(image_path, O_RDONLY, 0);
	if (IS_ERR(img_file)) {
		rc = PTR_ERR(img_file);
		img_file = NULL;
		pr_err("tc002_softboot: open image %s failed: %d\n", image_path, rc);
		goto out_err;
	}
	img_size = i_size_read(file_inode(img_file));
	if (img_size < (loff_t)TC002_MIN_IMAGE_BYTES || img_size > (loff_t)TC002_MAX_IMAGE_BYTES) {
		pr_err("tc002_softboot: invalid image size %lld\n", (long long)img_size);
		rc = -EINVAL;
		goto out_err;
	}

	/* Open optional initrd and check size */
	if (has_initrd) {
		initrd_file = filp_open(initrd_path, O_RDONLY, 0);
		if (IS_ERR(initrd_file)) {
			rc = PTR_ERR(initrd_file);
			initrd_file = NULL;
			pr_err("tc002_softboot: open initrd %s failed: %d\n", initrd_path, rc);
			goto out_err;
		}
		initrd_size = i_size_read(file_inode(initrd_file));
		if (initrd_size < (loff_t)TC002_MIN_INITRD_BYTES ||
		    initrd_size > (loff_t)TC002_MAX_INITRD_BYTES) {
			pr_err("tc002_softboot: invalid initrd size %lld\n", (long long)initrd_size);
			rc = -EINVAL;
			goto out_err;
		}
	}

	/* Optional external DTB: read, verify raw SHA-256, then patch /chosen via libfdt */
	if (has_dtb) {
		u8 actual_dtb_sha[TC002_SHA256_DIGEST_LEN];
		size_t patched_cap;

		dtb_file = filp_open(dtb_path, O_RDONLY, 0);
		if (IS_ERR(dtb_file)) {
			rc = PTR_ERR(dtb_file);
			dtb_file = NULL;
			pr_err("tc002_softboot: open dtb %s failed: %d\n", dtb_path, rc);
			goto out_err;
		}
		dtb_raw_size = i_size_read(file_inode(dtb_file));
		if (dtb_raw_size < (loff_t)TC002_MIN_DTB_BYTES ||
		    dtb_raw_size > (loff_t)TC002_MAX_DTB_BYTES) {
			pr_err("tc002_softboot: invalid dtb size %lld\n", (long long)dtb_raw_size);
			rc = -EINVAL;
			goto out_err;
		}

		raw_dtb = vmalloc((unsigned long)dtb_raw_size);
		if (!raw_dtb) {
			rc = -ENOMEM;
			goto out_err;
		}
		rc = read_exact_file_to_buf(dtb_file, dtb_raw_size, raw_dtb);
		filp_close(dtb_file, NULL);
		dtb_file = NULL;
		if (rc) {
			pr_err("tc002_softboot: read dtb failed: %d\n", rc);
			goto out_err;
		}

		tc002_sha256_init(sha_ctx);
		tc002_sha256_update(sha_ctx, raw_dtb, (size_t)dtb_raw_size);
		tc002_sha256_final(sha_ctx, actual_dtb_sha);
		if (!tc002_sha256_equal(actual_dtb_sha, want_dtb_sha)) {
			pr_err("tc002_softboot: dtb SHA-256 mismatch\n");
			rc = -EIO;
			goto out_err;
		}
		pr_info("tc002_softboot: dtb SHA-256 verified (%lld bytes)\n",
			(long long)dtb_raw_size);

		patched_cap = (size_t)dtb_raw_size + cmdline_len + 4096U;
		if (patched_cap > TC002_MAX_DTB_BYTES)
			patched_cap = TC002_MAX_DTB_BYTES;
		patched_dtb = vmalloc(patched_cap);
		if (!patched_dtb) {
			rc = -ENOMEM;
			goto out_err;
		}

		rc = tc002_fdt_patch_chosen(raw_dtb, (size_t)dtb_raw_size,
					    patched_dtb, patched_cap,
					    cmdline_buf,
					    has_initrd,
					    (u32)initrd_addr,
					    (u32)initrd_size,
					    &patched_dtb_size);
		vfree(raw_dtb);
		raw_dtb = NULL;
		if (rc) {
			pr_err("tc002_softboot: libfdt /chosen patch failed: %d\n", rc);
			goto out_err;
		}
		pr_info("tc002_softboot: patched DTB /chosen via libfdt (%zu bytes)\n",
			patched_dtb_size);
	} else {
		atag_bytes = tc002_build_atags(atag_buf, TC002_ATAG_BUF_SIZE,
					       cmdline_buf, cmdline_len,
					       has_initrd,
					       (u32)initrd_addr,
					       (u32)initrd_size);
		if (atag_bytes == 0) {
			pr_err("tc002_softboot: tc002_build_atags failed\n");
			rc = -EINVAL;
			goto out_err;
		}
		pr_info("tc002_softboot: built ATAGs (%zu bytes, cmdline_len=%zu, initrd=%s)\n",
			atag_bytes, cmdline_len, has_initrd ? "ATAG_INITRD2" : "none");
	}

	/* Validate DDR bounds and pairwise non-overlap across all destination intervals */
	memset(&layout, 0, sizeof(layout));
	layout.kernel_addr = (u32)kernel_addr;
	layout.kernel_size = (u32)img_size;
	layout.has_dtb = has_dtb;
	layout.dtb_addr = (u32)dtb_addr;
	layout.dtb_size = (u32)patched_dtb_size;
	layout.has_initrd = has_initrd;
	layout.initrd_addr = (u32)initrd_addr;
	layout.initrd_size = (u32)initrd_size;

	rc = tc002_validate_layout(&layout, dests, ARRAY_SIZE(dests), &ndests);
	if (rc) {
		pr_err("tc002_softboot: invalid/overlapping load layout (k=0x%lx+%lld dtb=0x%lx+%zu initrd=0x%lx+%lld)\n",
		       kernel_addr, (long long)img_size,
		       dtb_addr, patched_dtb_size,
		       initrd_addr, (long long)initrd_size);
		goto out_err;
	}

	pages_needed = (unsigned long)((img_size + PAGE_SIZE - 1) >> PAGE_SHIFT);
	if (has_dtb)
		pages_needed += (unsigned long)((patched_dtb_size + PAGE_SIZE - 1) >> PAGE_SHIFT);
	if (has_initrd)
		pages_needed += (unsigned long)((initrd_size + PAGE_SIZE - 1) >> PAGE_SHIFT);

	keep_pages = vmalloc(pages_needed * sizeof(*keep_pages));
	if (!keep_pages) {
		rc = -ENOMEM;
		goto out_err;
	}

	/*
	 * Collect order-0 source pages strictly disjoint from ALL active destination
	 * intervals ([kernel], [dtb], [initrd], [ATAG]) and staging/ramlog DDR.
	 */
	while (keep_count < pages_needed) {
		struct page *pg = alloc_page(GFP_KERNEL);
		u32 pa;

		if (!pg) {
			pr_err("tc002_softboot: alloc_page OOM at %lu/%lu (disc=%lu)\n",
			       keep_count, pages_needed, disc_count);
			rc = -ENOMEM;
			goto out_err;
		}
		pa = (u32)page_to_phys(pg);

		if (tc002_src_page_is_safe(pa, (u32)PAGE_SIZE, dests, ndests)) {
			keep_pages[keep_count].page = pg;
			keep_pages[keep_count].pa = pa;
			keep_count++;
		} else {
			struct page_node *node = kmalloc(sizeof(*node), GFP_KERNEL);
			if (!node) {
				__free_page(pg);
				rc = -ENOMEM;
				goto out_err;
			}
			node->page = pg;
			node->next = disc_head;
			disc_head = node;
			disc_count++;
			if (disc_count > MAX_DISCARD_PAGES) {
				pr_err("tc002_softboot: too many colliding pages discarded (%lu)\n",
				       disc_count);
				rc = -ENOMEM;
				goto out_err;
			}
		}
	}

	free_page_list(disc_head);
	disc_head = NULL;
	sort_pages_by_pa(keep_pages, keep_count);
	pr_info("tc002_softboot: allocated %lu collision-free pages (discarded %lu colliding pages)\n",
		keep_count, disc_count);

	/* Stage kernel into safe high pages and verify SHA-256 over staged bytes */
	rc = stage_file_with_sha256(img_file, img_size, "kernel",
				    want_img_sha, true,
				    keep_pages, &page_idx, keep_count,
				    (u32)kernel_addr,
				    descs, &num_descs, sha_ctx, &img_kind);
	filp_close(img_file, NULL);
	img_file = NULL;
	if (rc)
		goto out_err;

	/* Stage patched DTB into safe high pages (not crammed into ATAG_OFF) */
	if (has_dtb) {
		rc = stage_buffer_to_pages(patched_dtb, patched_dtb_size,
					   keep_pages, &page_idx, keep_count,
					   (u32)dtb_addr, descs, &num_descs);
		vfree(patched_dtb);
		patched_dtb = NULL;
		if (rc)
			goto out_err;
	}

	/* Stage optional initrd into safe high pages and verify SHA-256 over staged bytes */
	if (has_initrd) {
		rc = stage_file_with_sha256(initrd_file, initrd_size, "initrd",
					    want_initrd_sha, false,
					    keep_pages, &page_idx, keep_count,
					    (u32)initrd_addr,
					    descs, &num_descs, sha_ctx, NULL);
		filp_close(initrd_file, NULL);
		initrd_file = NULL;
		if (rc)
			goto out_err;
	}

	/* In ATAG mode, append staging ATAG_OFF -> 0x20000100 descriptor */
	if (!has_dtb) {
		rc = tc002_desc_append(descs, TC002_MAX_DESCS, &num_descs,
				       (u32)(TC002_STAGING_PA + TC002_ATAG_OFF),
				       (u32)TC002_ATAG_LOAD_PA,
				       (u32)(atag_bytes >> 2));
		if (rc)
			goto out_err;
	}

	rc = tc002_desc_terminate(descs, TC002_MAX_DESCS, &num_descs);
	if (rc)
		goto out_err;

	r2_boot_pa = has_dtb ? (u32)dtb_addr : (u32)TC002_ATAG_LOAD_PA;
	r3_kernel_pa = (u32)kernel_addr;
	pr_info("tc002_softboot: coalesced %zu descriptors (r2=0x%08x r3=0x%08x)\n",
		num_descs, r2_boot_pa, r3_kernel_pa);

	/* Map staging DDR and MMIO peripherals (no dead RAMLOG_PA ioremap) */
	staging_va = ioremap_nocache(TC002_STAGING_PA, TC002_STAGING_SIZE);
	if (!staging_va) {
		pr_err("tc002_softboot: ioremap_nocache(0x%lx) failed\n", TC002_STAGING_PA);
		rc = -ENOMEM;
		goto out_err;
	}

	saved_staging0 = readl(staging_va);
	writel(0xA55A1234U, staging_va);
	if (readl(staging_va) != 0xA55A1234U) {
		pr_err("tc002_softboot: staging DDR R/W test 1 failed\n");
		rc = -EIO;
		goto out_err;
	}
	writel(0x5AA5F00DU, staging_va);
	if (readl(staging_va) != 0x5AA5F00DU) {
		pr_err("tc002_softboot: staging DDR R/W test 2 failed\n");
		rc = -EIO;
		goto out_err;
	}
	writel(saved_staging0, staging_va);

	riu_smp_va = ioremap_nocache(RIU_SMP_BASE_PA, RIU_SMP_SIZE);
	gic_va = ioremap_nocache(GIC_BASE_PA, GIC_SIZE);
	uhc0_va = ioremap_nocache(UHC0_BASE_PA, UHC0_SIZE);
	wdt_va = ioremap_nocache(WDT_BASE_PA, WDT_SIZE);
	if (!riu_smp_va || !gic_va || !uhc0_va || !wdt_va) {
		pr_err("tc002_softboot: ioremap RIU/GIC/UHC0/WDT failed\n");
		rc = -ENOMEM;
		goto out_err;
	}

	if (dry_run) {
		write_io_words((u8 __iomem *)staging_va + TC002_CPU0_TRAMP_OFF,
			       tc002_cpu0_tramp_start, tramp0_len);
		write_io_words((u8 __iomem *)staging_va + TC002_CPU1_PEN_OFF,
			       tc002_cpu1_pen_start, pen1_len);
		write_io_words((u8 __iomem *)staging_va + TC002_DESC_OFF,
			       descs, num_descs * sizeof(*descs));
		if (!has_dtb)
			write_io_words((u8 __iomem *)staging_va + TC002_ATAG_OFF,
				       atag_buf, atag_bytes);
		writel(0U, (u8 __iomem *)staging_va + TC002_CPU1_FLAG_OFF);
		writel(r2_boot_pa, (u8 __iomem *)staging_va + TC002_R2_SLOT_OFF);
		writel(r3_kernel_pa, (u8 __iomem *)staging_va + TC002_R3_SLOT_OFF);

		rc |= verify_io_words((u8 __iomem *)staging_va + TC002_CPU0_TRAMP_OFF,
				      tc002_cpu0_tramp_start, tramp0_len);
		rc |= verify_io_words((u8 __iomem *)staging_va + TC002_CPU1_PEN_OFF,
				      tc002_cpu1_pen_start, pen1_len);
		rc |= verify_io_words((u8 __iomem *)staging_va + TC002_DESC_OFF,
				      descs, num_descs * sizeof(*descs));
		if (!has_dtb)
			rc |= verify_io_words((u8 __iomem *)staging_va + TC002_ATAG_OFF,
					      atag_buf, atag_bytes);
		if (readl((u8 __iomem *)staging_va + TC002_R2_SLOT_OFF) != r2_boot_pa ||
		    readl((u8 __iomem *)staging_va + TC002_R3_SLOT_OFF) != r3_kernel_pa)
			rc = -EIO;

		if (rc == 0)
			pr_info("tc002_softboot: DRY_RUN_PASS kind=%s image=%lld dtb=%zu initrd=%lld descs=%zu r2=0x%08x r3=0x%08x wdt=%d\n",
				img_kind == TC002_IMG_ZIMAGE ? "zImage" : "Image",
				(long long)img_size, patched_dtb_size, (long long)initrd_size,
				num_descs, r2_boot_pa, r3_kernel_pa, effective_wdt);

		goto out_err;
	}

	/* ---- LIVE SOFT-BOOT EXECUTION (NO RETURN) ---- */
	write_io_words((u8 __iomem *)staging_va + TC002_CPU0_TRAMP_OFF,
		       tc002_cpu0_tramp_start, tramp0_len);
	write_io_words((u8 __iomem *)staging_va + TC002_CPU1_PEN_OFF,
		       tc002_cpu1_pen_start, pen1_len);
	write_io_words((u8 __iomem *)staging_va + TC002_DESC_OFF,
		       descs, num_descs * sizeof(*descs));
	if (!has_dtb)
		write_io_words((u8 __iomem *)staging_va + TC002_ATAG_OFF,
			       atag_buf, atag_bytes);
	writel(0U, (u8 __iomem *)staging_va + TC002_CPU1_FLAG_OFF);
	writel(r2_boot_pa, (u8 __iomem *)staging_va + TC002_R2_SLOT_OFF);
	writel(r3_kernel_pa, (u8 __iomem *)staging_va + TC002_R3_SLOT_OFF);
	writel(1U, (u8 __iomem *)staging_va + TC002_STAGE_OFF);
	dsb(sy);

	/* Flush all caches so source pages in high DRAM are coherent with memory */
	fn_v7_flush_kern_cache_all();

	/* Clear secondary magic before parking CPU1 */
	writew(0U, (u8 __iomem *)riu_smp_va + SECOND_MAGIC_OFF);
	dsb(sy);

	/* Pin execution to CPU0 */
	set_cpus_allowed_ptr(current, cpumask_of(0));

	/* M2/M4: Arm SoC hardware WDT BEFORE kernel_restart_prepare() */
	pr_info("tc002_softboot: arming WDT (%ds) and preparing restart\n", effective_wdt);
	arm_soc_wdt(wdt_va, (unsigned int)effective_wdt);

	/* kernel_restart_prepare() invokes device_shutdown() internally; do not call twice */
	fn_kernel_restart_prepare(NULL);
	halt_uhc0(uhc0_va);
	writel(2U, (u8 __iomem *)staging_va + TC002_STAGE_OFF);
	dsb(sy);

	online_cpus = num_online_cpus();
	if (online_cpus > 1 && cpu_online(1)) {
		unsigned long timeout_loops = 200000; /* ~2s */
		bool parked = false;

		pr_info("tc002_softboot: parking CPU1 at 0x%08lx\n",
			TC002_STAGING_PA + TC002_CPU1_PEN_OFF);
		rc = smp_call_function_single(1, cpu1_park_fn, NULL, 0);
		if (rc)
			pr_warn("tc002_softboot: smp_call_function_single(1) returned %d\n", rc);

		while (timeout_loops--) {
			if (readl((u8 __iomem *)staging_va + TC002_CPU1_FLAG_OFF) == CPU1_PARKED_MAGIC) {
				parked = true;
				break;
			}
			udelay(10);
		}
		if (!parked) {
			/* M4: Never jump into overwritten memory with CPU1 unparked */
			pr_err("tc002_softboot: CPU1 park handshake timed out; arming 1s WDT reset\n");
			raw_local_irq_disable();
			local_fiq_disable();
			arm_soc_wdt(wdt_va, 1U);
			for (;;)
				cpu_relax();
		}
		pr_info("tc002_softboot: CPU1 parked cleanly\n");
	}
	writel(3U, (u8 __iomem *)staging_va + TC002_STAGE_OFF);
	dsb(sy);

	raw_local_irq_disable();
	local_fiq_disable();

	fn_syscore_shutdown();
	quiesce_gic(gic_va);

	/* Refresh full WDT window right before entering trampoline */
	arm_soc_wdt(wdt_va, (unsigned int)effective_wdt);
	writel(4U, (u8 __iomem *)staging_va + TC002_STAGE_OFF);
	dsb(sy);

	/* Never returns: disables MMU/caches and branches to 0x23FE0000 in ARM mode */
	fn__soft_restart(TC002_STAGING_PA + TC002_CPU0_TRAMP_OFF, true);

	return 0;

out_err:
	if (img_file)
		filp_close(img_file, NULL);
	if (dtb_file)
		filp_close(dtb_file, NULL);
	if (initrd_file)
		filp_close(initrd_file, NULL);
	if (raw_dtb)
		vfree(raw_dtb);
	if (patched_dtb)
		vfree(patched_dtb);
	free_page_list(disc_head);
	free_page_array(keep_pages, keep_count);
	if (descs)
		vfree(descs);
	kfree(sha_ctx);
	kfree(atag_buf);
	kfree(cmdline_buf);
	if (wdt_va)
		iounmap(wdt_va);
	if (uhc0_va)
		iounmap(uhc0_va);
	if (gic_va)
		iounmap(gic_va);
	if (riu_smp_va)
		iounmap(riu_smp_va);
	if (staging_va)
		iounmap(staging_va);
	return rc;
}

static void __exit tc002_softboot_exit(void)
{
	pr_info("tc002_softboot: exit\n");
}

module_init(tc002_softboot_init);
module_exit(tc002_softboot_exit);

MODULE_LICENSE("GPL");
MODULE_AUTHOR("TC002 Dual-Boot Platform");
MODULE_DESCRIPTION("Hardened ARMv7 soft-reboot loader v2 for SigmaStar SSD210");
