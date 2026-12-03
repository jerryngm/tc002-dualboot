#!/bin/bash
set -euo pipefail

KDIR="${1:-/kernel}"
PATCH_DIR="$(cd "$(dirname "$0")" && pwd)"

echo "==> Resetting patched kernel files to clean git state (preserving .config)"
git -C "${KDIR}" checkout -- arch/arm/Makefile arch/arm/mach-sstar/pioneer3/soc.c kernel/printk/printk.c drivers/sstar/sdmmc/ms_sdmmc_lnx.c drivers/sstar/flash_isp/src/drvSPINOR.c drivers/sstar/flash_isp/src/mtd_serflash.c drivers/sstar/Kconfig drivers/sstar/Makefile include/linux/netdevice.h drivers/input/keyboard/gpio_keys_polled.c drivers/misc/Kconfig drivers/misc/Makefile scripts/ms_bin_option_update_int.py

echo "==> 1. Patching arch/arm/Makefile for GCC 12 ARMv7 Thumb-2"
python3 - "${KDIR}/arch/arm/Makefile" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read()
target = "arch-$(CONFIG_CPU_32v7)\t\t=-D__LINUX_ARM_ARCH__=7 $(call cc-option,-march=armv7-a,-march=armv5t -Wa$(comma)-march=armv7-a)"
assert target in s, "target line not found in arch/arm/Makefile"
s = s.replace(target, "arch-$(CONFIG_CPU_32v7)\t\t=-D__LINUX_ARM_ARCH__=7 -march=armv7-a", 1)
open(p, "w").write(s)
PY

echo "==> 2. Patching drivers/sstar/sdmmc/ms_sdmmc_lnx.c for sigmastar_mmc_rescan_card"
python3 - "${KDIR}/drivers/sstar/sdmmc/ms_sdmmc_lnx.c" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read()

anchor_global = "//struct ms_sdmmc_host *p_sdmmc_host;"
assert anchor_global in s, "global anchor not found"
s = s.replace(anchor_global, "static struct ms_sdmmc_host *gp_sdmmc_host = NULL;", 1)

anchor_probe = "    platform_set_drvdata(p_dev, p_sdmmc_host);"
assert anchor_probe in s, "probe anchor not found"
s = s.replace(anchor_probe, "    platform_set_drvdata(p_dev, p_sdmmc_host);\n    gp_sdmmc_host = p_sdmmc_host;", 1)

rescan_fn = """
void sigmastar_mmc_rescan_card(unsigned int slot, unsigned int insert)
{
    struct ms_sdmmc_slot *p_sdmmc_slot;
    struct mmc_host *mmc;
    IpOrder eIP;

    if (!gp_sdmmc_host || slot >= gu8_SlotNums || slot >= 3)
        return;

    p_sdmmc_slot = gp_sdmmc_host->sdmmc_slot[slot];
    if (!p_sdmmc_slot || !p_sdmmc_slot->mmc)
        return;

    mmc = p_sdmmc_slot->mmc;
    eIP = ge_IPOrderSlot[slot];

    if (insert) {
        gb_FakeCDZSlot[slot] = TRUE;
        if (!mmc->card) {
            Hal_SDMMC_StopProcessCtrl(eIP, FALSE);
            mmc_detect_change(mmc, msecs_to_jiffies(30));
        }
    } else {
        gb_FakeCDZSlot[slot] = FALSE;
        if (mmc->card)
            mmc_card_set_removed(mmc->card);
        Hal_SDMMC_StopProcessCtrl(eIP, TRUE);
        mmc_detect_change(mmc, msecs_to_jiffies(1));
    }
}
EXPORT_SYMBOL(sigmastar_mmc_rescan_card);

static int ms_sdmmc_probe(struct platform_device *p_dev)"""

anchor_fn = "static int ms_sdmmc_probe(struct platform_device *p_dev)"
assert anchor_fn in s, "probe fn anchor not found"
s = s.replace(anchor_fn, rescan_fn, 1)
open(p, "w").write(s)
PY

