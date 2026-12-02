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
#include <linux/sched.h>
#include <linux/slab.h>
#include <linux/smp.h>
#include <linux/string.h>
#include <asm/barrier.h>
#include <asm/irqflags.h>
#include <asm/memory.h>
#include <asm/page.h>

#define STAGING_PA          0x23FE0000UL
#define STAGING_SIZE        0x00010000UL
#define CPU0_TRAMP_OFF      0x0000UL
#define CPU1_PEN_OFF        0x1000UL
#define CPU1_FLAG_OFF       0x1F00UL
#define STAGE_OFF           0x1F04UL
#define DESC_OFF            0x2000UL
#define ATAG_OFF            0x8000UL
#define MAX_DESCS           2048U

#define CPU1_PARKED_MAGIC   0xCAFE1111U

#define KERNEL_LOAD_PA      0x20008000UL
#define ATAG_LOAD_PA        0x20000100UL
#define SAFE_SRC_MIN_PA     0x20800000UL
#define SAFE_SRC_MAX_PA     STAGING_PA
#define MAX_IMAGE_BYTES     (7680UL * 1024UL)   /* 7.5 MiB */
#define MIN_IMAGE_BYTES     (512UL * 1024UL)
#define MAX_CMDLINE_BYTES   1024UL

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

#define RAMLOG_PA           0x23FF0000UL
#define RAMLOG_SIZE         0x10000UL

#define ATAG_NONE           0x00000000U
#define ATAG_CORE           0x54410001U
#define ATAG_CMDLINE        0x54410009U

struct copy_desc {
	u32 src_pa;
	u32 dst_pa;
	u32 words;
};

struct page_node {
	struct page *page;
	u32 pa;
	struct page_node *next;
};

extern const u8 tc002_cpu0_tramp_start[];
extern const u8 tc002_cpu0_tramp_end[];
extern const u8 tc002_cpu1_pen_start[];
extern const u8 tc002_cpu1_pen_end[];

static char *image_path = "/tmp/p1/Image.next";
module_param(image_path, charp, 0444);
MODULE_PARM_DESC(image_path, "Path to uncompressed ARM Linux Image");

static char *cmdline_path = "/tmp/p1/softboot.cmdline";
module_param(cmdline_path, charp, 0444);
MODULE_PARM_DESC(cmdline_path, "Path to kernel command line file");

static int dry_run = 0;
module_param(dry_run, int, 0444);
MODULE_PARM_DESC(dry_run, "1 = validate symbols, DDR staging, pages, ATAGs and exit cleanly");

static int wdt_sec = 0;
module_param(wdt_sec, int, 0444);
MODULE_PARM_DESC(wdt_sec, "If > 0, arm SigmaStar hardware WDT for N seconds (1..300) before soft-boot");

static void (*fn_kernel_restart_prepare)(char *cmd);
static void (*fn_device_shutdown)(void);
static void (*fn_syscore_shutdown)(void);
static void (*fn___soft_restart)(void *addr);
static void (*fn__soft_restart)(unsigned long addr, bool disable_l2);
static void (*fn_v7_flush_kern_cache_all)(void);

static inline unsigned long thumb_addr(unsigned long addr)
{
#ifdef CONFIG_THUMB2_KERNEL
	return addr | 1UL;
#else
	return addr;
#endif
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
	if (!rc) fn_kernel_restart_prepare = (void (*)(char *))thumb_addr(a);

	rc |= resolve_one("device_shutdown", &a);
	if (!rc) fn_device_shutdown = (void (*)(void))thumb_addr(a);

	rc |= resolve_one("syscore_shutdown", &a);
	if (!rc) fn_syscore_shutdown = (void (*)(void))thumb_addr(a);

	rc |= resolve_one("__soft_restart", &a);
	if (!rc) fn___soft_restart = (void (*)(void *))thumb_addr(a);

	rc |= resolve_one("_soft_restart", &a);
	if (!rc) fn__soft_restart = (void (*)(unsigned long, bool))thumb_addr(a);

	rc |= resolve_one("v7_flush_kern_cache_all", &a);
	if (!rc) fn_v7_flush_kern_cache_all = (void (*)(void))thumb_addr(a);

	if (rc)
		return -ENOENT;

	return 0;
}

