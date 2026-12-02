#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <inttypes.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <unistd.h>

static void *map_ro(int fd, uint32_t phys_addr, size_t len) {
    uint32_t page_mask = 0xfffu;
    uint32_t page_base = phys_addr & ~page_mask;
    uint32_t page_off = phys_addr & page_mask;
    void *p = mmap(NULL, len + page_off, PROT_READ, MAP_SHARED, fd, (off_t)page_base);
    if (p == MAP_FAILED) {
        fprintf(stderr, "mmap(0x%08" PRIx32 ", %zu) failed: %s\n",
                phys_addr, len, strerror(errno));
        return NULL;
    }
    return (uint8_t *)p + page_off;
}

static void print_ascii_field(const char *label, const uint8_t *buf, size_t len) {
    printf("  %s: \"", label);
    for (size_t i = 0; i < len && buf[i] != 0; i++) {
        uint8_t c = buf[i];
        putchar((c >= 0x20 && c < 0x7f) ? c : '.');
    }
    printf("\"\n");
}

static void dump_hex_block(const char *title, volatile const uint8_t *base,
                           uint32_t phys_base, size_t len) {
    printf("=== %s (0x%08" PRIx32 ", %zu bytes) ===\n", title, phys_base, len);
    for (size_t off = 0; off < len; off += 16) {
        printf("0x%08" PRIx32 ":", phys_base + (uint32_t)off);
        for (size_t i = 0; i < 16 && off + i < len; i++) {
            uint8_t v = base[off + i];
            printf(" %02x", v);
        }
        printf("\n");
    }
}

