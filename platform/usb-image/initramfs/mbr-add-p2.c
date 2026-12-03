#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <linux/blkpg.h>
#include <linux/fs.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/ioctl.h>
#include <sys/stat.h>
#include <unistd.h>

#define SECTOR_SIZE        512ULL
#define ALIGN_SECTORS      2048ULL            /* 1 MiB */
#define MIN_P2_SECTORS     (256ULL * 2048ULL) /* 256 MiB */
#define MAX_END_LBA        0xFFFFFFFEULL      /* start_lba + num_sectors <= 0xFFFFFFFF */

#define MBR_SIG_OFF        510
#define MBR_PART_OFF       446
#define MBR_PART_LEN       16

#define PART_TYPE_FAT32    0x0B
#define PART_TYPE_FAT32LBA 0x0C
#define PART_TYPE_LINUX    0x83
#define PART_TYPE_STAGING  0xDA
#define PART_TYPE_GPT      0xEE

static uint32_t get_le32(const uint8_t *p) {
    return (uint32_t)p[0] |
           ((uint32_t)p[1] << 8) |
           ((uint32_t)p[2] << 16) |
           ((uint32_t)p[3] << 24);
}

static void put_le32(uint8_t *p, uint32_t v) {
    p[0] = (uint8_t)(v & 0xFFU);
    p[1] = (uint8_t)((v >> 8) & 0xFFU);
    p[2] = (uint8_t)((v >> 16) & 0xFFU);
    p[3] = (uint8_t)((v >> 24) & 0xFFU);
}

static int is_all_zero(const uint8_t *p, size_t n) {
    for (size_t i = 0; i < n; i++) {
        if (p[i] != 0)
            return 0;
    }
    return 1;
}

static int get_disk_sectors(int fd, uint64_t *sectors_out) {
    uint64_t bytes = 0;
    if (ioctl(fd, BLKGETSIZE64, &bytes) == 0 && bytes >= SECTOR_SIZE) {
        *sectors_out = bytes / SECTOR_SIZE;
        return 0;
    }
    struct stat st;
    if (fstat(fd, &st) == 0 && S_ISREG(st.st_mode) && (uint64_t)st.st_size >= SECTOR_SIZE) {
        *sectors_out = (uint64_t)st.st_size / SECTOR_SIZE;
        return 0;
    }
    return -1;
}

static int read_mbr(int fd, uint8_t mbr[512]) {
    ssize_t n = pread(fd, mbr, 512, 0);
    if (n != 512) {
        fprintf(stderr, "ERROR: read MBR failed: %s\n", (n < 0) ? strerror(errno) : "short read");
        return -1;
    }
    return 0;
}

static int write_mbr(int fd, const uint8_t mbr[512]) {
    ssize_t n = pwrite(fd, mbr, 512, 0);
    if (n != 512) {
        fprintf(stderr, "ERROR: write MBR failed: %s\n", (n < 0) ? strerror(errno) : "short write");
        return -1;
    }
    if (fsync(fd) != 0) {
        fprintf(stderr, "ERROR: fsync MBR failed: %s\n", strerror(errno));
        return -1;
    }
    return 0;
}

static int validate_base_mbr(const uint8_t mbr[512], uint64_t disk_sectors,
                             uint32_t *p1_start_out, uint32_t *p1_sectors_out) {
    if (mbr[MBR_SIG_OFF] != 0x55 || mbr[MBR_SIG_OFF + 1] != 0xAA) {
        fprintf(stderr, "INVALID_MBR: missing 0x55AA signature\n");
        return 10;
    }

    const uint8_t *slot1 = mbr + MBR_PART_OFF + 0 * MBR_PART_LEN;
    const uint8_t *slot3 = mbr + MBR_PART_OFF + 2 * MBR_PART_LEN;
    const uint8_t *slot4 = mbr + MBR_PART_OFF + 3 * MBR_PART_LEN;

    if (slot1[4] == PART_TYPE_GPT) {
        fprintf(stderr, "GPT_DETECTED: protective MBR (0xEE) refused\n");
        return 11;
    }
    if (slot1[4] != PART_TYPE_FAT32 && slot1[4] != PART_TYPE_FAT32LBA) {
        fprintf(stderr, "INVALID_P1_TYPE: expected FAT32 (0x0B/0x0C), got 0x%02x\n", slot1[4]);
        return 12;
    }

    uint32_t p1_start = get_le32(slot1 + 8);
    uint32_t p1_sectors = get_le32(slot1 + 12);
    if (p1_start == 0 || p1_sectors == 0 ||
        (uint64_t)p1_start + (uint64_t)p1_sectors > disk_sectors) {
        fprintf(stderr, "INVALID_P1_BOUNDS: start=%u sectors=%u disk_sectors=%llu\n",
                p1_start, p1_sectors, (unsigned long long)disk_sectors);
        return 12;
    }

    if (!is_all_zero(slot3, MBR_PART_LEN) || !is_all_zero(slot4, MBR_PART_LEN)) {
        fprintf(stderr, "FOREIGN_P2_PRESENT: MBR slots 3-4 are non-zero\n");
        return 13;
    }

    if (p1_start_out) *p1_start_out = p1_start;
    if (p1_sectors_out) *p1_sectors_out = p1_sectors;
    return 0;
}

