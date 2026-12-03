#ifndef TC002_STAGE1_MANIFEST_H
#define TC002_STAGE1_MANIFEST_H

#include <stddef.h>
#include <stdint.h>

#define MANIFEST_PATH_MAX    200
#define MANIFEST_PAYLOAD_MAX 64
#define MANIFEST_CMDLINE_MAX 768

#define DEFAULT_KERNEL_ADDR  0x20008000U
#define DEFAULT_DTB_ADDR     0x21f00000U
#define DEFAULT_INITRD_ADDR  0x22000000U
#define DEFAULT_MAX_ATTEMPTS 2

typedef struct {
    int format;
    char payload[MANIFEST_PAYLOAD_MAX];
    char kernel[MANIFEST_PATH_MAX];
    char kernel_sha256[65];
    char dtb[MANIFEST_PATH_MAX];
    char dtb_sha256[65];
    char initrd[MANIFEST_PATH_MAX];
    char initrd_sha256[65];
    char loader[MANIFEST_PATH_MAX];
    char loader_sha256[65];
    uint32_t kernel_addr;
    uint32_t dtb_addr;
    uint32_t initrd_addr;
    char cmdline[MANIFEST_CMDLINE_MAX];
    int wdt;
    int max_attempts;
} stage1_manifest_t;

/*
 * Validate relative path under tc002boot/.
 * Must be non-empty, < MANIFEST_PATH_MAX, match strictly [A-Za-z0-9._/-],
 * with no leading/trailing '/', no "//", no "." segment, and no "..".
 */
int manifest_validate_relpath(const char *path);

/*
 * Parse and validate tc002boot/manifest.txt.
 * Returns 0 on success, -1 on error (writes short reason into err_out if non-NULL).
 */
int manifest_parse_file(const char *manifest_path,
                        stage1_manifest_t *out,
                        char *err_out, size_t err_sz);

/*
 * Check running uname().version against tc002boot/loader/loader.compat.
 * Uses verbatim trimmed-line matching WITHOUT stripping '#' lines
 * (stock #1624 starts with '#': "#1624 SMP PREEMPT Wed May 27 13:08:02 UTC 2026").
 * Returns:
 *   1 -> exact match found
 *   0 -> no match found
 *  -1 -> file unreadable / invalid
 */
int manifest_check_loader_compat(const char *compat_path,
                                 const char *uname_version);

#endif /* TC002_STAGE1_MANIFEST_H */