echo "==> 3. Installing zkswe_net_pm.c & zkswe_oflash.c and wiring Kconfig/Makefile"
cp -f "${PATCH_DIR}/zkswe_net_pm.c" "${KDIR}/drivers/sstar/zkswe_net_pm.c"
cp -f "${PATCH_DIR}/zkswe_oflash.c" "${KDIR}/drivers/sstar/zkswe_oflash.c"

python3 - "${KDIR}/drivers/sstar/Kconfig" "${KDIR}/drivers/sstar/Makefile" <<'PY'
import sys
kc_path, mk_path = sys.argv[1], sys.argv[2]

kc = open(kc_path).read()
entry = """
config ZKSWE_NET_PM
\tbool "ZKSWE netRF Wi-Fi/BT power manager"
\tdepends on OF && GPIOLIB
\tdefault n

config ZKSWE_OFLASH
\tbool "ZKSWE /dev/oflash OTP and device ID driver"
\tdepends on MS_FLASH_ISP
\tdefault n
"""
assert "endif" in kc
idx = kc.rfind("endif")
kc = kc[:idx] + entry + "\n" + kc[idx:]
open(kc_path, "w").write(kc)

mk = open(mk_path).read()
mk += "\nobj-$(CONFIG_ZKSWE_NET_PM) += zkswe_net_pm.o\nobj-$(CONFIG_ZKSWE_OFLASH) += zkswe_oflash.o\n"
open(mk_path, "w").write(mk)
PY

echo "==> 4. Patching arch/arm/mach-sstar/pioneer3/soc.c for 0x23FE2000 ramlog mapping"
python3 - "${KDIR}/arch/arm/mach-sstar/pioneer3/soc.c" <<'PY'
import sys
p = sys.argv[1]
raw = open(p, "rb").read()
nl = "\r\n" if b"\r\n" in raw else "\n"
s = raw.decode("utf-8").replace("\r\n", "\n")

anchor_io = "{IMI_VIRT,  __phys_to_pfn(IMI_PHYS),    IMI_SIZE,       MT_DEVICE},"
assert anchor_io in s, "IMI_VIRT anchor not found in soc.c"
s = s.replace(
    anchor_io,
    anchor_io + "\n        {0xF9800000UL, __phys_to_pfn(0x23FE0000UL), 0x10000UL, MT_DEVICE},",
    1,
)

anchor_map = "static void __init mstar_map_io(void)\n{\n    iotable_init(mstar_io_desc, ARRAY_SIZE(mstar_io_desc));\n}"
assert anchor_map in s, "mstar_map_io anchor not found in soc.c"
s = s.replace(
    anchor_map,
    "#include <linux/bug.h>\n"
    "#include <linux/skbuff.h>\n"
    "#include <linux/netdevice.h>\n"
    "#include <linux/blkdev.h>\n\n"
    "static void __init tc002_stock_abi_guards(void)\n"
    "{\n"
    "    BUILD_BUG_ON(sizeof(struct sk_buff) != 168);\n"
    "    BUILD_BUG_ON(offsetof(struct net_device, proto_down) != 1244);\n"
    "    BUILD_BUG_ON(ALIGN(sizeof(struct net_device), 32) > 1280);\n"
    "    BUILD_BUG_ON(offsetof(struct request_queue, queuedata) != 0x2e8);\n"
    "    BUILD_BUG_ON(sizeof(sector_t) != 4);\n"
    "}\n\n"
    "extern void __init tc002_ramlog_init(void __iomem *base);\n\n"
    "static void __init mstar_map_io(void)\n"
    "{\n"
    "    tc002_stock_abi_guards();\n"
    "    iotable_init(mstar_io_desc, ARRAY_SIZE(mstar_io_desc));\n"
    "    __raw_writel(7U, (void __iomem *)(0xF9800000UL + 0x1F04UL));\n"
    "    wmb();\n"
    "    tc002_ramlog_init((void __iomem *)(0xF9800000UL + 0x2000UL));\n"
    "}",
    1,
)

