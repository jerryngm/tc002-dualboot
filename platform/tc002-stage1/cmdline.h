#ifndef TC002_STAGE1_CMDLINE_H
#define TC002_STAGE1_CMDLINE_H

#include <stddef.h>

#define STAGE1_CMDLINE_MAX 1024

/*
 * Prefix an absolute path with TC002_ROOT in test builds (TC002_STAGE1_TEST).
 * In production builds, returns abs_path unchanged with zero env-var lookup.
 */
int stage1_path(char *out, size_t out_sz, const char *abs_path);

/* Exact whitespace-delimited token check (never substring). */
int cmdline_has_token(const char *cmdline, const char *token);

/*
 * Read /proc/cmdline (or override path) fail-closed.
 * Returns 0 on valid non-empty cmdline, -1 on open/read/empty/embedded-NUL error.
 */
int cmdline_read_file(const char *path, char *out, size_t out_sz);

/*
 * Check /proc/cmdline for softboot=1 fail-closed.
 * Returns:
 *   0  -> readable AND softboot=1 is NOT present (cmdline copied to cmdline_out)
 *   1  -> softboot=1 IS present (caller must fail_safe_exit)
 *  -1  -> unreadable/empty/invalid (caller must fail_safe_exit)
 */
int cmdline_check_softboot(const char *proc_cmdline_path,
                           char *cmdline_out, size_t cmdline_sz);

/*
 * Validate manifest.txt cmdline value.
 * Rejects empty strings, control characters (< 0x20 or >= 0x7f),
 * and any occurrence of: "--", "cmdlinepart.", "mtdparts=", "softboot=", "panic=".
 * Returns 0 if safe, -1 if rejected.
 */
int cmdline_validate_manifest(const char *manifest_cmdline);

/*
 * Extract dynamic mtdparts=... token from live /proc/cmdline (stopping before "--")
 * and idempotently append "ro" to every partition descriptor.
 * Returns 0 on success, -1 if mtdparts= is missing or malformed or buffer too small.
 */
int cmdline_extract_mtdparts_ro(const char *proc_cmdline,
                                char *out, size_t out_sz);

/*
 * Build enforced payload cmdline:
 *   "softboot=1 <mtdparts_ro> panic=5 tc002.attempt=<attempt> <manifest_cmdline>"
 * Validates manifest_cmdline and ensures final length < STAGE1_CMDLINE_MAX (1024).
 * Returns 0 on success, -1 on error.
 */
int cmdline_build_enforced(const char *proc_cmdline,
                           const char *manifest_cmdline,
                           unsigned int attempt,
                           char *out, size_t out_sz);

/* Write cmdline string to path with fsync. Returns 0 on success, -1 on error. */
int cmdline_write_file(const char *path, const char *cmdline);

#endif /* TC002_STAGE1_CMDLINE_H */
