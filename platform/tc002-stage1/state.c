#define _GNU_SOURCE
#include "state.h"

#include "cmdline.h"

#include <ctype.h>
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

#define LOG_BUF_CAP 4096U

static char g_log_buf[LOG_BUF_CAP];
static size_t g_log_len = 0;

static int write_all_fd(int fd, const char *buf, size_t len) {
    size_t done = 0;
    while (done < len) {
        ssize_t w = write(fd, buf + done, len - done);
        if (w < 0) {
            if (errno == EINTR) {
                continue;
            }
            return -1;
        }
        if (w == 0) {
            errno = EIO;
            return -1;
        }
        done += (size_t)w;
    }
    return 0;
}

static int fsync_dir_path(const char *dir_path) {
    int dfd = open(dir_path, O_RDONLY | O_DIRECTORY);
    if (dfd < 0) {
        return -1;
    }
    int rc = fsync(dfd);
    int saved = errno;
    close(dfd);
    if (rc != 0 && (saved == EINVAL || saved == EROFS || saved == EBADF)) {
        /* Some virtual/host filesystems disallow fsync on directory fd */
        return 0;
    }
    errno = saved;
    return rc;
}

static void write_kmsg_line(const char *prefix, const char *msg, size_t msg_len) {
    char kmsg_path[256];
    if (stage1_path(kmsg_path, sizeof(kmsg_path), "/dev/kmsg") != 0) {
        return;
    }
    int fd = open(kmsg_path, O_WRONLY | O_APPEND);
    if (fd < 0) {
        return;
    }
    char line[320];
    int n = snprintf(line, sizeof(line), "%s%.*s", prefix, (int)msg_len, msg);
    if (n > 0) {
        size_t len = (size_t)n < sizeof(line) ? (size_t)n : sizeof(line) - 1;
        (void)write_all_fd(fd, line, len);
    }
    close(fd);
}

void stage1_log_reset(void) {
    g_log_len = 0;
    g_log_buf[0] = '\0';
}

void stage1_logf(const char *fmt, ...) {
    char tmp[256];
    va_list ap;
    va_start(ap, fmt);
    int n = vsnprintf(tmp, sizeof(tmp), fmt, ap);
    va_end(ap);
    if (n <= 0) {
        return;
    }
    size_t len = (size_t)n < sizeof(tmp) ? (size_t)n : sizeof(tmp) - 1;

    if (g_log_len + len < sizeof(g_log_buf)) {
        memcpy(g_log_buf + g_log_len, tmp, len);
        g_log_len += len;
        g_log_buf[g_log_len] = '\0';
    } else if (g_log_len + 1 < sizeof(g_log_buf)) {
        size_t rem = sizeof(g_log_buf) - 1 - g_log_len;
        memcpy(g_log_buf + g_log_len, tmp, rem);
        g_log_len += rem;
        g_log_buf[g_log_len] = '\0';
    }

    write_kmsg_line("<6>tc002-stage1: ", tmp, len);
}

void stage1_kmsg_only(const char *fmt, ...) {
    char tmp[256];
    va_list ap;
    va_start(ap, fmt);
    int n = vsnprintf(tmp, sizeof(tmp), fmt, ap);
    va_end(ap);
    if (n <= 0) {
        return;
    }
    size_t len = (size_t)n < sizeof(tmp) ? (size_t)n : sizeof(tmp) - 1;
    write_kmsg_line("<2>tc002-stage1: ", tmp, len);
}

int state_flush_log(const char *tc002boot_dir) {
    if (!tc002boot_dir || g_log_len == 0) {
        return 0;
    }

    char logs_dir[320];
    int n = snprintf(logs_dir, sizeof(logs_dir), "%s/logs", tc002boot_dir);
    if (n < 0 || (size_t)n >= sizeof(logs_dir)) {
        return -1;
    }
    if (mkdir(logs_dir, 0755) != 0 && errno != EEXIST) {
        return -1;
    }

    char log_path[352];
    n = snprintf(log_path, sizeof(log_path), "%s/stage1.log", logs_dir);
    if (n < 0 || (size_t)n >= sizeof(log_path)) {
        return -1;
    }

    int fd = open(log_path, O_WRONLY | O_CREAT | O_TRUNC, 0644);
    if (fd < 0) {
        return -1;
    }
    int rc = write_all_fd(fd, g_log_buf, g_log_len);
    if (rc == 0) {
        rc = fsync(fd);
    }
    close(fd);
    if (rc != 0) {
        return -1;
    }
    (void)fsync_dir_path(logs_dir);
    return 0;
}