if nl == "\r\n":
    s = s.replace("\n", "\r\n")
open(p, "wb").write(s.encode("utf-8"))
PY

echo "==> 5. Patching kernel/printk/printk.c for persistent 0x23FE2000 ring buffer"
python3 - "${KDIR}/kernel/printk/printk.c" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read()

anchor_inc = "#include <asm/sections.h>"
assert anchor_inc in s, "include anchor not found in printk.c"
ramlog_impl = """#include <asm/sections.h>
#include <linux/io.h>
#include <asm/div64.h>

#define TC002_RAMLOG_MAGIC     0x52414D4CU
#define TC002_RAMLOG_HDR_SIZE  16U
#define TC002_RAMLOG_DATA_SIZE (57344U - TC002_RAMLOG_HDR_SIZE)

static void __iomem *tc002_ramlog_base;
static u32 tc002_ramlog_bytes;
static u32 tc002_ramlog_seq;

void __init tc002_ramlog_init(void __iomem *base)
{
	__raw_writel(TC002_RAMLOG_MAGIC, (u8 __iomem *)base + 0x00);
	__raw_writel(0U, (u8 __iomem *)base + 0x04);
	__raw_writel(0U, (u8 __iomem *)base + 0x08);
	__raw_writel(TC002_RAMLOG_DATA_SIZE, (u8 __iomem *)base + 0x0C);
	tc002_ramlog_bytes = 0U;
	tc002_ramlog_seq = 0U;
	wmb();
	tc002_ramlog_base = base;
}

static void tc002_ramlog_putc(u8 c)
{
	u32 idx = tc002_ramlog_bytes % TC002_RAMLOG_DATA_SIZE;
	__raw_writeb(c, (u8 __iomem *)tc002_ramlog_base + TC002_RAMLOG_HDR_SIZE + idx);
	tc002_ramlog_bytes++;
}

static void tc002_ramlog_write(u64 ts_nsec, const char *text, u16 text_len)
{
	char hdr[24];
	u64 sec;
	u32 nsec_rem;
	int hlen, i;

	if (!tc002_ramlog_base || !text || !text_len)
		return;
	sec = ts_nsec;
	nsec_rem = do_div(sec, 1000000000U);

	hlen = scnprintf(hdr, sizeof(hdr), "[%5llu.%06u] ",
			 (unsigned long long)sec, nsec_rem / 1000U);
	for (i = 0; i < hlen; i++)
		tc002_ramlog_putc((u8)hdr[i]);
	for (i = 0; i < (int)text_len; i++)
		tc002_ramlog_putc((u8)text[i]);
	if (text[text_len - 1] != '\\n')
		tc002_ramlog_putc('\\n');

	tc002_ramlog_seq++;
	wmb();
	__raw_writel(tc002_ramlog_bytes, (u8 __iomem *)tc002_ramlog_base + 0x04);
	__raw_writel(tc002_ramlog_seq, (u8 __iomem *)tc002_ramlog_base + 0x08);
	wmb();
}
"""
s = s.replace(anchor_inc, ramlog_impl, 1)

anchor_store = "\t/* insert message */\n\tlog_next_idx += msg->len;\n\tlog_next_seq++;\n\n\treturn msg->text_len;"
assert anchor_store in s, "log_store anchor not found in printk.c"
s = s.replace(
    anchor_store,
    "\t/* insert message */\n\tlog_next_idx += msg->len;\n\tlog_next_seq++;\n\n\ttc002_ramlog_write(msg->ts_nsec, text, text_len);\n\n\treturn msg->text_len;",
    1,
)
open(p, "w").write(s)
PY

