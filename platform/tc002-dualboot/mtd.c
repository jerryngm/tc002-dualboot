#define _GNU_SOURCE
#include "mtd.h"
#include "sha256.h"

#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/ioctl.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <unistd.h>

/* Exact Linux kernel MTD UAPI structs (matches scripts/tc002-mtd-write-block.c) */
struct mtd_info_user {
    uint8_t type;
    uint32_t flags;
    uint32_t size;
    uint32_t erasesize;
    uint32_t writesize;
    uint32_t oobsize;
    uint64_t padding;
};

struct erase_info_user {
    uint32_t start;
    uint32_t length;
};

#define MEMGETINFO   _IOR('M', 1, struct mtd_info_user)
#define MEMERASE     _IOW('M', 2, struct erase_info_user)
#define MTD_NORFLASH 3U

static mtd_test_fault_t g_test_fault = MTD_FAULT_NONE;
static int g_test_write_calls = 0;

void mtd_set_test_fault(mtd_test_fault_t fault) {
    g_test_fault = fault;
    g_test_write_calls = 0;
}

static int pread_exact(int fd, uint8_t *buf, size_t len, off_t offset) {
    size_t done = 0;
    while (done < len) {
        ssize_t n = pread(fd, buf + done, len - done, offset + (off_t)done);
        if (n < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        if (n == 0) {
            errno = EIO;
            return -1;
        }
        done += (size_t)n;
    }
    return 0;
}

static int pwrite_exact(int fd, const uint8_t *buf, size_t len, off_t offset) {
    size_t done = 0;
    while (done < len) {
        ssize_t n = pwrite(fd, buf + done, len - done, offset + (off_t)done);
        if (n < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        if (n == 0) {
            errno = EIO;
            return -1;
        }
        done += (size_t)n;
    }
    return 0;
}

int mtd_resolve_default_path(const char *root_prefix, char *out_path, size_t out_cap) {
    const char *pfx = (root_prefix && root_prefix[0] != '\0') ? root_prefix : "";
    char primary[512];
    char fallback[512];

    if (snprintf(primary, sizeof(primary), "%s/dev/mtd/mtd0", pfx) >= (int)sizeof(primary) ||
        snprintf(fallback, sizeof(fallback), "%s/dev/mtd0", pfx) >= (int)sizeof(fallback)) {
        return -1;
    }

    if (access(primary, F_OK) == 0) {
        if (snprintf(out_path, out_cap, "%s", primary) >= (int)out_cap) return -1;
        return 0;
    }
    if (access(fallback, F_OK) == 0) {
        if (snprintf(out_path, out_cap, "%s", fallback) >= (int)out_cap) return -1;
        return 0;
    }

    /* Default to primary path so caller reports clear ENOENT on /dev/mtd/mtd0 */
    if (snprintf(out_path, out_cap, "%s", primary) >= (int)out_cap) return -1;
    return 0;
}

int mtd_read_file_exact(
    const char *path,
    uint8_t *buf,
    size_t expected_len,
    char *errbuf,
    size_t errlen
) {
    int fd = open(path, O_RDONLY);
    if (fd < 0) {
        snprintf(errbuf, errlen, "open(%s) failed: %s", path, strerror(errno));
        return -1;
    }

    struct stat st;
    if (fstat(fd, &st) < 0) {
        snprintf(errbuf, errlen, "fstat(%s) failed: %s", path, strerror(errno));
        close(fd);
        return -1;
    }
    if (!S_ISREG(st.st_mode)) {
        snprintf(errbuf, errlen, "%s is not a regular file", path);
        close(fd);
        return -1;
    }
    if ((uint64_t)st.st_size != (uint64_t)expected_len) {
        snprintf(errbuf, errlen, "%s size %lld != expected %zu",
                 path, (long long)st.st_size, expected_len);
        close(fd);
        return -1;
    }
    if (pread_exact(fd, buf, expected_len, 0) < 0) {
        snprintf(errbuf, errlen, "read(%s) failed: %s", path, strerror(errno));
        close(fd);
        return -1;
    }
    uint8_t extra = 0;
    ssize_t tail = pread(fd, &extra, 1, (off_t)expected_len);
    close(fd);
    if (tail != 0) {
        snprintf(errbuf, errlen, "%s has unexpected extra bytes beyond %zu", path, expected_len);
        return -1;
    }
    return 0;
}

static int validate_open_mtd(int fd, const char *mtd_path, int *is_char_out,
                             char *errbuf, size_t errlen) {
    struct stat st;
    if (fstat(fd, &st) < 0) {
        snprintf(errbuf, errlen, "fstat(%s) failed: %s", mtd_path, strerror(errno));
        return -1;
    }

    if (S_ISCHR(st.st_mode)) {
        struct mtd_info_user info;
        memset(&info, 0, sizeof(info));
        if (ioctl(fd, MEMGETINFO, &info) < 0) {
            snprintf(errbuf, errlen, "MEMGETINFO(%s) failed: %s", mtd_path, strerror(errno));
            return -1;
        }
        if (info.type != MTD_NORFLASH ||
            info.size != MTD0_SIZE ||
            info.erasesize != MTD_BLOCK_SIZE ||
            info.writesize != 1U) {
            snprintf(errbuf, errlen,
                     "unexpected MTD geometry on %s: type=%u size=0x%x erasesize=0x%x writesize=0x%x",
                     mtd_path, info.type, info.size, info.erasesize, info.writesize);
            return -1;
        }
        if (is_char_out) *is_char_out = 1;
        return 0;
    }

    if (S_ISREG(st.st_mode)) {
        if ((uint64_t)st.st_size != (uint64_t)MTD0_SIZE) {
            snprintf(errbuf, errlen, "MTD image %s size %lld != expected 0x%x",
                     mtd_path, (long long)st.st_size, MTD0_SIZE);
            return -1;
        }
        if (is_char_out) *is_char_out = 0;
        return 0;
    }

    snprintf(errbuf, errlen, "%s is neither MTD char device nor regular file", mtd_path);
    return -1;
}

int mtd_read_device(
    const char *mtd_path,
    uint8_t out_mtd0[MTD0_SIZE],
    int *is_char_out,
    char *errbuf,
    size_t errlen
) {
    int fd = open(mtd_path, O_RDONLY);
    if (fd < 0) {
        snprintf(errbuf, errlen, "open(%s) failed: %s", mtd_path, strerror(errno));
        return -1;
    }
    if (validate_open_mtd(fd, mtd_path, is_char_out, errbuf, errlen) < 0) {
        close(fd);
        return -1;
    }
    if (pread_exact(fd, out_mtd0, MTD0_SIZE, 0) < 0) {
        snprintf(errbuf, errlen, "pread(%s) failed: %s", mtd_path, strerror(errno));
        close(fd);
        return -1;
    }
    close(fd);
    return 0;
}

static int erase_and_program_block4(
    int fd,
    int is_char,
    const uint8_t block4[MTD_BLOCK_SIZE],
    char *errbuf,
    size_t errlen
) {
    if (is_char) {
        struct erase_info_user eb = { .start = BLOCK4_OFFSET, .length = MTD_BLOCK_SIZE };
        if (ioctl(fd, MEMERASE, &eb) < 0) {
            snprintf(errbuf, errlen, "MEMERASE(0x%05x, 0x%x) failed: %s",
                     BLOCK4_OFFSET, MTD_BLOCK_SIZE, strerror(errno));
            return -1;
        }
        if (pwrite_exact(fd, block4, MTD_BLOCK_SIZE, (off_t)BLOCK4_OFFSET) < 0) {
            snprintf(errbuf, errlen, "pwrite(block4) failed: %s", strerror(errno));
            return -1;
        }
        (void)fsync(fd);
        return 0;
    }

    /* Regular file emulation (used in test harness) */
    g_test_write_calls++;
    if (g_test_fault == MTD_FAULT_NOOP_WRITE) {
        /* Simulate hardware write-protect: leave file untouched */
        return 0;
    }

    /* Simulate NOR erase (0xFF) */
    uint8_t erased[4096];
    memset(erased, 0xFF, sizeof(erased));
    for (size_t off = 0; off < MTD_BLOCK_SIZE; off += sizeof(erased)) {
        if (pwrite_exact(fd, erased, sizeof(erased), (off_t)(BLOCK4_OFFSET + off)) < 0) {
            snprintf(errbuf, errlen, "simulated erase failed: %s", strerror(errno));
            return -1;
        }
    }

    if ((g_test_fault == MTD_FAULT_CORRUPT_FIRST_WRITE && g_test_write_calls == 1) ||
        g_test_fault == MTD_FAULT_CORRUPT_ALL_WRITES) {
        /* Simulate partial/corrupt write: write only first 256 bytes, leave rest 0xFF */
        if (pwrite_exact(fd, block4, 256, (off_t)BLOCK4_OFFSET) < 0) {
            snprintf(errbuf, errlen, "simulated partial write failed: %s", strerror(errno));
            return -1;
        }
        (void)fsync(fd);
        snprintf(errbuf, errlen, "simulated partial/corrupt pwrite on call %d", g_test_write_calls);
        return -1;
    }

    if (pwrite_exact(fd, block4, MTD_BLOCK_SIZE, (off_t)BLOCK4_OFFSET) < 0) {
        snprintf(errbuf, errlen, "pwrite(block4) failed: %s", strerror(errno));
        return -1;
    }
    (void)fsync(fd);
    return 0;
}

static int readback_mtd0(const char *mtd_path, uint8_t readback[MTD0_SIZE],
                         char *errbuf, size_t errlen) {
    int rfd = open(mtd_path, O_RDONLY);
    if (rfd < 0) {
        snprintf(errbuf, errlen, "reopen(%s, O_RDONLY) failed: %s", mtd_path, strerror(errno));
        return -1;
    }
    if (pread_exact(rfd, readback, MTD0_SIZE, 0) < 0) {
        snprintf(errbuf, errlen, "readback pread(%s) failed: %s", mtd_path, strerror(errno));
        close(rfd);
        return -1;
    }
    close(rfd);
    return 0;
}

int mtd_write_block4(
    const char *mtd_path,
    const uint8_t cur_mtd0[MTD0_SIZE],
    const uint8_t new_mtd0[MTD0_SIZE],
    int allow_rollback,
    int *rollback_attempted_out,
    int *rollback_succeeded_out,
    char *errbuf,
    size_t errlen
) {
    if (rollback_attempted_out) *rollback_attempted_out = 0;
    if (rollback_succeeded_out) *rollback_succeeded_out = 0;

    if (memcmp(cur_mtd0, new_mtd0, BLOCK4_OFFSET) != 0) {
        snprintf(errbuf, errlen, "refusing write: blocks 0..3 differ between current and target mtd0");
        return MTD_ERR_PREFLIGHT;
    }

    int fd = open(mtd_path, O_RDWR | O_SYNC);
    if (fd < 0) {
        snprintf(errbuf, errlen, "open(%s, O_RDWR|O_SYNC) failed: %s", mtd_path, strerror(errno));
        return MTD_ERR_PREFLIGHT;
    }

    int is_char = 0;
    if (validate_open_mtd(fd, mtd_path, &is_char, errbuf, errlen) < 0) {
        close(fd);
        return MTD_ERR_PREFLIGHT;
    }

    /* Pre-allocate and mlock pinned buffers BEFORE erase window */
    uint8_t *pinned_cur = (uint8_t *)malloc(MTD0_SIZE);
    uint8_t *pinned_new = (uint8_t *)malloc(MTD0_SIZE);
    uint8_t *readback = (uint8_t *)malloc(MTD0_SIZE);
    if (!pinned_cur || !pinned_new || !readback) {
        snprintf(errbuf, errlen, "out of memory preparing flash buffers");
        free(pinned_cur);
        free(pinned_new);
        free(readback);
        close(fd);
        return MTD_ERR_PREFLIGHT;
    }

    memcpy(pinned_cur, cur_mtd0, MTD0_SIZE);
    memcpy(pinned_new, new_mtd0, MTD0_SIZE);

    /* Re-verify live flash still matches pre-read cur_mtd0 right before erasing */
    if (pread_exact(fd, readback, MTD0_SIZE, 0) < 0) {
        snprintf(errbuf, errlen, "pre-erase verify read(%s) failed: %s", mtd_path, strerror(errno));
        free(pinned_cur);
        free(pinned_new);
        free(readback);
        close(fd);
        return MTD_ERR_PREFLIGHT;
    }
    if (memcmp(readback, pinned_cur, MTD0_SIZE) != 0) {
        snprintf(errbuf, errlen, "mtd0 changed concurrently before erase; aborting safely");
        free(pinned_cur);
        free(pinned_new);
        free(readback);
        close(fd);
        return MTD_ERR_PREFLIGHT;
    }

    int locked_cur = (mlock(pinned_cur, MTD0_SIZE) == 0);
    int locked_new = (mlock(pinned_new, MTD0_SIZE) == 0);
    int locked_rb = (mlock(readback, MTD0_SIZE) == 0);
    if (!locked_cur || !locked_new || !locked_rb) {
        fprintf(stderr, "WARNING: mlock failed (%s); continuing\n", strerror(errno));
    }

    sync();

    char write_err[256] = {0};
    int write_rc = erase_and_program_block4(fd, is_char, pinned_new + BLOCK4_OFFSET,
                                            write_err, sizeof(write_err));
    close(fd);
    sync();

    char rb_err[256] = {0};
    int rb_rc = readback_mtd0(mtd_path, readback, rb_err, sizeof(rb_err));

    char expected_sha[65], rb_sha[65], cur_sha[65];
    sha256_hex(pinned_new, MTD0_SIZE, expected_sha);
    sha256_hex(pinned_cur, MTD0_SIZE, cur_sha);

    if (write_rc == 0 && rb_rc == 0) {
        sha256_hex(readback, MTD0_SIZE, rb_sha);
        if (strcmp(rb_sha, expected_sha) == 0 &&
            memcmp(readback, pinned_new, MTD0_SIZE) == 0) {
            if (locked_cur) munlock(pinned_cur, MTD0_SIZE);
            if (locked_new) munlock(pinned_new, MTD0_SIZE);
            if (locked_rb) munlock(readback, MTD0_SIZE);
            free(pinned_cur);
            free(pinned_new);
            free(readback);
            return MTD_OK;
        }
    }

    /* Check if flash remained completely untouched (e.g., hardware WP) */
    if (rb_rc == 0 && memcmp(readback, pinned_cur, MTD0_SIZE) == 0) {
        snprintf(errbuf, errlen,
                 "write/verify failed (%s) but flash is still identical to pre-write contents (sha256=%s)",
                 write_err[0] ? write_err : "readback mismatch", cur_sha);
        if (locked_cur) munlock(pinned_cur, MTD0_SIZE);
        if (locked_new) munlock(pinned_new, MTD0_SIZE);
        if (locked_rb) munlock(readback, MTD0_SIZE);
        free(pinned_cur);
        free(pinned_new);
        free(readback);
        return MTD_ERR_PREFLIGHT;
    }

    /* Partial/corrupt write detected: attempt immediate in-process mlock() rollback if allowed */
    if (allow_rollback) {
        if (rollback_attempted_out) *rollback_attempted_out = 1;
        fprintf(stderr,
                "CRITICAL: block-4 write/verify failed (%s); attempting immediate in-process mlock() rollback...\n",
                write_err[0] ? write_err : (rb_err[0] ? rb_err : "readback mismatch"));

        int rbf = open(mtd_path, O_RDWR | O_SYNC);
        if (rbf >= 0) {
            char roll_err[256] = {0};
            int roll_rc = erase_and_program_block4(rbf, is_char, pinned_cur + BLOCK4_OFFSET,
                                                   roll_err, sizeof(roll_err));
            close(rbf);
            sync();

            char roll_rb_err[256] = {0};
            int roll_rb_rc = readback_mtd0(mtd_path, readback, roll_rb_err, sizeof(roll_rb_err));
            if (roll_rc == 0 && roll_rb_rc == 0 &&
                memcmp(readback, pinned_cur, MTD0_SIZE) == 0) {
                if (rollback_succeeded_out) *rollback_succeeded_out = 1;
                fprintf(stderr, "ROLLBACK_RESTORED_OK: mtd0 restored to pre-write sha256=%s\n", cur_sha);
                snprintf(errbuf, errlen,
                         "write/verify failed (%s); in-process mlock() rollback restored original mtd0 (sha256=%s)",
                         write_err[0] ? write_err : "readback mismatch", cur_sha);
                if (locked_cur) munlock(pinned_cur, MTD0_SIZE);
                if (locked_new) munlock(pinned_new, MTD0_SIZE);
                if (locked_rb) munlock(readback, MTD0_SIZE);
                free(pinned_cur);
                free(pinned_new);
                free(readback);
                return MTD_ERR_PREFLIGHT;
            }
            snprintf(errbuf, errlen,
                     "CRITICAL: block-4 write failed (%s) AND in-process rollback failed (%s) — DO NOT REBOOT!",
                     write_err[0] ? write_err : "readback mismatch",
                     roll_err[0] ? roll_err : (roll_rb_err[0] ? roll_rb_err : "rollback verify mismatch"));
        } else {
            snprintf(errbuf, errlen,
                     "CRITICAL: block-4 write failed AND reopen for rollback failed (%s) — DO NOT REBOOT!",
                     strerror(errno));
        }
    } else {
        snprintf(errbuf, errlen,
                 "CRITICAL: block-4 write/verify failed (%s) — DO NOT REBOOT!",
                 write_err[0] ? write_err : (rb_err[0] ? rb_err : "readback mismatch"));
    }

    if (locked_cur) munlock(pinned_cur, MTD0_SIZE);
    if (locked_new) munlock(pinned_new, MTD0_SIZE);
    if (locked_rb) munlock(readback, MTD0_SIZE);
    free(pinned_cur);
    free(pinned_new);
    free(readback);
    return MTD_ERR_FLASH_CORRUPT;
}

int mtd_resolve_res_path(const char *root_prefix, char *out_path, size_t out_cap) {
    const char *pfx = (root_prefix && root_prefix[0] != '\0') ? root_prefix : "";
    char primary[512];
    if (snprintf(primary, sizeof(primary), "%s/dev/mtd/mtd3", pfx) >= (int)sizeof(primary)) return -1;
    if (access(primary, F_OK) != 0) {
        char fallback[512];
        if (snprintf(fallback, sizeof(fallback), "%s/dev/mtd3", pfx) >= (int)sizeof(fallback)) return -1;
        if (access(fallback, F_OK) == 0) {
            return snprintf(out_path, out_cap, "%s", fallback) >= (int)out_cap ? -1 : 0;
        }
    }
    return snprintf(out_path, out_cap, "%s", primary) >= (int)out_cap ? -1 : 0;
}

static int validate_open_res(int fd, const char *mtd_path, int *is_char_out, char *errbuf, size_t errlen) {
    struct stat st;
    if (fstat(fd, &st) < 0) {
        snprintf(errbuf, errlen, "fstat(%s) failed: %s", mtd_path, strerror(errno));
        return -1;
    }
    if (S_ISCHR(st.st_mode)) {
        struct mtd_info_user info;
        memset(&info, 0, sizeof(info));
        if (ioctl(fd, MEMGETINFO, &info) < 0) {
            snprintf(errbuf, errlen, "MEMGETINFO(%s) failed: %s", mtd_path, strerror(errno));
            return -1;
        }
        if (info.type != MTD_NORFLASH || info.size != RES_SIZE ||
            info.erasesize != MTD_BLOCK_SIZE || info.writesize != 1U) {
            snprintf(errbuf, errlen,
                     "unexpected res geometry on %s: type=%u size=0x%x erasesize=0x%x writesize=0x%x",
                     mtd_path, info.type, info.size, info.erasesize, info.writesize);
            return -1;
        }
        *is_char_out = 1;
        return 0;
    }
    if (S_ISREG(st.st_mode) && (uint64_t)st.st_size == (uint64_t)RES_SIZE) {
        *is_char_out = 0; /* test image */
        return 0;
    }
    snprintf(errbuf, errlen, "%s is not an 8 MiB NOR MTD device", mtd_path);
    return -1;
}

int mtd_res_check(const char *mtd_path, char *errbuf, size_t errlen) {
    int fd = open(mtd_path, O_RDONLY);
    if (fd < 0) {
        snprintf(errbuf, errlen, "open(%s) failed: %s", mtd_path, strerror(errno));
        return -1;
    }
    int is_char = 0;
    int rc = validate_open_res(fd, mtd_path, &is_char, errbuf, errlen);
    close(fd);
    return rc;
}

/* Erase (or, for a test image, fill with 0xFF) and program one erase block. */
static int program_block(int fd, int is_char, uint32_t off, const uint8_t *data,
                         char *errbuf, size_t errlen) {
    static uint8_t erased[MTD_BLOCK_SIZE];
    if (is_char) {
        struct erase_info_user eb = { .start = off, .length = MTD_BLOCK_SIZE };
        if (ioctl(fd, MEMERASE, &eb) < 0) {
            snprintf(errbuf, errlen, "MEMERASE(0x%06x) failed: %s", off, strerror(errno));
            return -1;
        }
    } else {
        g_test_write_calls++;
        if (g_test_fault == MTD_FAULT_NOOP_WRITE) return 0;
        memset(erased, 0xFF, sizeof(erased));
        if (pwrite_exact(fd, erased, MTD_BLOCK_SIZE, (off_t)off) < 0) {
            snprintf(errbuf, errlen, "simulated erase failed: %s", strerror(errno));
            return -1;
        }
        if ((g_test_fault == MTD_FAULT_CORRUPT_FIRST_WRITE && g_test_write_calls == 1) ||
            g_test_fault == MTD_FAULT_CORRUPT_ALL_WRITES) {
            snprintf(errbuf, errlen, "simulated partial write at 0x%06x", off);
            return -1;
        }
    }
    if (pwrite_exact(fd, data, MTD_BLOCK_SIZE, (off_t)off) < 0) {
        snprintf(errbuf, errlen, "pwrite(0x%06x) failed: %s", off, strerror(errno));
        return -1;
    }
    return 0;
}

/*
 * Block by block, so only two 64 KiB buffers are needed (the clock has about
 * 26 MiB free): read the block, skip it when it already matches, else erase,
 * program and read it back. A block that does not verify is written back from
 * its saved copy. A failure after earlier blocks were replaced leaves res mixed;
 * that is reported as MTD_ERR_FLASH_CORRUPT and is repaired by writing the
 * stock backup with the same command.
 */
int mtd_write_res(const char *mtd_path, const uint8_t *new_img, char *errbuf, size_t errlen) {
    int fd = open(mtd_path, O_RDWR | O_SYNC);
    if (fd < 0) {
        snprintf(errbuf, errlen, "open(%s, O_RDWR) failed: %s", mtd_path, strerror(errno));
        return MTD_ERR_PREFLIGHT;
    }
    int is_char = 0;
    if (validate_open_res(fd, mtd_path, &is_char, errbuf, errlen) < 0) {
        close(fd);
        return MTD_ERR_PREFLIGHT;
    }
    static uint8_t old[MTD_BLOCK_SIZE], rb[MTD_BLOCK_SIZE];
    int changed = 0;
    for (uint32_t off = 0; off < RES_SIZE; off += MTD_BLOCK_SIZE) {
        const uint8_t *want = new_img + off;
        if (pread_exact(fd, old, MTD_BLOCK_SIZE, (off_t)off) < 0) {
            snprintf(errbuf, errlen, "read 0x%06x failed: %s", off, strerror(errno));
            close(fd);
            return changed ? MTD_ERR_FLASH_CORRUPT : MTD_ERR_PREFLIGHT;
        }
        if (memcmp(old, want, MTD_BLOCK_SIZE) == 0) continue;
        char werr[256] = {0};
        int ok = program_block(fd, is_char, off, want, werr, sizeof(werr)) == 0 &&
                 pread_exact(fd, rb, MTD_BLOCK_SIZE, (off_t)off) == 0 &&
                 memcmp(rb, want, MTD_BLOCK_SIZE) == 0;
        if (ok) {
            changed = 1;
            continue;
        }
        /* Put this block back as it was. */
        char berr[256] = {0};
        int back = program_block(fd, is_char, off, old, berr, sizeof(berr)) == 0 &&
                   pread_exact(fd, rb, MTD_BLOCK_SIZE, (off_t)off) == 0 &&
                   memcmp(rb, old, MTD_BLOCK_SIZE) == 0;
        close(fd);
        if (back && !changed) {
            snprintf(errbuf, errlen, "write failed at 0x%06x (%s); res is unchanged", off, werr[0] ? werr : "verify mismatch");
            return MTD_ERR_PREFLIGHT;
        }
        snprintf(errbuf, errlen, "CRITICAL: write failed at 0x%06x (%s); res is partly written: write the stock backup with write-res now",
                 off, werr[0] ? werr : "verify mismatch");
        return MTD_ERR_FLASH_CORRUPT;
    }
    (void)fsync(fd);
    close(fd);
    sync();
    return MTD_OK;
}

int mtd_res_sha256_hex(const char *mtd_path, char out_hex[65]) {
    int fd = open(mtd_path, O_RDONLY);
    if (fd < 0) return -1;
    static uint8_t buf[MTD_BLOCK_SIZE];
    sha256_ctx_t ctx;
    sha256_init(&ctx);
    for (uint32_t off = 0; off < RES_SIZE; off += MTD_BLOCK_SIZE) {
        if (pread_exact(fd, buf, MTD_BLOCK_SIZE, (off_t)off) < 0) {
            close(fd);
            return -1;
        }
        sha256_update(&ctx, buf, MTD_BLOCK_SIZE);
    }
    close(fd);
    uint8_t d[32];
    sha256_final(&ctx, d);
    for (int i = 0; i < 32; i++) snprintf(out_hex + 2 * i, 3, "%02x", d[i]);
    return 0;
}
