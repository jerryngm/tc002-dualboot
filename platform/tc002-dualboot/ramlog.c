#define _GNU_SOURCE
#include "ramlog.h"

#include <errno.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <sys/mman.h>
#include <unistd.h>

static void *map_phys_ro(int fd, unsigned long pa, size_t len) {
    void *p = mmap(NULL, len, PROT_READ, MAP_SHARED, fd, (off_t)pa);
    if (p == MAP_FAILED) {
        fprintf(stderr, "ERROR: mmap 0x%08lx (len 0x%zx) failed: %s\n", pa, len, strerror(errno));
        return NULL;
    }
    return p;
}

int ramlog_dump(const char *root_prefix) {
    const char *pfx = (root_prefix && root_prefix[0] != '\0') ? root_prefix : "";
    char mem_path[512];
    if (snprintf(mem_path, sizeof(mem_path), "%s/dev/mem", pfx) >= (int)sizeof(mem_path)) {
        fprintf(stderr, "ERROR: /dev/mem path too long\n");
        return 1;
    }

    int fd = open(mem_path, O_RDONLY | O_SYNC);
    if (fd < 0) {
        fprintf(stderr, "ERROR: open(%s) failed: %s\n", mem_path, strerror(errno));
        return 1;
    }

    volatile uint32_t *stg = (volatile uint32_t *)map_phys_ro(fd, STAGING_PAGE_PA, 0x1000);
    if (!stg) {
        close(fd);
        return 1;
    }
    uint32_t cpu1_flag = stg[0xF00 / 4];
    uint32_t stage = stg[0xF04 / 4];
    uint32_t extra = stg[0xF08 / 4];
    munmap((void *)stg, 0x1000);

    volatile uint32_t *hdr = (volatile uint32_t *)map_phys_ro(fd, RAMLOG_PA, RAMLOG_SIZE);
    if (!hdr) {
        close(fd);
        return 1;
    }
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
        close(fd);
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
    if (count > 0 && data[(start + count - 1U) % buf_size] != '\n') {
        putchar('\n');
    }
    printf("--- RAMLOG END ---\n");

    munmap((void *)hdr, RAMLOG_SIZE);
    close(fd);
    return 0;
}