static int cmd_uboot(int fd) {
    const uint32_t ubase = 0x23e00000u;
    const size_t ulen = 0x100000u;
    volatile const uint8_t *u = (volatile const uint8_t *)map_ro(fd, ubase, ulen);
    if (!u) {
        return 1;
    }

    uint32_t w0 = *(volatile const uint32_t *)(u + 0x00);
    uint32_t w3c = *(volatile const uint32_t *)(u + 0x3c);
    uint32_t w40 = *(volatile const uint32_t *)(u + 0x40);
    printf("header[0x00]=0x%08" PRIx32 " header[0x3c]=0x%08" PRIx32
           " header[0x40]=0x%08" PRIx32 "\n", w0, w3c, w40);

    if (w0 != 0xea0000beu || w3c != 0xdeadbeefu) {
        fprintf(stderr, "U-Boot magic mismatch at 0x%08" PRIx32 "\n", ubase);
        munmap((void *)u, ulen);
        return 2;
    }

    int32_t usb_max_devs = *(volatile const int32_t *)(u + (0x23e7fca0u - ubase));
    int32_t target_ext_hub_port = *(volatile const int32_t *)(u + (0x23e7fca4u - ubase));
    int32_t usb_curr_port = *(volatile const int32_t *)(u + (0x23e81f88u - ubase));
    int32_t dev_index = *(volatile const int32_t *)(u + (0x23e81f8cu - ubase));
    int32_t usb_asynch_allowed = *(volatile const int32_t *)(u + (0x23e97fc0u - ubase));
    uint8_t usb_started = *(volatile const uint8_t *)(u + (0x23e97fc4u - ubase));
    int32_t usb_hub_index = *(volatile const int32_t *)(u + (0x23e97fc8u - ubase));
    uint32_t g_miu0_bus_base = *(volatile const uint32_t *)(u + (0x23e9c380u - ubase));
    uint32_t g_usb_port_status = *(volatile const uint32_t *)(u + (0x23e9c38cu - ubase));
    uint32_t g_miu1_bus_base = *(volatile const uint32_t *)(u + (0x23e9c390u - ubase));

    printf("usb_max_devs        = %" PRId32 " (0x%08" PRIx32 ")\n",
           usb_max_devs, (uint32_t)usb_max_devs);
    printf("target_ext_hub_port = %" PRId32 " (0x%08" PRIx32 ")\n",
           target_ext_hub_port, (uint32_t)target_ext_hub_port);
    printf("usb_curr_port       = %" PRId32 " (0x%08" PRIx32 ")\n",
           usb_curr_port, (uint32_t)usb_curr_port);
    printf("dev_index           = %" PRId32 " (0x%08" PRIx32 ")\n",
           dev_index, (uint32_t)dev_index);
    printf("usb_asynch_allowed  = %" PRId32 "\n", usb_asynch_allowed);
    printf("usb_started         = %u\n", (unsigned)usb_started);
    printf("usb_hub_index       = %" PRId32 "\n", usb_hub_index);
    printf("g_miu0_bus_base     = 0x%08" PRIx32 "\n", g_miu0_bus_base);
    printf("g_usb_port_status   = 0x%08" PRIx32 "\n", g_usb_port_status);
    printf("g_miu1_bus_base     = 0x%08" PRIx32 "\n", g_miu1_bus_base);

    printf("port[0] (0x23e808b8, 21 words):\n");
    volatile const uint32_t *port0 =
        (volatile const uint32_t *)(u + (0x23e808b8u - ubase));
    for (int i = 0; i < 21; i++) {
        printf("  word[%02d] (+0x%02x) = 0x%08" PRIx32 "\n", i, i * 4, port0[i]);
    }

    printf("g_ehci_struct (0x23e9bbd8, 16 words):\n");
    volatile const uint32_t *ehci =
        (volatile const uint32_t *)(u + (0x23e9bbd8u - ubase));
    for (int i = 0; i < 16; i++) {
        printf("  word[%02d] (+0x%02x) = 0x%08" PRIx32 "\n", i, i * 4, ehci[i]);
    }

    for (int i = 0; i < 3; i++) {
        uint32_t va = 0x23e81fc0u + (uint32_t)i * 2816u;
        volatile const uint8_t *d = u + (va - ubase);
        int32_t devnum = *(volatile const int32_t *)(d + 0x00);
        int32_t speed = *(volatile const int32_t *)(d + 0x04);
        uint8_t mf[32], prod[32], serial[32], desc_slice[40];
        for (size_t k = 0; k < 32; k++) {
            mf[k] = d[0x08 + k];
            prod[k] = d[0x28 + k];
            serial[k] = d[0x48 + k];
        }
        uint32_t status = *(volatile const uint32_t *)(d + 0x108);
        uint32_t parent = *(volatile const uint32_t *)(d + 0x970);
        for (size_t k = 0; k < sizeof(desc_slice); k++) {
            desc_slice[k] = d[0x0fc + k];
        }
        printf("usb_dev[%d] (0x%08" PRIx32 "): devnum=%" PRId32 " speed=%" PRId32
               " status=0x%08" PRIx32 " parent=0x%08" PRIx32 "\n",
               i, va, devnum, speed, status, parent);
        print_ascii_field("mf", mf, 32);
        print_ascii_field("prod", prod, 32);
        print_ascii_field("serial", serial, 32);
        printf("  +0x0fc..+0x123:");
        for (size_t k = 0; k < sizeof(desc_slice); k++) {
            printf(" %02x", desc_slice[k]);
        }
        printf("\n");
    }

    printf("=== U-Boot Patch Words ===\n");
    printf("  0x23e226b4 (USBC0+0x2c)   = 0x%08" PRIx32 "\n",
           *(volatile const uint32_t *)(u + (0x23e226b4u - ubase)));
    printf("  0x23e0a838 (usb_init cmp) = 0x%08" PRIx32 "\n",
           *(volatile const uint32_t *)(u + (0x23e0a838u - ubase)));
    printf("  0x23e22b14 (host_init r5) = 0x%08" PRIx32 "\n",
           *(volatile const uint32_t *)(u + (0x23e22b14u - ubase)));
    printf("  0x23e0a848 (usb_stop bl)  = 0x%08" PRIx32 "\n",
           *(volatile const uint32_t *)(u + (0x23e0a848u - ubase)));
    printf("  0x23e21688 (QH Mult bfc)  = 0x%08" PRIx32 "\n",
           *(volatile const uint32_t *)(u + (0x23e21688u - ubase)));
    printf("  0x23e2168c (QH Mult strb) = 0x%08" PRIx32 "\n",
           *(volatile const uint32_t *)(u + (0x23e2168cu - ubase)));
    printf("  0x23e22a70 (USBC+0x40 |=) = 0x%08" PRIx32 "\n",
           *(volatile const uint32_t *)(u + (0x23e22a70u - ubase)));
    printf("  0x23e22a78 (USBC+0x15 ld) = 0x%08" PRIx32 "\n",
           *(volatile const uint32_t *)(u + (0x23e22a78u - ubase)));
    printf("  0x23e22a7c (USBC+0x15 &=) = 0x%08" PRIx32 "\n",
           *(volatile const uint32_t *)(u + (0x23e22a7cu - ubase)));
    printf("  0x23e22a80 (USBC+0x15 st) = 0x%08" PRIx32 "\n",
           *(volatile const uint32_t *)(u + (0x23e22a80u - ubase)));
    printf("  0x23e22a84 (USBC branch)  = 0x%08" PRIx32 "\n",
           *(volatile const uint32_t *)(u + (0x23e22a84u - ubase)));
    printf("  0x23e22b28 (skip 0xe34)   = 0x%08" PRIx32 "\n",
           *(volatile const uint32_t *)(u + (0x23e22b28u - ubase)));

    dump_hex_block("QH0", u + (0x23e9c000u - ubase), 0x23e9c000u, 48);
    dump_hex_block("QH1", u + (0x23e9c200u - ubase), 0x23e9c200u, 48);
    dump_hex_block("qTD[0..3]", u + (0x23e9bd80u - ubase), 0x23e9bd80u, 128);
    dump_hex_block("setup_buf", u + (0x23e9c080u - ubase), 0x23e9c080u, 32);

    munmap((void *)u, ulen);
    return 0;
}

