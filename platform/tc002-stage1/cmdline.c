#define _GNU_SOURCE
#include "cmdline.h"

#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

static int is_ascii_ws(char c) {
    return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f';
}

int stage1_path(char *out, size_t out_sz, const char *abs_path) {
    if (!out || out_sz == 0 || !abs_path || abs_path[0] != '/') {
        return -1;
    }
#ifdef TC002_STAGE1_TEST
    const char *root = getenv("TC002_ROOT");
    if (root && root[0] != '\0') {
        size_t rlen = strlen(root);
        while (rlen > 1 && root[rlen - 1] == '/') {
            rlen--;
        }
        int n;
        if (rlen == 1 && root[0] == '/') {
            n = snprintf(out, out_sz, "%s", abs_path);
        } else {
            n = snprintf(out, out_sz, "%.*s%s", (int)rlen, root, abs_path);
        }
        return (n < 0 || (size_t)n >= out_sz) ? -1 : 0;
    }
#endif
    int n = snprintf(out, out_sz, "%s", abs_path);
    return (n < 0 || (size_t)n >= out_sz) ? -1 : 0;
}

int cmdline_has_token(const char *cmdline, const char *token) {
    if (!cmdline || !token || token[0] == '\0') {
        return 0;
    }
    size_t tlen = strlen(token);
    const char *p = cmdline;
    while (*p != '\0') {
        while (*p != '\0' && is_ascii_ws(*p)) {
            p++;
        }
        if (*p == '\0') {
            break;
        }
        const char *start = p;
        while (*p != '\0' && !is_ascii_ws(*p)) {
            p++;
        }
        size_t len = (size_t)(p - start);
        if (len == tlen && memcmp(start, token, tlen) == 0) {
            return 1;
        }
    }
    return 0;
}

int cmdline_read_file(const char *path, char *out, size_t out_sz) {
    if (!path || !out || out_sz < 2) {
        return -1;
    }
    int fd = open(path, O_RDONLY);
    if (fd < 0) {
        return -1;
    }

    size_t total = 0;
    for (;;) {
        if (total >= out_sz - 1) {
            /* Check if there is more data -> fail closed on truncation */
            char extra = 0;
            ssize_t en = read(fd, &extra, 1);
            if (en < 0 && errno == EINTR) {
                continue;
            }
            if (en != 0) {
                close(fd);
                return -1;
            }
            break;
        }
        ssize_t n = read(fd, out + total, (out_sz - 1) - total);
        if (n < 0) {
            if (errno == EINTR) {
                continue;
            }
            close(fd);
            return -1;
        }
        if (n == 0) {
            break;
        }
        total += (size_t)n;
    }
    close(fd);

    if (total == 0) {
        return -1;
    }
    /* Reject embedded NUL bytes */
    if (memchr(out, '\0', total) != NULL) {
        return -1;
    }

    while (total > 0 && (out[total - 1] == '\n' || out[total - 1] == '\r')) {
        total--;
    }
    out[total] = '\0';
    return (total > 0) ? 0 : -1;
}

int cmdline_check_softboot(const char *proc_cmdline_path,
                           char *cmdline_out, size_t cmdline_sz) {
    if (cmdline_read_file(proc_cmdline_path, cmdline_out, cmdline_sz) != 0) {
        return -1;
    }
    if (cmdline_has_token(cmdline_out, "softboot=1")) {
        return 1;
    }
    return 0;
}

int cmdline_validate_manifest(const char *manifest_cmdline) {
    if (!manifest_cmdline) {
        return -1;
    }
    int has_non_space = 0;
    for (const char *p = manifest_cmdline; *p != '\0'; p++) {
        unsigned char c = (unsigned char)*p;
        if (c < 0x20 || c >= 0x7f) {
            return -1;
        }
        if (c != ' ') {
            has_non_space = 1;
        }
    }
    if (!has_non_space) {
        return -1;
    }

    static const char *const forbidden[] = {
        "--",
        "cmdlinepart.",
        "mtdparts=",
        "softboot=",
        "panic="
    };
    for (size_t i = 0; i < sizeof(forbidden) / sizeof(forbidden[0]); i++) {
        if (strstr(manifest_cmdline, forbidden[i]) != NULL) {
            return -1;
        }
    }
    return 0;
}

