#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <unistd.h>

#define STAGING_PAGE_PA   0x23FE1000UL
#define RAMLOG_PA         0x23FE2000UL
#define RAMLOG_SIZE       0x0000E000UL
#define RAMLOG_MAGIC      0x52414D4CU
#define RAMLOG_HDR_SIZE   16U
#define WDT_PAGE_PA       0x1F006000UL

static void *map_phys(int fd, unsigned long pa, size_t len) {
    void *p = mmap(NULL, len, PROT_READ | PROT_WRITE, MAP_SHARED, fd, (off_t)pa);
    if (p == MAP_FAILED) {
        fprintf(stderr, "mmap 0x%08lx (len 0x%zx) failed: %s\n", pa, len, strerror(errno));
        return NULL;
    }
    return p;
}

static int cmd_dump(int fd) {
    volatile uint32_t *stg = (volatile uint32_t *)map_phys(fd, STAGING_PAGE_PA, 0x1000);
    if (!stg) return 1;
    uint32_t cpu1_flag = stg[0xF00 / 4];
    uint32_t stage = stg[0xF04 / 4];
    uint32_t extra = stg[0xF08 / 4];
    munmap((void *)stg, 0x1000);

    volatile uint32_t *hdr = (volatile uint32_t *)map_phys(fd, RAMLOG_PA, RAMLOG_SIZE);
    if (!hdr) return 1;
    uint32_t magic = hdr[0];
    uint32_t total_bytes = hdr[1];
    uint32_t seq = hdr[2];
    uint32_t buf_size = hdr[3];

    printf("STAGING cpu1_flag=0x%08x stage=%u extra=0x%08x\n", cpu1_flag, stage, extra);
    printf("RAMLOG  magic=0x%08x total_bytes=%u seq=%u buf_size=%u\n",
           magic, total_bytes, seq, buf_size);

    if (magic != RAMLOG_MAGIC || buf_size == 0 || buf_size > (RAMLOG_SIZE - RAMLOG_HDR_SIZE)) {
        printf("RAMLOG  no valid ring buffer\n");
        munmap((void *)hdr, RAMLOG_SIZE);
        return 0;
    }

    const volatile uint8_t *data = (const volatile uint8_t *)hdr + RAMLOG_HDR_SIZE;
    uint32_t count = (total_bytes > buf_size) ? buf_size : total_bytes;
    uint32_t start = (total_bytes > buf_size) ? (total_bytes % buf_size) : 0U;

    printf("--- RAMLOG BEGIN (%u bytes) ---\n", count);
    for (uint32_t i = 0; i < count; i++) {
        uint8_t c = data[(start + i) % buf_size];
        putchar(c ? (char)c : '\n');
    }
    if (count > 0 && data[(start + count - 1) % buf_size] != '\n') {
        putchar('\n');
    }
    printf("--- RAMLOG END ---\n");
    munmap((void *)hdr, RAMLOG_SIZE);
    return 0;
}

static int cmd_disarm_wdt(int fd) {
    volatile uint16_t *wdt = (volatile uint16_t *)map_phys(fd, WDT_PAGE_PA, 0x1000);
    if (!wdt) return 1;
    uint16_t old_clr = wdt[0x00 / 2];
    uint16_t old_l = wdt[0x10 / 2];
    uint16_t old_h = wdt[0x14 / 2];

    /* Strict disarm sequence (M5/H4): kick -> L=0 -> H=0 -> readback verify */
    wdt[0x00 / 2] = 1;
    __sync_synchronize();
    wdt[0x10 / 2] = 0;
    __sync_synchronize();
    wdt[0x14 / 2] = 0;
    __sync_synchronize();

    uint16_t new_clr = wdt[0x00 / 2];
    uint16_t new_l = wdt[0x10 / 2];
    uint16_t new_h = wdt[0x14 / 2];
    munmap((void *)wdt, 0x1000);

    if (new_l != 0 || new_h != 0) {
        fprintf(stderr,
                "WDT_DISARM_FAILED old(clr=0x%04x h=0x%04x l=0x%04x) new(clr=0x%04x h=0x%04x l=0x%04x)\n",
                old_clr, old_h, old_l, new_clr, new_h, new_l);
        return 1;
    }

    printf("WDT_DISARMED old(clr=0x%04x h=0x%04x l=0x%04x) new(clr=0x%04x h=0x%04x l=0x%04x)\n",
           old_clr, old_h, old_l, new_clr, new_h, new_l);
    return 0;
}

