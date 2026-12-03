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

#endif /* TC002_MTD_H */