echo "==> 6. Patching drivers/sstar/flash_isp/src/drvSPINOR.c for OTP & Unique ID"
python3 - "${KDIR}/drivers/sstar/flash_isp/src/drvSPINOR.c" <<'PY'
import sys
p = sys.argv[1]
raw = open(p, "rb").read()
nl = "\r\n" if b"\r\n" in raw else "\n"
s = raw.decode("utf-8", errors="surrogateescape").replace("\r\n", "\n")

inc_anchor = "#include <linux/delay.h>"
assert inc_anchor in s, "delay.h anchor not found in drvSPINOR.c"
s = s.replace(inc_anchor, inc_anchor + "\n#include <linux/export.h>\n#include <linux/errno.h>", 1)

helpers = """
extern void mtd_serflash_spi_lock(void);
extern void mtd_serflash_spi_unlock(void);

int DRV_SPINOR_ReadOTP(u8 page, u8 offset, u8 *buf, u32 len)
{
    u8 cmd[5];
    u8 status;

    if (!buf || !len)
        return -EINVAL;

    cmd[0] = 0x48;
    cmd[1] = 0x00;
    cmd[2] = (page << 4) & 0x30;
    cmd[3] = offset;
    cmd[4] = 0x00;

    mtd_serflash_spi_lock();
    DRV_QSPI_pull_cs(0);
    status = _DRV_SPINOR_simple_transmission(cmd, 5);
    if (status == ERR_SPINOR_SUCCESS)
        status = DRV_SPINOR_receive_data(buf, len);
    DRV_QSPI_pull_cs(1);
    mtd_serflash_spi_unlock();

    return (status == ERR_SPINOR_SUCCESS) ? 0 : -EIO;
}
EXPORT_SYMBOL(DRV_SPINOR_ReadOTP);

int DRV_SPINOR_ReadUniqueID(u32 jedec_id, u8 *buf, u8 *len_out)
{
    u8 cmd[5] = { 0x4B, 0x00, 0x00, 0x00, 0x00 };
    u8 raw_len;
    u8 status;
    int i;

    if (!buf || !len_out)
        return -EINVAL;

    if (jedec_id == 0x00852019U || jedec_id == 0x00852017U ||
        (jedec_id >= 0x005e4017U && jedec_id <= 0x005e4019U)) {
        *len_out = 19;
        memset(buf, 0xff, 16);
        buf[16] = (u8)(jedec_id & 0xffU);
        buf[17] = (u8)((jedec_id >> 8) & 0xffU);
        buf[18] = (u8)((jedec_id >> 16) & 0xffU);
        raw_len = 16;
    } else if (jedec_id == 0x00ef4018U) {
        *len_out = 8;
        raw_len = 8;
    } else {
        *len_out = 19;
        memset(buf, 0xff, 16);
        buf[16] = (u8)(jedec_id & 0xffU);
        buf[17] = (u8)((jedec_id >> 8) & 0xffU);
        buf[18] = (u8)((jedec_id >> 16) & 0xffU);
        raw_len = 8;
    }

    mtd_serflash_spi_lock();
    DRV_QSPI_pull_cs(0);
    status = _DRV_SPINOR_simple_transmission(cmd, 5);
    if (status == ERR_SPINOR_SUCCESS)
        status = DRV_SPINOR_receive_data(buf, raw_len);
    DRV_QSPI_pull_cs(1);
    mtd_serflash_spi_unlock();

    if (status != ERR_SPINOR_SUCCESS)
        return -EIO;

    for (i = 0; i < raw_len / 2; i++) {
        u8 tmp = buf[i];
        buf[i] = buf[raw_len - 1 - i];
        buf[raw_len - 1 - i] = tmp;
    }
    return 0;
}
EXPORT_SYMBOL(DRV_SPINOR_ReadUniqueID);
EXPORT_SYMBOL(DRV_SPINOR_read_id);
"""
s = s.rstrip() + "\n" + helpers
if nl == "\r\n":
    s = s.replace("\n", "\r\n")
open(p, "wb").write(s.encode("utf-8", errors="surrogateescape"))
PY