static char *trim_line(char *s) {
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

int state_read(const char *tc002boot_dir, stage1_state_t *out) {
    if (!tc002boot_dir || !out) {
        return -1;
    }
    memset(out, 0, sizeof(*out));
    out->attempts = 0;

    char path[320];
    int n = snprintf(path, sizeof(path), "%s/state.txt", tc002boot_dir);
    if (n < 0 || (size_t)n >= sizeof(path)) {
        return -1;
    }

    int fd = open(path, O_RDONLY);
    if (fd < 0) {
        if (errno == ENOENT) {
            return 0;
        }
        return -1;
    }

    char buf[512];
    size_t total = 0;
    for (;;) {
        if (total >= sizeof(buf) - 1) {
            break;
        }
        ssize_t r = read(fd, buf + total, (sizeof(buf) - 1) - total);
        if (r < 0) {
            if (errno == EINTR) continue;
            close(fd);
            return -1;
        }
        if (r == 0) {
            break;
        }
        total += (size_t)r;
    }
    close(fd);

    if (total > 0 && memchr(buf, '\0', total) != NULL) {
        return -1;
    }
    buf[total] = '\0';

    char *p = buf;
    while (*p != '\0') {
        char *eol = strchr(p, '\n');
        if (eol) {
            *eol = '\0';
        }
        char *line = trim_line(p);
        if (line[0] != '\0' && line[0] != '#') {
            char *eq = strchr(line, '=');
            if (eq && eq != line) {
                *eq = '\0';
                char *key = trim_line(line);
                char *val = trim_line(eq + 1);
                if (strcmp(key, "attempts") == 0) {
                    if (val[0] == '\0') {
                        return -1;
                    }
                    for (const char *c = val; *c != '\0'; c++) {
                        if (!isdigit((unsigned char)*c)) {
                            return -1;
                        }
                    }
                    errno = 0;
                    char *end = NULL;
                    long v = strtol(val, &end, 10);
                    if (errno != 0 || !end || *end != '\0' || v < 0 || v > 10000) {
                        return -1;
                    }
                    out->attempts = (int)v;
                } else if (strcmp(key, "last") == 0) {
                    snprintf(out->last, sizeof(out->last), "%s", val);
                }
            }
        }
        if (!eol) {
            break;
        }
        p = eol + 1;
    }

    return 0;
}

int state_write_durable(const char *tc002boot_dir, int attempts, const char *last) {
    if (!tc002boot_dir || !last || attempts < 0) {
        return -1;
    }

    char tmp_path[336];
    char final_path[320];
    int n1 = snprintf(tmp_path, sizeof(tmp_path), "%s/state.txt.tmp", tc002boot_dir);
    int n2 = snprintf(final_path, sizeof(final_path), "%s/state.txt", tc002boot_dir);
    if (n1 < 0 || (size_t)n1 >= sizeof(tmp_path) ||
        n2 < 0 || (size_t)n2 >= sizeof(final_path)) {
        return -1;
    }

    char content[128];
    int clen = snprintf(content, sizeof(content), "attempts=%d\nlast=%s\n", attempts, last);
    if (clen <= 0 || (size_t)clen >= sizeof(content)) {
        return -1;
    }

    int fd = open(tmp_path, O_WRONLY | O_CREAT | O_TRUNC, 0644);
    if (fd < 0) {
        return -1;
    }
    if (write_all_fd(fd, content, (size_t)clen) != 0 || fsync(fd) != 0) {
        close(fd);
        unlink(tmp_path);
        return -1;
    }
    if (close(fd) != 0) {
        unlink(tmp_path);
        return -1;
    }

    if (rename(tmp_path, final_path) != 0) {
        unlink(tmp_path);
        return -1;
    }
    if (fsync_dir_path(tc002boot_dir) != 0) {
        return -1;
    }
    return 0;
}

int state_consume_boot_once(const char *tc002boot_dir, int *was_present) {
    if (!tc002boot_dir || !was_present) {
        return -1;
    }
    *was_present = 0;

    char once_path[320];
    int n = snprintf(once_path, sizeof(once_path), "%s/boot.once", tc002boot_dir);
    if (n < 0 || (size_t)n >= sizeof(once_path)) {
        return -1;
    }

    struct stat st;
    if (lstat(once_path, &st) != 0) {
        if (errno == ENOENT) {
            return 0;
        }
        return -1;
    }

    if (unlink(once_path) != 0) {
        return -1;
    }
    if (fsync_dir_path(tc002boot_dir) != 0) {
        return -1;
    }

    *was_present = 1;
    return 0;
}