static int cmd_pet_wdt(int fd) {
    volatile uint16_t *wdt = (volatile uint16_t *)map_phys(fd, WDT_PAGE_PA, 0x1000);
    if (!wdt) return 1;
    wdt[0x00 / 2] = 1;
    __sync_synchronize();
    munmap((void *)wdt, 0x1000);
    printf("WDT_PETTED\n");
    return 0;
}

static int cmd_probe(int fd) {
    static const unsigned long addrs[] = {
        0x23FD0000UL, 0x23FD8000UL,
        0x23FE0000UL, 0x23FE1000UL, 0x23FE2000UL, 0x23FE8000UL, 0x23FEC000UL,
        0x23FF0000UL, 0x23FF4000UL, 0x23FF8000UL, 0x23FFC000UL
    };
    for (size_t i = 0; i < sizeof(addrs) / sizeof(addrs[0]); i++) {
        volatile uint32_t *p = (volatile uint32_t *)map_phys(fd, addrs[i], 0x1000);
        if (!p) continue;
        printf("0x%08lx: %08x %08x %08x %08x  %08x %08x %08x %08x\n",
               addrs[i], p[0], p[1], p[2], p[3], p[4], p[5], p[6], p[7]);
        munmap((void *)p, 0x1000);
    }
    return 0;
}

static int cmd_dump_tail(int fd) {
    const unsigned long pa = 0x23FF4000UL;
    const size_t len = 0xC000;
    volatile uint8_t *p = (volatile uint8_t *)map_phys(fd, pa, len);
    if (!p) return 1;

    const volatile uint32_t *w = (const volatile uint32_t *)p;
    printf("0x%08lx HEX:", pa);
    for (int i = 0; i < 16; i++) {
        if ((i % 4) == 0) printf("\n  0x%08lx:", pa + (unsigned long)(i * 4));
        printf(" %08x", w[i]);
    }
    printf("\n--- DUMP-TAIL PRINTABLE BEGIN ---\n");
    char run[256];
    size_t rlen = 0;
    int last_was_nl = 1;
    for (size_t i = 0; i < len; i++) {
        uint8_t c = p[i];
        int ok = ((c >= 0x20 && c <= 0x7e) || c == '\n' || c == '\t');
        if (ok) {
            if (rlen < sizeof(run)) {
                run[rlen++] = (char)c;
            } else {
                fwrite(run, 1, rlen, stdout);
                rlen = 0;
                putchar((char)c);
                last_was_nl = (c == '\n');
            }
        } else {
            if (rlen >= 8) {
                fwrite(run, 1, rlen, stdout);
                if (run[rlen - 1] != '\n') putchar('\n');
                last_was_nl = 1;
            }
            rlen = 0;
        }
    }
    if (rlen >= 8) {
        fwrite(run, 1, rlen, stdout);
        if (run[rlen - 1] != '\n') putchar('\n');
    } else if (!last_was_nl) {
        putchar('\n');
    }
    printf("--- DUMP-TAIL PRINTABLE END ---\n");
    munmap((void *)p, len);
    return 0;
}

static int cmd_reboot_wdt(int fd) {
    volatile uint16_t *wdt = (volatile uint16_t *)map_phys(fd, WDT_PAGE_PA, 0x1000);
    if (!wdt) return 1;
    uint32_t ticks = 12000000U;
    wdt[0x00 / 2] = 1;
    wdt[0x14 / 2] = (uint16_t)(ticks >> 16);
    wdt[0x10 / 2] = (uint16_t)(ticks & 0xFFFFU);
    __sync_synchronize();
    munmap((void *)wdt, 0x1000);
    printf("WDT_REBOOT_ARMED 1s\n");
    return 0;
}