static int append_bytes(char *dst, size_t dst_sz, size_t *pos,
                        const char *src, size_t len) {
    if (*pos + len >= dst_sz) {
        return -1;
    }
    memcpy(dst + *pos, src, len);
    *pos += len;
    dst[*pos] = '\0';
    return 0;
}

/*
 * Rewrite one partition descriptor so it carries "ro" idempotently.
 * Linux drivers/mtd/cmdlinepart.c parses flags in order: optional "ro", then optional "lk".
 */
static int rewrite_partdef_ro(const char *part, size_t plen,
                              char *dst, size_t dst_sz, size_t *pos) {
    if (plen == 0) {
        return -1;
    }

    /* Find where the flag suffix starts: after ')' if named, else trailing ro/lk */
    const char *rparen = NULL;
    for (size_t i = 0; i < plen; i++) {
        if (part[i] == ')') {
            rparen = part + i;
        }
    }

    if (rparen != NULL) {
        const char *flags = rparen + 1;
        size_t flen = (size_t)((part + plen) - flags);
        /* Already has "ro" (e.g. "ro", "rolk", "lkro") -> idempotent */
        if ((flen == 2 && memcmp(flags, "ro", 2) == 0) ||
            (flen == 4 && (memcmp(flags, "rolk", 4) == 0 || memcmp(flags, "lkro", 4) == 0))) {
            return append_bytes(dst, dst_sz, pos, part, plen);
        }
        /* Has "lk" only -> insert "ro" before "lk" */
        if (flen == 2 && memcmp(flags, "lk", 2) == 0) {
            size_t base_len = (size_t)(flags - part);
            if (append_bytes(dst, dst_sz, pos, part, base_len) != 0) return -1;
            if (append_bytes(dst, dst_sz, pos, "rolk", 4) != 0) return -1;
            return 0;
        }
        /* Normal case: no flags after ')' -> append "ro" */
        if (flen == 0) {
            if (append_bytes(dst, dst_sz, pos, part, plen) != 0) return -1;
            return append_bytes(dst, dst_sz, pos, "ro", 2);
        }
        /* Unexpected trailing flag string; append "ro" only if not ending in "ro" */
        if (flen >= 2 && memcmp(part + plen - 2, "ro", 2) == 0) {
            return append_bytes(dst, dst_sz, pos, part, plen);
        }
        if (append_bytes(dst, dst_sz, pos, part, plen) != 0) return -1;
        return append_bytes(dst, dst_sz, pos, "ro", 2);
    }

    /* Unnamed partition descriptor (e.g. "0x50000" or "-" or "0x50000ro" or "0x50000lk") */
    if (plen >= 2 && memcmp(part + plen - 2, "ro", 2) == 0) {
        return append_bytes(dst, dst_sz, pos, part, plen);
    }
    if (plen >= 4 && memcmp(part + plen - 4, "rolk", 4) == 0) {
        return append_bytes(dst, dst_sz, pos, part, plen);
    }
    if (plen >= 2 && memcmp(part + plen - 2, "lk", 2) == 0) {
        if (append_bytes(dst, dst_sz, pos, part, plen - 2) != 0) return -1;
        return append_bytes(dst, dst_sz, pos, "rolk", 4);
    }
    if (append_bytes(dst, dst_sz, pos, part, plen) != 0) return -1;
    return append_bytes(dst, dst_sz, pos, "ro", 2);
}

