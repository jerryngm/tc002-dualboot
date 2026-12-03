#define _GNU_SOURCE
#include "manifest.h"

#include "cmdline.h"
#include "sha256.h"
#include "wdt.h"

#include <ctype.h>
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

#define MANIFEST_MAX_FILE_BYTES 16384U

static void set_err(char *err_out, size_t err_sz, const char *msg) {
    if (err_out && err_sz > 0) {
        snprintf(err_out, err_sz, "%s", msg ? msg : "unknown");
    }
}

static char *trim_ws(char *s) {
    while (*s == ' ' || *s == '\t' || *s == '\r' || *s == '\n') {
        s++;
    }
    size_t len = strlen(s);
    while (len > 0 && (s[len - 1] == ' ' || s[len - 1] == '\t' ||
                       s[len - 1] == '\r' || s[len - 1] == '\n')) {
        s[--len] = '\0';
    }
    return s;
}

static int read_text_file(const char *path, char **buf_out, size_t *len_out) {
    int fd = open(path, O_RDONLY);
    if (fd < 0) {
        return -1;
    }
    struct stat st;
    if (fstat(fd, &st) != 0 || !S_ISREG(st.st_mode) ||
        st.st_size < 0 || (size_t)st.st_size > MANIFEST_MAX_FILE_BYTES) {
        close(fd);
        return -1;
    }
    size_t sz = (size_t)st.st_size;
    char *buf = malloc(sz + 1);
    if (!buf) {
        close(fd);
        return -1;
    }
    size_t got = 0;
    while (got < sz) {
        ssize_t n = read(fd, buf + got, sz - got);
        if (n < 0) {
            if (errno == EINTR) {
                continue;
            }
            free(buf);
            close(fd);
            return -1;
        }
        if (n == 0) {
            free(buf);
            close(fd);
            return -1;
        }
        got += (size_t)n;
    }
    close(fd);
    if (sz > 0 && memchr(buf, '\0', sz) != NULL) {
        free(buf);
        return -1;
    }
    buf[sz] = '\0';
    *buf_out = buf;
    *len_out = sz;
    return 0;
}

int manifest_validate_relpath(const char *path) {
    if (!path || path[0] == '\0') {
        return -1;
    }
    size_t len = strlen(path);
    if (len >= MANIFEST_PATH_MAX) {
        return -1;
    }
    if (path[0] == '/' || path[len - 1] == '/') {
        return -1;
    }
    if (strstr(path, "..") != NULL || strstr(path, "//") != NULL) {
        return -1;
    }

    const char *seg_start = path;
    for (size_t i = 0; i <= len; i++) {
        char c = path[i];
        if (c == '/' || c == '\0') {
            size_t seg_len = (size_t)((path + i) - seg_start);
            if (seg_len == 0) {
                return -1;
            }
            if ((seg_len == 1 && seg_start[0] == '.') ||
                (seg_len == 2 && seg_start[0] == '.' && seg_start[1] == '.')) {
                return -1;
            }
            seg_start = path + i + 1;
            continue;
        }
        int ok = (c >= 'A' && c <= 'Z') ||
                 (c >= 'a' && c <= 'z') ||
                 (c >= '0' && c <= '9') ||
                 c == '.' || c == '_' || c == '-';
        if (!ok) {
            return -1;
        }
    }
    return 0;
}

static int validate_payload_name(const char *s) {
    if (!s || s[0] == '\0') {
        return -1;
    }
    size_t len = strlen(s);
    if (len >= MANIFEST_PAYLOAD_MAX) {
        return -1;
    }
    for (size_t i = 0; i < len; i++) {
        char c = s[i];
        int ok = (c >= 'A' && c <= 'Z') ||
                 (c >= 'a' && c <= 'z') ||
                 (c >= '0' && c <= '9') ||
                 c == '.' || c == '_' || c == '-';
        if (!ok) {
            return -1;
        }
    }
    return 0;
}

static int parse_hex_u32(const char *s, uint32_t *out) {
    if (!s || s[0] != '0' || (s[1] != 'x' && s[1] != 'X') || s[2] == '\0') {
        return -1;
    }
    for (const char *p = s + 2; *p != '\0'; p++) {
        if (!isxdigit((unsigned char)*p)) {
            return -1;
        }
    }
    errno = 0;
    char *end = NULL;
    unsigned long v = strtoul(s, &end, 16);
    if (errno != 0 || !end || *end != '\0' || v > 0xFFFFFFFFUL) {
        return -1;
    }
    *out = (uint32_t)v;
    return 0;
}