static int cmd_alias_test(int fd) {
    static const unsigned long check_addrs[] = {
        0x23FE2000UL, 0x23FE3000UL, 0x23FE4000UL, 0x23FE5000UL, 0x23FF1000UL, 0x23FF5000UL
    };
    printf("=== PERIODICITY CHECK ===\n");
    for (size_t i = 0; i < sizeof(check_addrs) / sizeof(check_addrs[0]); i++) {
        volatile uint32_t *p = (volatile uint32_t *)map_phys(fd, check_addrs[i], 0x1000);
        if (!p) continue;
        printf("  0x%08lx: %08x %08x\n", check_addrs[i], p[0], p[1]);
        munmap((void *)p, 0x1000);
    }

    printf("=== SAFE WRITE-READBACK (0x23FE2000) ===\n");
    volatile uint32_t *p2 = (volatile uint32_t *)map_phys(fd, 0x23FE2000UL, 0x1000);
    volatile uint32_t *p4 = (volatile uint32_t *)map_phys(fd, 0x23FE4000UL, 0x1000);
    volatile uint32_t *p0 = (volatile uint32_t *)map_phys(fd, 0x23FE0000UL, 0x1000);
    if (!p2 || !p4 || !p0) return 1;
    uint32_t orig2 = p2[0];
    p2[0] = 0x12345678U;
    __sync_synchronize();
    uint32_t after2 = p2[0], after4 = p4[0], after0 = p0[0];
    p2[0] = orig2;
    __sync_synchronize();
    printf("  orig_23fe2000=0x%08x -> wrote 0x12345678 -> 23fe2000=0x%08x 23fe4000=0x%08x 23fe0000=0x%08x (restored=0x%08x)\n",
           orig2, after2, after4, after0, p2[0]);
    munmap((void *)p2, 0x1000);
    munmap((void *)p4, 0x1000);
    munmap((void *)p0, 0x1000);

    printf("=== SCAN 0x23E00000..0x23FE0000 FOR 0xebffbe61 ===\n");
    unsigned long first_hit = 0, last_hit = 0;
    unsigned int hits = 0;
    for (unsigned long pa = 0x23E00000UL; pa <= 0x23FE0000UL; pa += 0x1000UL) {
        volatile uint32_t *p = (volatile uint32_t *)map_phys(fd, pa, 0x1000);
        if (!p) continue;
        if (p[0] == 0xebffbe61U) {
            if (!hits) first_hit = pa;
            last_hit = pa;
            hits++;
        }
        munmap((void *)p, 0x1000);
    }
    printf("  hits=%u first=0x%08lx last=0x%08lx\n", hits, first_hit, last_hit);
    return 0;
}

int main(int argc, char **argv) {
    const char *cmd = NULL;
    int dev_mode = 0;

    for (int i = 1; i < argc; i++) {
        if (strcmp(argv[i], "--dev") == 0) {
            dev_mode = 1;
        } else if (!cmd) {
            cmd = argv[i];
        } else {
            cmd = NULL;
            break;
        }
    }

    if (!cmd || (strcmp(cmd, "--dump") != 0 &&
                 strcmp(cmd, "--disarm-wdt") != 0 &&
                 strcmp(cmd, "--pet-wdt") != 0 &&
                 strcmp(cmd, "--probe") != 0 &&
                 strcmp(cmd, "--dump-tail") != 0 &&
                 strcmp(cmd, "--reboot-wdt") != 0 &&
                 strcmp(cmd, "--alias-test") != 0)) {
        fprintf(stderr,
                "Usage: %s --dump | --disarm-wdt | --pet-wdt | --probe | --dump-tail | --dev --reboot-wdt | --dev --alias-test\n",
                argv[0]);
        return 2;
    }

    if ((strcmp(cmd, "--reboot-wdt") == 0 || strcmp(cmd, "--alias-test") == 0) && !dev_mode) {
        fprintf(stderr, "ERROR: %s requires --dev\n", cmd);
        return 2;
    }

    int fd = open("/dev/mem", O_RDWR | O_SYNC);
    if (fd < 0) {
        fprintf(stderr, "open /dev/mem failed: %s\n", strerror(errno));
        return 1;
    }

    int rc = 0;
    if (strcmp(cmd, "--dump") == 0) rc = cmd_dump(fd);
    else if (strcmp(cmd, "--disarm-wdt") == 0) rc = cmd_disarm_wdt(fd);
    else if (strcmp(cmd, "--pet-wdt") == 0) rc = cmd_pet_wdt(fd);
    else if (strcmp(cmd, "--probe") == 0) rc = cmd_probe(fd);
    else if (strcmp(cmd, "--dump-tail") == 0) rc = cmd_dump_tail(fd);
    else if (strcmp(cmd, "--reboot-wdt") == 0) rc = cmd_reboot_wdt(fd);
    else rc = cmd_alias_test(fd);
    close(fd);
    return rc;
}
