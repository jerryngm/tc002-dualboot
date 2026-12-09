#ifndef TC002_MTD_H
#define TC002_MTD_H

#include "env.h"

#include <stddef.h>
#include <stdint.h>

#define MTD_OK                0
#define MTD_ERR_PREFLIGHT     1 /* Flash untouched (or fully restored by mlock rollback) */
#define MTD_ERR_FLASH_CORRUPT 2 /* Flash write/verify failed and rollback failed or N/A */

typedef enum {
    MTD_FAULT_NONE = 0,
    MTD_FAULT_CORRUPT_FIRST_WRITE = 1,
    MTD_FAULT_CORRUPT_ALL_WRITES = 2,
    MTD_FAULT_NOOP_WRITE = 3
} mtd_test_fault_t;

void mtd_set_test_fault(mtd_test_fault_t fault);

int mtd_resolve_default_path(const char *root_prefix, char *out_path, size_t out_cap);

int mtd_read_file_exact(
    const char *path,
    uint8_t *buf,
    size_t expected_len,
    char *errbuf,
    size_t errlen
);

int mtd_read_device(
    const char *mtd_path,
    uint8_t out_mtd0[MTD0_SIZE],
    int *is_char_out,
    char *errbuf,
    size_t errlen
);

int mtd_write_block4(
    const char *mtd_path,
    const uint8_t cur_mtd0[MTD0_SIZE],
    const uint8_t new_mtd0[MTD0_SIZE],
    int allow_rollback,
    int *rollback_attempted_out,
    int *rollback_succeeded_out,
    char *errbuf,
    size_t errlen
);

/* The res partition (mtd3): an 8 MiB NOR SquashFS holding the panel app. */
#define RES_SIZE 0x800000U

int mtd_resolve_res_path(const char *root_prefix, char *out_path, size_t out_cap);

/*
 * Replace the whole res partition with new_img (RES_SIZE bytes). Only erase
 * blocks that differ are erased and programmed. The result is read back; on
 * a mismatch the previous contents are written back from a locked copy.
 * Returns MTD_OK, MTD_ERR_PREFLIGHT (flash unchanged or restored) or
 * MTD_ERR_FLASH_CORRUPT.
 */
int mtd_write_res(const char *mtd_path, const uint8_t *new_img, char *errbuf, size_t errlen);

/* Opens mtd_path read-only and checks it is the 8 MiB NOR res partition
 * (or an 8 MiB test image). Returns 0 or -1 with errbuf set. */
int mtd_res_check(const char *mtd_path, char *errbuf, size_t errlen);

/* SHA-256 of the whole res partition, read from the device (or test image). */
int mtd_res_sha256_hex(const char *mtd_path, char out_hex[65]);

#endif /* TC002_MTD_H */