static int parse_dec_int(const char *s, int *out) {
    if (!s || s[0] == '\0') {
        return -1;
    }
    const char *p = s;
    if (*p == '-' || *p == '+') {
        p++;
    }
    if (*p == '\0') {
        return -1;
    }
    while (*p != '\0') {
        if (!isdigit((unsigned char)*p)) {
            return -1;
        }
        p++;
    }
    errno = 0;
    char *end = NULL;
    long v = strtol(s, &end, 10);
    if (errno != 0 || !end || *end != '\0' || v < INT_MIN || v > INT_MAX) {
        return -1;
    }
    *out = (int)v;
    return 0;
}

int manifest_parse_file(const char *manifest_path,
                        stage1_manifest_t *out,
                        char *err_out, size_t err_sz) {
    if (!manifest_path || !out) {
        set_err(err_out, err_sz, "null args");
        return -1;
    }

    memset(out, 0, sizeof(*out));
    out->kernel_addr = DEFAULT_KERNEL_ADDR;
    out->dtb_addr = DEFAULT_DTB_ADDR;
    out->initrd_addr = DEFAULT_INITRD_ADDR;
    out->wdt = WDT_DEFAULT_SEC;
    out->max_attempts = DEFAULT_MAX_ATTEMPTS;

    char *buf = NULL;
    size_t len = 0;
    if (read_text_file(manifest_path, &buf, &len) != 0) {
        set_err(err_out, err_sz, "manifest unreadable");
        return -1;
    }

    unsigned int seen = 0;
    enum {
        SEEN_FORMAT        = 1U << 0,
        SEEN_PAYLOAD       = 1U << 1,
        SEEN_KERNEL        = 1U << 2,
        SEEN_KERNEL_SHA256 = 1U << 3,
        SEEN_DTB           = 1U << 4,
        SEEN_DTB_SHA256    = 1U << 5,
        SEEN_INITRD        = 1U << 6,
        SEEN_INITRD_SHA256 = 1U << 7,
        SEEN_LOADER        = 1U << 8,
        SEEN_LOADER_SHA256 = 1U << 9,
        SEEN_KERNEL_ADDR   = 1U << 10,
        SEEN_DTB_ADDR      = 1U << 11,
        SEEN_INITRD_ADDR   = 1U << 12,
        SEEN_CMDLINE       = 1U << 13,
        SEEN_WDT           = 1U << 14,
        SEEN_MAX_ATTEMPTS  = 1U << 15
    };

    char *p = buf;
    int rc = 0;
    while (*p != '\0') {
        char *eol = strchr(p, '\n');
        if (eol) {
            *eol = '\0';
        }
        /* Strip trailing \r */
        size_t llen = strlen(p);
        while (llen > 0 && p[llen - 1] == '\r') {
            p[--llen] = '\0';
        }

        char *line = trim_ws(p);
        if (line[0] == '\0' || line[0] == '#') {
            if (!eol) break;
            p = eol + 1;
            continue;
        }

        char *eq = strchr(line, '=');
        if (!eq || eq == line) {
            set_err(err_out, err_sz, "malformed line without '='");
            rc = -1;
            break;
        }
        *eq = '\0';
        char *key = trim_ws(line);
        char *val = trim_ws(eq + 1);

        if (strcmp(key, "format") == 0) {
            if (seen & SEEN_FORMAT) { set_err(err_out, err_sz, "duplicate format"); rc = -1; break; }
            seen |= SEEN_FORMAT;
            int fmt = 0;
            if (parse_dec_int(val, &fmt) != 0 || fmt != 1) {
                set_err(err_out, err_sz, "unsupported format");
                rc = -1;
                break;
            }
            out->format = fmt;
        } else if (strcmp(key, "payload") == 0) {
            if (seen & SEEN_PAYLOAD) { set_err(err_out, err_sz, "duplicate payload"); rc = -1; break; }
            seen |= SEEN_PAYLOAD;
            if (validate_payload_name(val) != 0) {
                set_err(err_out, err_sz, "invalid payload");
                rc = -1;
                break;
            }
            snprintf(out->payload, sizeof(out->payload), "%s", val);
        } else if (strcmp(key, "kernel") == 0) {
            if (seen & SEEN_KERNEL) { set_err(err_out, err_sz, "duplicate kernel"); rc = -1; break; }
            seen |= SEEN_KERNEL;
            if (manifest_validate_relpath(val) != 0) {
                set_err(err_out, err_sz, "invalid kernel path");
                rc = -1;
                break;
            }
            snprintf(out->kernel, sizeof(out->kernel), "%s", val);
        } else if (strcmp(key, "kernel_sha256") == 0) {
            if (seen & SEEN_KERNEL_SHA256) { set_err(err_out, err_sz, "duplicate kernel_sha256"); rc = -1; break; }
            seen |= SEEN_KERNEL_SHA256;
            if (sha256_normalize_hex(val, out->kernel_sha256) != 0) {
                set_err(err_out, err_sz, "invalid kernel_sha256");
                rc = -1;
                break;
            }
        } else if (strcmp(key, "dtb") == 0) {
            if (seen & SEEN_DTB) { set_err(err_out, err_sz, "duplicate dtb"); rc = -1; break; }
            seen |= SEEN_DTB;
            if (val[0] != '\0') {
                if (manifest_validate_relpath(val) != 0) {
                    set_err(err_out, err_sz, "invalid dtb path");
                    rc = -1;
                    break;
                }
                snprintf(out->dtb, sizeof(out->dtb), "%s", val);
            }
        } else if (strcmp(key, "dtb_sha256") == 0) {
            if (seen & SEEN_DTB_SHA256) { set_err(err_out, err_sz, "duplicate dtb_sha256"); rc = -1; break; }
            seen |= SEEN_DTB_SHA256;
            if (val[0] != '\0') {
                if (sha256_normalize_hex(val, out->dtb_sha256) != 0) {
                    set_err(err_out, err_sz, "invalid dtb_sha256");
                    rc = -1;
                    break;
                }
            }
        } else if (strcmp(key, "initrd") == 0) {
            if (seen & SEEN_INITRD) { set_err(err_out, err_sz, "duplicate initrd"); rc = -1; break; }
            seen |= SEEN_INITRD;
            if (val[0] != '\0') {
                if (manifest_validate_relpath(val) != 0) {
                    set_err(err_out, err_sz, "invalid initrd path");
                    rc = -1;
                    break;
                }
                snprintf(out->initrd, sizeof(out->initrd), "%s", val);
            }
        } else if (strcmp(key, "initrd_sha256") == 0) {
            if (seen & SEEN_INITRD_SHA256) { set_err(err_out, err_sz, "duplicate initrd_sha256"); rc = -1; break; }
            seen |= SEEN_INITRD_SHA256;
            if (val[0] != '\0') {
                if (sha256_normalize_hex(val, out->initrd_sha256) != 0) {
                    set_err(err_out, err_sz, "invalid initrd_sha256");
                    rc = -1;
                    break;
                }
            }
        } else if (strcmp(key, "loader") == 0) {
            if (seen & SEEN_LOADER) { set_err(err_out, err_sz, "duplicate loader"); rc = -1; break; }
            seen |= SEEN_LOADER;
            if (manifest_validate_relpath(val) != 0) {
                set_err(err_out, err_sz, "invalid loader path");
                rc = -1;
                break;
            }
            snprintf(out->loader, sizeof(out->loader), "%s", val);
        } else if (strcmp(key, "loader_sha256") == 0) {
            if (seen & SEEN_LOADER_SHA256) { set_err(err_out, err_sz, "duplicate loader_sha256"); rc = -1; break; }
            seen |= SEEN_LOADER_SHA256;
            if (sha256_normalize_hex(val, out->loader_sha256) != 0) {
                set_err(err_out, err_sz, "invalid loader_sha256");
                rc = -1;
                break;
            }
        } else if (strcmp(key, "kernel_addr") == 0) {
            if (seen & SEEN_KERNEL_ADDR) { set_err(err_out, err_sz, "duplicate kernel_addr"); rc = -1; break; }
            seen |= SEEN_KERNEL_ADDR;
            if (val[0] != '\0' && parse_hex_u32(val, &out->kernel_addr) != 0) {
                set_err(err_out, err_sz, "invalid kernel_addr");
                rc = -1;
                break;
            }
        } else if (strcmp(key, "dtb_addr") == 0) {
            if (seen & SEEN_DTB_ADDR) { set_err(err_out, err_sz, "duplicate dtb_addr"); rc = -1; break; }
            seen |= SEEN_DTB_ADDR;
            if (val[0] != '\0' && parse_hex_u32(val, &out->dtb_addr) != 0) {
                set_err(err_out, err_sz, "invalid dtb_addr");
                rc = -1;
                break;
            }
        } else if (strcmp(key, "initrd_addr") == 0) {
            if (seen & SEEN_INITRD_ADDR) { set_err(err_out, err_sz, "duplicate initrd_addr"); rc = -1; break; }
            seen |= SEEN_INITRD_ADDR;
            if (val[0] != '\0' && parse_hex_u32(val, &out->initrd_addr) != 0) {
                set_err(err_out, err_sz, "invalid initrd_addr");
                rc = -1;
                break;
            }
        } else if (strcmp(key, "cmdline") == 0) {
            if (seen & SEEN_CMDLINE) { set_err(err_out, err_sz, "duplicate cmdline"); rc = -1; break; }
            seen |= SEEN_CMDLINE;
            if (strlen(val) >= sizeof(out->cmdline) || cmdline_validate_manifest(val) != 0) {
                set_err(err_out, err_sz, "invalid or unsafe cmdline");
                rc = -1;
                break;
            }
            snprintf(out->cmdline, sizeof(out->cmdline), "%s", val);
        } else if (strcmp(key, "wdt") == 0) {
            if (seen & SEEN_WDT) { set_err(err_out, err_sz, "duplicate wdt"); rc = -1; break; }
            seen |= SEEN_WDT;
            if (val[0] != '\0') {
                int w = 0;
                if (parse_dec_int(val, &w) != 0) {
                    set_err(err_out, err_sz, "invalid wdt");
                    rc = -1;
                    break;
                }
                out->wdt = wdt_clamp_sec(w);
            }
        } else if (strcmp(key, "max_attempts") == 0) {
            if (seen & SEEN_MAX_ATTEMPTS) { set_err(err_out, err_sz, "duplicate max_attempts"); rc = -1; break; }
            seen |= SEEN_MAX_ATTEMPTS;
            if (val[0] != '\0') {
                int ma = 0;
                if (parse_dec_int(val, &ma) != 0 || ma < 1 || ma > 100) {
                    set_err(err_out, err_sz, "invalid max_attempts");
                    rc = -1;
                    break;
                }
                out->max_attempts = ma;
            }
        }

        if (!eol) {
            break;
        }
        p = eol + 1;
    }

    free(buf);
    if (rc != 0) {
        return -1;
    }

    const unsigned int required = SEEN_FORMAT | SEEN_PAYLOAD | SEEN_KERNEL |
                                  SEEN_KERNEL_SHA256 | SEEN_LOADER |
                                  SEEN_LOADER_SHA256 | SEEN_CMDLINE;
    if ((seen & required) != required) {
        set_err(err_out, err_sz, "missing required field");
        return -1;
    }

    if (out->dtb[0] != '\0' && out->dtb_sha256[0] == '\0') {
        set_err(err_out, err_sz, "dtb specified without dtb_sha256");
        return -1;
    }
    if (out->initrd[0] != '\0' && out->initrd_sha256[0] == '\0') {
        set_err(err_out, err_sz, "initrd specified without initrd_sha256");
        return -1;
    }

    return 0;
}

int manifest_check_loader_compat(const char *compat_path,
                                 const char *uname_version) {
    if (!compat_path || !uname_version || uname_version[0] == '\0') {
        return -1;
    }

    /* Trim uname_version copy */
    char want[256];
    snprintf(want, sizeof(want), "%s", uname_version);
    char *want_trimmed = trim_ws(want);
    if (want_trimmed[0] == '\0') {
        return -1;
    }

    char *buf = NULL;
    size_t len = 0;
    if (read_text_file(compat_path, &buf, &len) != 0) {
        return -1;
    }

    int matched = 0;
    char *p = buf;
    while (*p != '\0') {
        char *eol = strchr(p, '\n');
        if (eol) {
            *eol = '\0';
        }
        /* Verbatim trimmed-line match: NEVER strip '#' comment lines */
        char *line = trim_ws(p);
        if (line[0] != '\0' && strcmp(line, want_trimmed) == 0) {
            matched = 1;
            break;
        }
        if (!eol) {
            break;
        }
        p = eol + 1;
    }

    free(buf);
    return matched;
}