static void print_key_usb_regs(volatile const uint8_t *usbc,
                               volatile const uint8_t *uhc,
                               volatile const uint8_t *clk_page) {
    printf("=== Key USB Registers ===\n");
    printf("USBC0+0x00=0x%02x USBC0+0x04=0x%02x USBC0+0x05=0x%02x\n",
           usbc[0x00], usbc[0x04], usbc[0x05]);
    printf("USBC0+0x14=0x%02x USBC0+0x15=0x%02x (USBC0+0x15 & 0xe1 = 0x%02x) USBC0+0x1d=0x%02x\n",
           usbc[0x14], usbc[0x15], usbc[0x15] & 0xe1u, usbc[0x1d]);
    printf("USBC0+0x20=0x%02x USBC0+0x21=0x%02x USBC0+0x25=0x%02x\n",
           usbc[0x20], usbc[0x21], usbc[0x25]);
    printf("USBC0+0x28..0x31:");
    for (int o = 0x28; o <= 0x31; o++) {
        printf(" %02x", usbc[o]);
    }
    printf("\n");
    printf("USBC0+0x40=0x%02x\n", usbc[0x40]);

    uint16_t usbcmd = (uint16_t)uhc[0x20] | ((uint16_t)uhc[0x21] << 8);
    uint16_t usbsts = (uint16_t)uhc[0x28] | ((uint16_t)uhc[0x29] << 8);
    uint16_t portsc = (uint16_t)uhc[0x60] | ((uint16_t)uhc[0x61] << 8);
    printf("UHC0+0x20 (USBCMD)=0x%04x UHC0+0x28 (USBSTS)=0x%04x UHC0+0x60 (PORTSC)=0x%04x\n",
           usbcmd, usbsts, portsc);
    printf("UHC0+0x68=0x%02x UHC0+0x80=0x%02x UHC0+0x101=0x%02x UHC0+0x105=0x%02x UHC0+0x118=0x%02x\n",
           uhc[0x68], uhc[0x80], uhc[0x101], uhc[0x105], uhc[0x118]);
    printf("CLKGEN+0xe4..0xe7 (CLK_upll_synth): %02x %02x %02x %02x\n",
           clk_page[0xe4], clk_page[0xe5], clk_page[0xe6], clk_page[0xe7]);
}