static int notify_kernel_p2(int fd, uint64_t start_lba, uint64_t num_sectors) {
    struct stat st;
    if (fstat(fd, &st) == 0 && S_ISREG(st.st_mode)) {
        /* Regular file (offline unit test): no kernel partition table to refresh */
        return 0;
    }

    if (ioctl(fd, BLKRRPART, 0) == 0) {
        return 0;
    }
    int rr_err = errno;
    fprintf(stderr, "WARN: BLKRRPART failed (%s), trying BLKPG_ADD_PARTITION fallback\n",
            strerror(rr_err));

    struct blkpg_partition part;
    struct blkpg_ioctl_arg arg;

    /* Remove stale p2 mapping if retrying 0xDA */
    memset(&part, 0, sizeof(part));
    part.pno = 2;
    memset(&arg, 0, sizeof(arg));
    arg.op = BLKPG_DEL_PARTITION;
    arg.datalen = (int)sizeof(part);
    arg.data = &part;
    (void)ioctl(fd, BLKPG, &arg);

    memset(&part, 0, sizeof(part));
    part.pno = 2;
    part.start = (long long)(start_lba * SECTOR_SIZE);
    part.length = (long long)(num_sectors * SECTOR_SIZE);
    memset(&arg, 0, sizeof(arg));
    arg.op = BLKPG_ADD_PARTITION;
    arg.datalen = (int)sizeof(part);
    arg.data = &part;
    if (ioctl(fd, BLKPG, &arg) != 0) {
        fprintf(stderr, "ERROR: BLKPG_ADD_PARTITION failed: %s\n", strerror(errno));
        return -1;
    }
    return 0;
}

static int cmd_stage(const char *dev) {
    int fd = open(dev, O_RDWR);
    if (fd < 0) {
        fprintf(stderr, "ERROR: open %s failed: %s\n", dev, strerror(errno));
        return 1;
    }

    uint64_t disk_sectors = 0;
    if (get_disk_sectors(fd, &disk_sectors) != 0) {
        fprintf(stderr, "ERROR: unable to determine size of %s\n", dev);
        close(fd);
        return 1;
    }

    uint8_t mbr[512];
    if (read_mbr(fd, mbr) != 0) {
        close(fd);
        return 1;
    }

    uint32_t p1_start = 0, p1_sectors = 0;
    int rc = validate_base_mbr(mbr, disk_sectors, &p1_start, &p1_sectors);
    if (rc != 0) {
        close(fd);
        return rc;
    }

    uint8_t *slot2 = mbr + MBR_PART_OFF + 1 * MBR_PART_LEN;
    int slot2_zero = is_all_zero(slot2, MBR_PART_LEN);
    int slot2_staging = (!slot2_zero && slot2[4] == PART_TYPE_STAGING);
    if (!slot2_zero && !slot2_staging) {
        fprintf(stderr, "FOREIGN_P2_PRESENT: slot 2 has unrecognized type 0x%02x\n", slot2[4]);
        close(fd);
        return 14;
    }

    uint64_t p1_end = (uint64_t)p1_start + (uint64_t)p1_sectors - 1ULL;
    uint64_t start_lba = ((p1_end + 1ULL) + (ALIGN_SECTORS - 1ULL)) & ~(ALIGN_SECTORS - 1ULL);
    uint64_t end_lba = disk_sectors - 1ULL;
    if (end_lba > MAX_END_LBA)
        end_lba = MAX_END_LBA;

    if (end_lba <= start_lba) {
        fprintf(stderr, "NO_DATA_PARTITION: no unallocated space after p1 (flash tc002-usb-boot.img.xz)\n");
        close(fd);
        return 15;
    }

    uint64_t num_sectors = end_lba - start_lba + 1ULL;
    if (num_sectors < MIN_P2_SECTORS) {
        fprintf(stderr, "NO_DATA_PARTITION: unallocated tail %llu sectors < 256 MiB (flash tc002-usb-boot.img.xz)\n",
                (unsigned long long)num_sectors);
        close(fd);
        return 15;
    }

    if (start_lba > 0xFFFFFFFFULL || num_sectors > 0xFFFFFFFFULL ||
        start_lba + num_sectors > 0xFFFFFFFFULL) {
        fprintf(stderr, "ERROR: p2 LBA overflow check failed\n");
        close(fd);
        return 16;
    }

    memset(slot2, 0, MBR_PART_LEN);
    slot2[0] = 0x00;
    slot2[1] = 0xFE;
    slot2[2] = 0xFF;
    slot2[3] = 0xFF;
    slot2[4] = PART_TYPE_STAGING;
    slot2[5] = 0xFE;
    slot2[6] = 0xFF;
    slot2[7] = 0xFF;
    put_le32(slot2 + 8, (uint32_t)start_lba);
    put_le32(slot2 + 12, (uint32_t)num_sectors);

    if (write_mbr(fd, mbr) != 0) {
        close(fd);
        return 1;
    }

    if (notify_kernel_p2(fd, start_lba, num_sectors) != 0) {
        close(fd);
        return 17;
    }

    close(fd);
    printf("P2_STAGED start_lba=%llu sectors=%llu end_lba=%llu type=0x%02x retry=%d\n",
           (unsigned long long)start_lba,
           (unsigned long long)num_sectors,
           (unsigned long long)(start_lba + num_sectors - 1ULL),
           PART_TYPE_STAGING,
           slot2_staging ? 1 : 0);
    return 0;
}