int cmdline_extract_mtdparts_ro(const char *proc_cmdline,
                                char *out, size_t out_sz) {
    if (!proc_cmdline || !out || out_sz < 16) {
        return -1;
    }

    /* Find whitespace-delimited mtdparts=... token strictly before any "--" token */
    const char *tok_start = NULL;
    size_t tok_len = 0;

    const char *p = proc_cmdline;
    while (*p != '\0') {
        while (*p != '\0' && is_ascii_ws(*p)) {
            p++;
        }
        if (*p == '\0') {
            break;
        }
        const char *s = p;
        while (*p != '\0' && !is_ascii_ws(*p)) {
            p++;
        }
        size_t len = (size_t)(p - s);
        if (len == 2 && memcmp(s, "--", 2) == 0) {
            break;
        }
        if (len > 9 && memcmp(s, "mtdparts=", 9) == 0) {
            tok_start = s + 9;
            tok_len = len - 9;
            break;
        }
    }

    if (!tok_start || tok_len == 0) {
        return -1;
    }

    size_t pos = 0;
    out[0] = '\0';
    if (append_bytes(out, out_sz, &pos, "mtdparts=", 9) != 0) {
        return -1;
    }

    const char *cur = tok_start;
    const char *end = tok_start + tok_len;
    int mtddef_count = 0;

    while (cur < end) {
        const char *semi = memchr(cur, ';', (size_t)(end - cur));
        const char *def_end = semi ? semi : end;

        if (mtddef_count > 0) {
            if (append_bytes(out, out_sz, &pos, ";", 1) != 0) {
                return -1;
            }
        }

        const char *colon = memchr(cur, ':', (size_t)(def_end - cur));
        if (!colon || colon == cur || colon + 1 >= def_end) {
            return -1;
        }

        /* Copy "<mtd-id>:" */
        if (append_bytes(out, out_sz, &pos, cur, (size_t)(colon - cur + 1)) != 0) {
            return -1;
        }

        /* Process comma-separated partition descriptors */
        const char *pcur = colon + 1;
        int part_count = 0;
        while (pcur < def_end) {
            const char *comma = memchr(pcur, ',', (size_t)(def_end - pcur));
            const char *pend = comma ? comma : def_end;

            if (part_count > 0) {
                if (append_bytes(out, out_sz, &pos, ",", 1) != 0) {
                    return -1;
                }
            }
            if (rewrite_partdef_ro(pcur, (size_t)(pend - pcur), out, out_sz, &pos) != 0) {
                return -1;
            }
            part_count++;

            if (!comma) {
                break;
            }
            pcur = comma + 1;
            if (pcur == def_end) {
                /* Trailing comma is malformed */
                return -1;
            }
        }

        if (part_count == 0) {
            return -1;
        }
        mtddef_count++;

        if (!semi) {
            break;
        }
        cur = semi + 1;
        if (cur == end) {
            return -1;
        }
    }

    return (mtddef_count > 0) ? 0 : -1;
}

int cmdline_build_enforced(const char *proc_cmdline,
                           const char *manifest_cmdline,
                           unsigned int attempt,
                           char *out, size_t out_sz) {
    if (!proc_cmdline || !manifest_cmdline || !out || out_sz == 0) {
        return -1;
    }
    if (cmdline_validate_manifest(manifest_cmdline) != 0) {
        return -1;
    }

    char mtdparts_ro[512];
    if (cmdline_extract_mtdparts_ro(proc_cmdline, mtdparts_ro, sizeof(mtdparts_ro)) != 0) {
        return -1;
    }

    /* Trim leading/trailing spaces on manifest_cmdline */
    const char *mstart = manifest_cmdline;
    while (*mstart == ' ') {
        mstart++;
    }
    size_t mlen = strlen(mstart);
    while (mlen > 0 && mstart[mlen - 1] == ' ') {
        mlen--;
    }
    if (mlen == 0) {
        return -1;
    }

    size_t limit = out_sz < STAGE1_CMDLINE_MAX ? out_sz : STAGE1_CMDLINE_MAX;
    int n = snprintf(out, limit, "softboot=1 %s panic=5 tc002.attempt=%u %.*s",
                     mtdparts_ro, attempt, (int)mlen, mstart);
    if (n < 0 || (size_t)n >= limit) {
        return -1;
    }
    return 0;
}

int cmdline_write_file(const char *path, const char *cmdline) {
    if (!path || !cmdline) {
        return -1;
    }
    size_t len = strlen(cmdline);
    if (len == 0 || len >= STAGE1_CMDLINE_MAX) {
        return -1;
    }

    int fd = open(path, O_WRONLY | O_CREAT | O_TRUNC, 0644);
    if (fd < 0) {
        return -1;
    }
    size_t done = 0;
    while (done < len) {
        ssize_t w = write(fd, cmdline + done, len - done);
        if (w < 0) {
            if (errno == EINTR) {
                continue;
            }
            close(fd);
            return -1;
        }
        if (w == 0) {
            close(fd);
            return -1;
        }
        done += (size_t)w;
    }
    if (fsync(fd) != 0) {
        close(fd);
        return -1;
    }
    close(fd);
    return 0;
}