echo "==> 7. Patching include/linux/netdevice.h to preserve stock net_device layout with CONFIG_IPV6"
python3 - "${KDIR}/include/linux/netdevice.h" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read()

ndisc_blk = "#if IS_ENABLED(CONFIG_IPV6)\n\tconst struct ndisc_ops *ndisc_ops;\n#endif\n"
end_anchor = "\tbool\t\t\tproto_down;\n};"
moved_tail = "\tbool\t\t\tproto_down;\n" + ndisc_blk + "};"

if moved_tail in s:
    sys.exit(0)

assert ndisc_blk in s, "ndisc_ops block not found in netdevice.h"
s = s.replace(ndisc_blk, "", 1)

assert end_anchor in s, "proto_down tail anchor not found in netdevice.h"
s = s.replace(end_anchor, moved_tail, 1)
open(p, "w").write(s)
PY

echo "==> 8. Patching drivers/input/keyboard/gpio_keys_polled.c for gpio-key,level"
python3 - "${KDIR}/drivers/input/keyboard/gpio_keys_polled.c" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read()

if '"gpio-key,level"' in s:
    sys.exit(0)

state_anchor = """\tif (bdata->can_sleep)
\t\tstate = !!gpiod_get_value_cansleep(button->gpiod);
\telse
\t\tstate = !!gpiod_get_value(button->gpiod);"""
assert state_anchor in s, "check_state anchor not found in gpio_keys_polled.c"
s = s.replace(
    state_anchor,
    state_anchor + "\n\n\tif (button->active_low)\n\t\tstate = !state;",
    1,
)

dt_anchor = """\t\tif (fwnode_property_read_u32(child, "linux,input-value",
\t\t\t\t\t     (u32 *)&button->value))
\t\t\tbutton->value = 1;"""
assert dt_anchor in s, "linux,input-value anchor not found in gpio_keys_polled.c"
s = s.replace(
    dt_anchor,
    dt_anchor + """

\t\t{
\t\t\tu32 level;
\t\t\tif (!fwnode_property_read_u32(child, "gpio-key,level", &level))
\t\t\t\tbutton->active_low = (level == 0);
\t\t}""",
    1,
)
open(p, "w").write(s)
PY

echo "==> 9. Installing zkswe_ssd_knob.c into drivers/misc"
cp -f "${PATCH_DIR}/zkswe_ssd_knob.c" "${KDIR}/drivers/misc/zkswe_ssd_knob.c"

echo "==> 10. Installing zkswe_otg_stub.c into drivers/misc"
cp -f "${PATCH_DIR}/zkswe_otg_stub.c" "${KDIR}/drivers/misc/zkswe_otg_stub.c"

python3 - "${KDIR}/drivers/misc/Kconfig" "${KDIR}/drivers/misc/Makefile" <<'PY'
import sys
kc_path, mk_path = sys.argv[1], sys.argv[2]

kc = open(kc_path).read()
if "config ZKSWE_SSD_KNOB" not in kc or "config ZKSWE_OTG_STUB" not in kc:
    entry = ""
    if "config ZKSWE_SSD_KNOB" not in kc:
        entry += """
config ZKSWE_SSD_KNOB
\tbool "ZKSWE SSD rotary knob input driver (knob_key)"
\tdepends on OF && GPIOLIB && INPUT
\tdefault n
"""
    if "config ZKSWE_OTG_STUB" not in kc:
        entry += """
config ZKSWE_OTG_STUB
\tbool "ZKSWE SStar USB OTG role sysfs stub (otg_role)"
\tdepends on OF
\tdefault n
"""
    idx = kc.rfind("endmenu")
    assert idx >= 0, "endmenu not found in drivers/misc/Kconfig"
    kc = kc[:idx] + entry + "\n" + kc[idx:]
    open(kc_path, "w").write(kc)

mk = open(mk_path).read()
added = False
if "CONFIG_ZKSWE_SSD_KNOB" not in mk:
    mk += "\nobj-$(CONFIG_ZKSWE_SSD_KNOB) += zkswe_ssd_knob.o\n"
    added = True