static int cmd_regs(int fd) {
    volatile const uint8_t *usb_page =
        (volatile const uint8_t *)map_ro(fd, 0x1f284000u, 0x1000u);
    if (!usb_page) {
        return 1;
    }
    volatile const uint8_t *clk_page =
        (volatile const uint8_t *)map_ro(fd, 0x1f207000u, 0x1000u);
    if (!clk_page) {
        munmap((void *)usb_page, 0x1000u);
        return 1;
    }
    volatile const uint8_t *miu_page =
        (volatile const uint8_t *)map_ro(fd, 0x1f202000u, 0x1000u);
    if (!miu_page) {
        munmap((void *)clk_page, 0x1000u);
        munmap((void *)usb_page, 0x1000u);
        return 1;
    }

    dump_hex_block("UPLL0", usb_page + 0x000, 0x1f284000u, 0x20);
    dump_hex_block("UTMI0", usb_page + 0x200, 0x1f284200u, 0xb0);
    dump_hex_block("BC0", usb_page + 0x400, 0x1f284400u, 0x20);
    dump_hex_block("USBC0", usb_page + 0x600, 0x1f284600u, 0x48);
    dump_hex_block("UHC0", usb_page + 0x800, 0x1f284800u, 0x120);
    dump_hex_block("CLKGEN", clk_page, 0x1f207000u, 0x100);

    uint16_t rq0 = (uint16_t)miu_page[0x48c] | ((uint16_t)miu_page[0x48d] << 8);
    uint16_t rq1 = (uint16_t)miu_page[0x4cc] | ((uint16_t)miu_page[0x4cd] << 8);
    uint16_t rq2 = (uint16_t)miu_page[0x50c] | ((uint16_t)miu_page[0x50d] << 8);
    uint16_t rq3 = (uint16_t)miu_page[0x54c] | ((uint16_t)miu_page[0x54d] << 8);
    printf("=== MIU0 RQ0..RQ3 Masks ===\n");
    printf("MIU0 RQ0 (0x1f20248c)=0x%04x RQ1 (0x1f2024cc)=0x%04x "
           "RQ2 (0x1f20250c)=0x%04x RQ3 (0x1f20254c)=0x%04x\n",
           rq0, rq1, rq2, rq3);
    dump_hex_block("MIU_Protect", miu_page + 0x740, 0x1f202740u, 0xa0);

    print_key_usb_regs(usb_page + 0x600, usb_page + 0x800, clk_page);

    munmap((void *)miu_page, 0x1000u);
    munmap((void *)clk_page, 0x1000u);
    munmap((void *)usb_page, 0x1000u);
    return 0;
}

static int cmd_snap(int fd) {
    volatile const uint8_t *s =
        (volatile const uint8_t *)map_ro(fd, 0x23f70000u, 0x1000u);
    if (!s) {
        return 1;
    }

    dump_hex_block("UBOOT_UPLL0", s + 0x000, 0x1f284000u, 0x20);
    dump_hex_block("UBOOT_UTMI0", s + 0x200, 0x1f284200u, 0xb0);
    dump_hex_block("UBOOT_BC0", s + 0x400, 0x1f284400u, 0x20);
    dump_hex_block("UBOOT_USBC0", s + 0x600, 0x1f284600u, 0x48);
    dump_hex_block("UBOOT_UHC0", s + 0x800, 0x1f284800u, 0x120);
    dump_hex_block("UBOOT_CLKGEN", s + 0xa00, 0x1f207000u, 0x100);
    print_key_usb_regs(s + 0x600, s + 0x800, s + 0xa00);

    munmap((void *)s, 0x1000u);
    return 0;
}

int main(int argc, char **argv) {
    if (argc != 2 || (strcmp(argv[1], "uboot") != 0 &&
                      strcmp(argv[1], "regs") != 0 &&
                      strcmp(argv[1], "snap") != 0)) {
        fprintf(stderr, "Usage: %s <uboot|regs|snap>\n", argv[0]);
        return 1;
    }

    int fd = open("/dev/mem", O_RDONLY | O_SYNC);
    if (fd < 0) {
        fprintf(stderr, "open(/dev/mem) failed: %s\n", strerror(errno));
        return 1;
    }

    int rc = 1;
    if (strcmp(argv[1], "uboot") == 0) {
        rc = cmd_uboot(fd);
    } else if (strcmp(argv[1], "regs") == 0) {
        rc = cmd_regs(fd);
    } else {
        rc = cmd_snap(fd);
    }
    close(fd);
    return rc;
}