static void write_io_words(void __iomem *dst, const void *src, size_t bytes)
{
	const u32 *s = (const u32 *)src;
	size_t i;
	size_t words = (bytes + 3) / 4;

	for (i = 0; i < words; i++) {
		u32 w = 0;
		size_t off = i * 4;
		if (off + 4 <= bytes) {
			w = s[i];
		} else {
			memcpy(&w, (const u8 *)src + off, bytes - off);
		}
		writel(w, (u8 __iomem *)dst + off);
	}
}

static int verify_io_words(void __iomem *dst, const void *src, size_t bytes)
{
	size_t i;
	size_t words = (bytes + 3) / 4;

	for (i = 0; i < words; i++) {
		u32 w = 0, got;
		size_t off = i * 4;
		if (off + 4 <= bytes) {
			w = ((const u32 *)src)[i];
		} else {
			memcpy(&w, (const u8 *)src + off, bytes - off);
		}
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

static size_t build_atag_buffer(u32 *buf, size_t buf_bytes, const char *cmdline, size_t cmdline_len)
{
	u32 *p = buf;
	u32 cmd_words = (u32)((cmdline_len + 1U + 3U) >> 2);
	u32 total_words = 5U + (2U + cmd_words) + 2U;

	if ((size_t)total_words * 4U > buf_bytes)
		return 0;

	memset(buf, 0, buf_bytes);

	/* ATAG_CORE */
	*p++ = 5U;
	*p++ = ATAG_CORE;
	*p++ = 0U;          /* flags */
	*p++ = PAGE_SIZE;   /* pagesize = 4096 */
	*p++ = 0U;          /* rootdev */

	/* ATAG_CMDLINE */
	*p++ = 2U + cmd_words;
	*p++ = ATAG_CMDLINE;
	memcpy(p, cmdline, cmdline_len + 1U);
	p += cmd_words;

	/* ATAG_NONE */
	*p++ = 0U;
	*p++ = ATAG_NONE;

	return (size_t)((p - buf) * 4U);
}

static void cpu1_park_fn(void *info)
{
	raw_local_irq_disable();
	local_fiq_disable();

	/* __soft_restart lives in vmlinux (0xc000xxxx, mapped by idmap_pgd) */
	fn___soft_restart((void *)(STAGING_PA + CPU1_PEN_OFF));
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
	void __iomem *ramlog_va = NULL;
	struct file *img_file = NULL;
	loff_t img_size = 0;
	char *cmdline_buf = NULL;
	size_t cmdline_len = 0;
	u32 *atag_buf = NULL;
	size_t atag_bytes = 0;
	struct copy_desc *descs = NULL;
	unsigned int num_descs = 0;
	struct page_node *keep_head = NULL, *keep_tail = NULL;
	struct page_node *disc_head = NULL;
	unsigned long keep_count = 0, disc_count = 0;
	unsigned long pages_needed = 0;
	loff_t offset = 0;
	size_t tramp0_len = (size_t)(tc002_cpu0_tramp_end - tc002_cpu0_tramp_start);
	size_t pen1_len = (size_t)(tc002_cpu1_pen_end - tc002_cpu1_pen_start);
	u32 saved_staging0 = 0;
	int rc = 0;
	unsigned int online_cpus;

	pr_info("tc002_softboot: init (dry_run=%d wdt_sec=%d image=%s cmdline=%s)\n",
		dry_run, wdt_sec, image_path, cmdline_path);

	if (wdt_sec < 0 || wdt_sec > 300) {
		pr_err("tc002_softboot: invalid wdt_sec=%d (expected 0..300)\n", wdt_sec);
		return -EINVAL;
	}

	if (tramp0_len == 0 || tramp0_len > CPU1_PEN_OFF ||
	    pen1_len == 0 || pen1_len > (CPU1_FLAG_OFF - CPU1_PEN_OFF)) {
		pr_err("tc002_softboot: invalid trampoline sizes (%zu, %zu)\n",
		       tramp0_len, pen1_len);
		return -EINVAL;
	}

	rc = resolve_all_symbols();
	if (rc)
		return rc;

	staging_va = ioremap_nocache(STAGING_PA, STAGING_SIZE);
	if (!staging_va) {
		pr_err("tc002_softboot: ioremap_nocache(0x%lx) failed\n", STAGING_PA);
		return -ENOMEM;
	}

	/* Staging DDR R/W integrity test */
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
	pr_info("tc002_softboot: staging DDR 0x%08lx R/W test PASSED\n", STAGING_PA);

	riu_smp_va = ioremap_nocache(RIU_SMP_BASE_PA, RIU_SMP_SIZE);
	gic_va = ioremap_nocache(GIC_BASE_PA, GIC_SIZE);
	uhc0_va = ioremap_nocache(UHC0_BASE_PA, UHC0_SIZE);
	wdt_va = ioremap_nocache(WDT_BASE_PA, WDT_SIZE);
	ramlog_va = ioremap_nocache(RAMLOG_PA, RAMLOG_SIZE);
	if (!riu_smp_va || !gic_va || !uhc0_va || !wdt_va || !ramlog_va) {
		pr_err("tc002_softboot: ioremap RIU/GIC/UHC0/WDT/RAMLOG failed\n");
		rc = -ENOMEM;
		goto out_err;
	}

	cmdline_buf = kzalloc(MAX_CMDLINE_BYTES, GFP_KERNEL);
	atag_buf = kzalloc(2048, GFP_KERNEL);
	descs = kcalloc(MAX_DESCS, sizeof(*descs), GFP_KERNEL);
	if (!cmdline_buf || !atag_buf || !descs) {
		rc = -ENOMEM;
		goto out_err;
	}

	rc = read_cmdline_file(cmdline_path, cmdline_buf, MAX_CMDLINE_BYTES, &cmdline_len);
	if (rc)
		goto out_err;

	atag_bytes = build_atag_buffer(atag_buf, 2048, cmdline_buf, cmdline_len);
	if (atag_bytes == 0) {
		pr_err("tc002_softboot: build_atag_buffer failed\n");
		rc = -EINVAL;
		goto out_err;
	}
	pr_info("tc002_softboot: built ATAGs (%zu bytes, cmdline_len=%zu)\n",
		atag_bytes, cmdline_len);

	img_file = filp_open(image_path, O_RDONLY, 0);
	if (IS_ERR(img_file)) {
		rc = PTR_ERR(img_file);
		img_file = NULL;
		pr_err("tc002_softboot: open image %s failed: %d\n", image_path, rc);
		goto out_err;
	}

	img_size = i_size_read(file_inode(img_file));
	if (img_size < (loff_t)MIN_IMAGE_BYTES || img_size > (loff_t)MAX_IMAGE_BYTES) {
		pr_err("tc002_softboot: invalid image size %lld (expected %lu..%lu)\n",
		       (long long)img_size, MIN_IMAGE_BYTES, MAX_IMAGE_BYTES);
		rc = -EINVAL;
		goto out_err;
	}

	pages_needed = (unsigned long)((img_size + PAGE_SIZE - 1) >> PAGE_SHIFT);
	if (pages_needed + 2 > MAX_DESCS) {
		pr_err("tc002_softboot: too many pages (%lu > %u)\n", pages_needed, MAX_DESCS - 2);
		rc = -ENOMEM;
		goto out_err;
	}

	/* Collect order-0 pages strictly above 0x20800000 and below 0x23FE0000 */
	while (keep_count < pages_needed) {
		struct page *pg = alloc_page(GFP_KERNEL);
		struct page_node *node;
		u32 pa;

		if (!pg) {
			pr_err("tc002_softboot: alloc_page OOM at %lu/%lu (disc=%lu)\n",
			       keep_count, pages_needed, disc_count);
			rc = -ENOMEM;
			goto out_err;
		}
		pa = (u32)page_to_phys(pg);
		node = kmalloc(sizeof(*node), GFP_KERNEL);
		if (!node) {
			__free_page(pg);
			rc = -ENOMEM;
			goto out_err;
		}
		node->page = pg;
		node->pa = pa;
		node->next = NULL;

		if (pa >= SAFE_SRC_MIN_PA && (u64)pa + PAGE_SIZE <= SAFE_SRC_MAX_PA) {
			if (!keep_head)
				keep_head = keep_tail = node;
			else {
				keep_tail->next = node;
				keep_tail = node;
			}
			keep_count++;
		} else {
			node->next = disc_head;
			disc_head = node;
			disc_count++;
			if (disc_count > 16384) {
				pr_err("tc002_softboot: too many low pages discarded (%lu)\n",
				       disc_count);
				rc = -ENOMEM;
				goto out_err;
			}
		}
	}

	free_page_list(disc_head);
	disc_head = NULL;
	pr_info("tc002_softboot: allocated %lu collision-free pages (discarded %lu low pages)\n",
		keep_count, disc_count);

	/* Read kernel Image sequentially into safe high pages */
	{
		struct page_node *cur = keep_head;
		u32 dst_pa = (u32)KERNEL_LOAD_PA;
		int first_page = 1;

		while (offset < img_size && cur) {
			size_t chunk = (size_t)min_t(loff_t, PAGE_SIZE, img_size - offset);
			void *va = page_address(cur->page);
			int n;

			if (chunk < PAGE_SIZE)
				memset(va, 0, PAGE_SIZE);

			n = kernel_read(img_file, offset, va, (unsigned long)chunk);
			if (n != (int)chunk) {
				pr_err("tc002_softboot: kernel_read at %lld got %d (want %zu)\n",
				       (long long)offset, n, chunk);
				rc = n < 0 ? n : -EIO;
				goto out_err;
			}

			if (first_page) {
				u32 w0 = ((u32 *)va)[0];
				u32 w1 = ((u32 *)va)[1];
				if (w0 != 0xe28f9001U || w1 != 0xe12fff19U) {
					pr_err("tc002_softboot: unexpected ARM Image header %08x %08x\n",
					       w0, w1);
					rc = -EINVAL;
					goto out_err;
				}
				pr_info("tc002_softboot: verified ARM Thumb-2 Image entry header %08x %08x\n",
					w0, w1);
				first_page = 0;
			}

			descs[num_descs].src_pa = cur->pa;
			descs[num_descs].dst_pa = dst_pa;
			descs[num_descs].words = (u32)((chunk + 3U) >> 2);
			num_descs++;

			offset += chunk;
			dst_pa += (u32)PAGE_SIZE;
			cur = cur->next;
		}
	}

	filp_close(img_file, NULL);
	img_file = NULL;

	/* Final copy descriptor: ATAG buffer -> 0x20000100, then terminator */
	descs[num_descs].src_pa = (u32)(STAGING_PA + ATAG_OFF);
	descs[num_descs].dst_pa = (u32)ATAG_LOAD_PA;
	descs[num_descs].words = (u32)(atag_bytes >> 2);
	num_descs++;

	descs[num_descs].src_pa = 0;
	descs[num_descs].dst_pa = 0;
	descs[num_descs].words = 0;
	num_descs++;

	if (dry_run) {
		/* Write staging payloads and verify readback, then clean up completely */
		write_io_words((u8 __iomem *)staging_va + CPU0_TRAMP_OFF,
			       tc002_cpu0_tramp_start, tramp0_len);
		write_io_words((u8 __iomem *)staging_va + CPU1_PEN_OFF,
			       tc002_cpu1_pen_start, pen1_len);
		write_io_words((u8 __iomem *)staging_va + DESC_OFF,
			       descs, num_descs * sizeof(*descs));
		write_io_words((u8 __iomem *)staging_va + ATAG_OFF,
			       atag_buf, atag_bytes);
		writel(0U, (u8 __iomem *)staging_va + CPU1_FLAG_OFF);

		rc |= verify_io_words((u8 __iomem *)staging_va + CPU0_TRAMP_OFF,
				      tc002_cpu0_tramp_start, tramp0_len);
		rc |= verify_io_words((u8 __iomem *)staging_va + CPU1_PEN_OFF,
				      tc002_cpu1_pen_start, pen1_len);
		rc |= verify_io_words((u8 __iomem *)staging_va + DESC_OFF,
				      descs, num_descs * sizeof(*descs));
		rc |= verify_io_words((u8 __iomem *)staging_va + ATAG_OFF,
				      atag_buf, atag_bytes);

		if (rc == 0)
			pr_info("tc002_softboot: DRY_RUN_PASS image_bytes=%lld descs=%u atag_bytes=%zu\n",
				(long long)img_size, num_descs, atag_bytes);

		free_page_list(keep_head);
		kfree(descs);
		kfree(atag_buf);
		kfree(cmdline_buf);
		iounmap(ramlog_va);
		iounmap(wdt_va);
		iounmap(uhc0_va);
		iounmap(gic_va);
		iounmap(riu_smp_va);
		iounmap(staging_va);
		return rc;
	}

	/* Clear persistent ramlog header so stale logs never masquerade as current */
	writel(0U, (u8 __iomem *)ramlog_va + 0x00);
	writel(0U, (u8 __iomem *)ramlog_va + 0x04);
	writel(0U, (u8 __iomem *)ramlog_va + 0x08);
	dsb(sy);

	/* ---- LIVE SOFT-BOOT EXECUTION (NO RETURN) ---- */
	write_io_words((u8 __iomem *)staging_va + CPU0_TRAMP_OFF,
		       tc002_cpu0_tramp_start, tramp0_len);
	write_io_words((u8 __iomem *)staging_va + CPU1_PEN_OFF,
		       tc002_cpu1_pen_start, pen1_len);
	write_io_words((u8 __iomem *)staging_va + DESC_OFF,
		       descs, num_descs * sizeof(*descs));
	write_io_words((u8 __iomem *)staging_va + ATAG_OFF,
		       atag_buf, atag_bytes);
	writel(0U, (u8 __iomem *)staging_va + CPU1_FLAG_OFF);
	writel(1U, (u8 __iomem *)staging_va + STAGE_OFF);
	dsb(sy);

	/* Flush all caches so source pages in high DRAM are coherent with memory */
	fn_v7_flush_kern_cache_all();

	/* Clear secondary magic before parking CPU1 */
	writew(0U, (u8 __iomem *)riu_smp_va + SECOND_MAGIC_OFF);
	dsb(sy);

	/* Pin execution to CPU0 */
	set_cpus_allowed_ptr(current, cpumask_of(0));

	pr_info("tc002_softboot: preparing restart & shutting down devices\n");
	fn_kernel_restart_prepare(NULL);
	fn_device_shutdown();
	halt_uhc0(uhc0_va);
	writel(2U, (u8 __iomem *)staging_va + STAGE_OFF);
	dsb(sy);

	online_cpus = num_online_cpus();
	if (online_cpus > 1 && cpu_online(1)) {
		unsigned long timeout_loops = 200000; /* ~2s */
		int parked = 0;

		pr_info("tc002_softboot: parking CPU1 at 0x%08lx\n",
			STAGING_PA + CPU1_PEN_OFF);
		rc = smp_call_function_single(1, cpu1_park_fn, NULL, 0);
		if (rc)
			pr_warn("tc002_softboot: smp_call_function_single(1) returned %d\n", rc);

		while (timeout_loops--) {
			if (readl((u8 __iomem *)staging_va + CPU1_FLAG_OFF) == CPU1_PARKED_MAGIC) {
				parked = 1;
				break;
			}
			udelay(10);
		}
		if (!parked)
			pr_warn("tc002_softboot: CPU1 park handshake timed out!\n");
		else
			pr_info("tc002_softboot: CPU1 parked cleanly\n");
	}
	writel(3U, (u8 __iomem *)staging_va + STAGE_OFF);
	dsb(sy);

	raw_local_irq_disable();
	local_fiq_disable();

	fn_syscore_shutdown();
	quiesce_gic(gic_va);
	if (wdt_sec > 0) {
		u32 ticks = (u32)wdt_sec * WDT_CLK_HZ;
		writew(1U, (u8 __iomem *)wdt_va + WDT_CLR_OFF);
		writew((u16)(ticks >> 16), (u8 __iomem *)wdt_va + WDT_MAX_PRD_H_OFF);
		writew((u16)(ticks & 0xFFFFU), (u8 __iomem *)wdt_va + WDT_MAX_PRD_L_OFF);
	}
	writel(4U, (u8 __iomem *)staging_va + STAGE_OFF);
	dsb(sy);

	/* Never returns: disables MMU/caches and branches to 0x23FE0000 in ARM mode */
	fn__soft_restart(STAGING_PA + CPU0_TRAMP_OFF, true);

	return 0;

out_err:
	if (img_file)
		filp_close(img_file, NULL);
	free_page_list(disc_head);
	free_page_list(keep_head);
	kfree(descs);
	kfree(atag_buf);
	kfree(cmdline_buf);
	if (ramlog_va)
		iounmap(ramlog_va);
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
MODULE_AUTHOR("TC002 Phase 4");
MODULE_DESCRIPTION("Non-destructive ARMv7 soft-reboot module for SigmaStar SSD210");