static int cmd_finalize(const char *dev) {
    int fd = open(dev, O_RDWR);
    if (fd < 0) {
        fprintf(stderr, "ERROR: open %s failed: %s\n", dev, strerror(errno));
        return 1;
    }

    uint64_t disk_sectors = 0;
    if (get_disk_sectors(fd, &disk_sectors) != 0) {
        fprintf(stderr, "ERROR: unable to determine size of %s\n", dev);
        close(fd);
        return 1;
    }

    uint8_t mbr[512];
    if (read_mbr(fd, mbr) != 0) {
        close(fd);
        return 1;
    }

    int rc = validate_base_mbr(mbr, disk_sectors, NULL, NULL);
    if (rc != 0) {
        close(fd);
        return rc;
    }

    uint8_t *slot2 = mbr + MBR_PART_OFF + 1 * MBR_PART_LEN;
    if (slot2[4] == PART_TYPE_LINUX) {
        close(fd);
        printf("P2_FINALIZED type=0x%02x (already finalized)\n", PART_TYPE_LINUX);
        return 0;
    }
    if (slot2[4] != PART_TYPE_STAGING) {
        fprintf(stderr, "ERROR: slot 2 type is 0x%02x, expected staging 0x%02x\n",
                slot2[4], PART_TYPE_STAGING);
        close(fd);
        return 14;
    }

    slot2[4] = PART_TYPE_LINUX;
    if (write_mbr(fd, mbr) != 0) {
        close(fd);
        return 1;
    }

    close(fd);
    printf("P2_FINALIZED type=0x%02x\n", PART_TYPE_LINUX);
    return 0;
}

static int cmd_inspect(const char *dev) {
    int fd = open(dev, O_RDONLY);
    if (fd < 0) {
        fprintf(stderr, "ERROR: open %s failed: %s\n", dev, strerror(errno));
        return 1;
    }

    uint64_t disk_sectors = 0;
    if (get_disk_sectors(fd, &disk_sectors) != 0) {
        close(fd);
        return 1;
    }

    uint8_t mbr[512];
    if (read_mbr(fd, mbr) != 0) {
        close(fd);
        return 1;
    }
    close(fd);

    const uint8_t *s1 = mbr + MBR_PART_OFF + 0 * MBR_PART_LEN;
    const uint8_t *s2 = mbr + MBR_PART_OFF + 1 * MBR_PART_LEN;
    printf("DISK_SECTORS=%llu SIG=0x%02x%02x P1_TYPE=0x%02x P1_START=%u P1_SECTORS=%u P2_TYPE=0x%02x P2_START=%u P2_SECTORS=%u\n",
           (unsigned long long)disk_sectors,
           mbr[MBR_SIG_OFF], mbr[MBR_SIG_OFF + 1],
           s1[4], get_le32(s1 + 8), get_le32(s1 + 12),
           s2[4], get_le32(s2 + 8), get_le32(s2 + 12));
    return 0;
}

int main(int argc, char **argv) {
    if (argc != 3) {
        fprintf(stderr, "Usage: %s <stage|finalize|inspect> <disk-device>\n", argv[0]);
        return 2;
    }
    if (strcmp(argv[1], "stage") == 0)
        return cmd_stage(argv[2]);
    if (strcmp(argv[1], "finalize") == 0)
        return cmd_finalize(argv[2]);
    if (strcmp(argv[1], "inspect") == 0)
        return cmd_inspect(argv[2]);
    fprintf(stderr, "Unknown command: %s\n", argv[1]);
    return 2;
}