if "CONFIG_ZKSWE_OTG_STUB" not in mk:
    mk += "obj-$(CONFIG_ZKSWE_OTG_STUB) += zkswe_otg_stub.o\n"
    added = True
if added:
    open(mk_path, "w").write(mk)
PY

echo "==> 11. Patching drivers/sstar/flash_isp/src/mtd_serflash.c (64 KiB erasesize + SPI lock export)"
python3 - "${KDIR}/drivers/sstar/flash_isp/src/mtd_serflash.c" <<'PY'
import sys
p = sys.argv[1]
raw = open(p, "rb").read()
nl = "\r\n" if b"\r\n" in raw else "\n"
s = raw.decode("utf-8", errors="surrogateescape").replace("\r\n", "\n")

new_line = "pst_flash_info->u32_eraseSize = g_pst_spinor_info->u32_BlkBytesCnt;"
old_line = "pst_flash_info->u32_eraseSize = g_pst_spinor_info->u16_SectorByteCnt;"
if new_line not in s:
    assert old_line in s, "u32_eraseSize anchor not found in mtd_serflash.c"
    s = s.replace(old_line, new_line, 1)

if "mtd_serflash_spi_lock" not in s:
    lock_anchor = """static inline struct serflash *mtd_to_serflash(struct mtd_info *mtd)
{
    return container_of(mtd, struct serflash, mtd);
}"""
    assert lock_anchor in s, "mtd_to_serflash anchor not found in mtd_serflash.c"
    lock_helpers = lock_anchor + """

static struct mutex *g_serflash_spi_lock;

void mtd_serflash_spi_lock(void)
{
    if (g_serflash_spi_lock)
        mutex_lock(g_serflash_spi_lock);
}
EXPORT_SYMBOL(mtd_serflash_spi_lock);

void mtd_serflash_spi_unlock(void)
{
    if (g_serflash_spi_lock)
        mutex_unlock(g_serflash_spi_lock);
}
EXPORT_SYMBOL(mtd_serflash_spi_unlock);"""
    s = s.replace(lock_anchor, lock_helpers, 1)

    init_anchor = "    mutex_init(&flash->lock);"
    assert init_anchor in s, "mutex_init anchor not found in mtd_serflash.c"
    s = s.replace(init_anchor, init_anchor + "\n    g_serflash_spi_lock = &flash->lock;", 1)

    rm_anchor = "static int serflash_remove(struct platform_device *pdev)\n{\n    struct mtd_info *mtd;\n    struct serflash\t*flash;"
    assert rm_anchor in s, "serflash_remove anchor not found in mtd_serflash.c"
    s = s.replace(rm_anchor, rm_anchor + "\n    g_serflash_spi_lock = NULL;", 1)

if nl == "\r\n":
    s = s.replace("\n", "\r\n")
open(p, "wb").write(s.encode("utf-8", errors="surrogateescape"))
PY

echo "==> 12. Patching scripts/ms_bin_option_update_int.py for Python 3 compatibility"
python3 - "${KDIR}/scripts/ms_bin_option_update_int.py" <<'PY'
import sys
p = sys.argv[1]
s = """#!/usr/bin/env python3
import mmap, os, struct, sys

if __name__ == '__main__':
    name = sys.argv[2].encode('ascii')
    value = int(sys.argv[3], 16) if sys.argv[3].upper().startswith('0X') else int(sys.argv[3])
    fd = os.open(sys.argv[1], os.O_RDWR)
    fmap = mmap.mmap(fd, 0)
    offset = fmap.find(name)
    if offset >= 0:
        fmap.seek(offset + 8, os.SEEK_SET)
        fmap.write(struct.pack('<I', value & 0xFFFFFFFF))
    fmap.close()
    os.close(fd)
"""
open(p, "w").write(s)
PY

echo "==> Kernel patches applied cleanly."
