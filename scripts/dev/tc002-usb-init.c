#define _GNU_SOURCE
#include <ctype.h>
#include <errno.h>
#include <fcntl.h>
#include <stdarg.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mount.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <sys/sysmacros.h>
#include <unistd.h>

static int g_log_fd = -1;

static void logf_line(const char *fmt, ...) {
    char buf[512];
    va_list ap;
    va_start(ap, fmt);
    int n = vsnprintf(buf, sizeof(buf), fmt, ap);
    va_end(ap);
    if (n <= 0) {
        return;
    }
    size_t len = (size_t)n < sizeof(buf) ? (size_t)n : sizeof(buf) - 1;
    if (g_log_fd >= 0) {
        ssize_t unused = write(g_log_fd, buf, len);
        (void)unused;
    }
}

static void flush_log_to(const char *dst_path) {
    if (g_log_fd >= 0) {
        fsync(g_log_fd);
    }
    int src_fd = open("/tmp/usb-init.log", O_RDONLY);
    if (src_fd < 0) {
        return;
    }
    int dst_fd = open(dst_path, O_WRONLY | O_CREAT | O_TRUNC, 0644);
    if (dst_fd < 0) {
        close(src_fd);
        return;
    }
    uint8_t buf[1024];
    for (;;) {
        ssize_t n = read(src_fd, buf, sizeof(buf));
        if (n < 0) {
            if (errno == EINTR) continue;
            break;
        }
        if (n == 0) {
            break;
        }
        size_t off = 0;
        while (off < (size_t)n) {
            ssize_t w = write(dst_fd, buf + off, (size_t)n - off);
            if (w < 0) {
                if (errno == EINTR) continue;
                off = (size_t)n;
                n = -1;
                break;
            }
            off += (size_t)w;
        }
        if (n < 0) {
            break;
        }
    }
    fsync(dst_fd);
    close(dst_fd);
    close(src_fd);
}

static int proc_filesystems_has(const char *fsname) {
    int fd = open("/proc/filesystems", O_RDONLY);
    if (fd < 0) {
        return 0;
    }
    char buf[4096];
    ssize_t n = read(fd, buf, sizeof(buf) - 1);
    close(fd);
    if (n <= 0) {
        return 0;
    }
    buf[n] = '\0';
    size_t flen = strlen(fsname);
    char *p = buf;
    while (*p) {
        char *eol = strchr(p, '\n');
        if (eol) {
            *eol = '\0';
        }
        while (*p == ' ' || *p == '\t') p++;
        if (strncmp(p, "nodev", 5) == 0 && (p[5] == ' ' || p[5] == '\t')) {
            p += 5;
            while (*p == ' ' || *p == '\t') p++;
        }
        if (strncmp(p, fsname, flen) == 0 &&
            (p[flen] == '\0' || p[flen] == ' ' || p[flen] == '\t')) {
            return 1;
        }
        if (!eol) break;
        p = eol + 1;
    }
    return 0;
}

/* ---- Embedded SHA-256 ---- */
typedef struct {
    uint32_t state[8];
    uint64_t bitlen;
    uint8_t data[64];
    size_t datalen;
} sha256_ctx_t;

static const uint32_t sha256_k[64] = {
    0x428a2f98U, 0x71374491U, 0xb5c0fbcfU, 0xe9b5dba5U,
    0x3956c25bU, 0x59f111f1U, 0x923f82a4U, 0xab1c5ed5U,
    0xd807aa98U, 0x12835b01U, 0x243185beU, 0x550c7dc3U,
    0x72be5d74U, 0x80deb1feU, 0x9bdc06a7U, 0xc19bf174U,
    0xe49b69c1U, 0xefbe4786U, 0x0fc19dc6U, 0x240ca1ccU,
    0x2de92c6fU, 0x4a7484aaU, 0x5cb0a9dcU, 0x76f988daU,
    0x983e5152U, 0xa831c66dU, 0xb00327c8U, 0xbf597fc7U,
    0xc6e00bf3U, 0xd5a79147U, 0x06ca6351U, 0x14292967U,
    0x27b70a85U, 0x2e1b2138U, 0x4d2c6dfcU, 0x53380d13U,
    0x650a7354U, 0x766a0abbU, 0x81c2c92eU, 0x92722c85U,
    0xa2bfe8a1U, 0xa81a664bU, 0xc24b8b70U, 0xc76c51a3U,
    0xd192e819U, 0xd6990624U, 0xf40e3585U, 0x106aa070U,
    0x19a4c116U, 0x1e376c08U, 0x2748774cU, 0x34b0bcb5U,
    0x391c0cb3U, 0x4ed8aa4aU, 0x5b9cca4fU, 0x682e6ff3U,
    0x748f82eeU, 0x78a5636fU, 0x84c87814U, 0x8cc70208U,
    0x90befffaU, 0xa4506cebU, 0xbef9a3f7U, 0xc67178f2U
};

static inline uint32_t rotr32(uint32_t x, uint32_t n) {
    return (x >> n) | (x << (32 - n));
}

static void sha256_transform(sha256_ctx_t *ctx, const uint8_t block[64]) {
    uint32_t m[64];
    for (int i = 0; i < 16; i++) {
        m[i] = ((uint32_t)block[i * 4] << 24) |
               ((uint32_t)block[i * 4 + 1] << 16) |
               ((uint32_t)block[i * 4 + 2] << 8) |
               ((uint32_t)block[i * 4 + 3]);
    }
    for (int i = 16; i < 64; i++) {
        uint32_t s0 = rotr32(m[i - 15], 7) ^ rotr32(m[i - 15], 18) ^ (m[i - 15] >> 3);
        uint32_t s1 = rotr32(m[i - 2], 17) ^ rotr32(m[i - 2], 19) ^ (m[i - 2] >> 10);
        m[i] = m[i - 16] + s0 + m[i - 7] + s1;
    }

    uint32_t a = ctx->state[0], b = ctx->state[1], c = ctx->state[2], d = ctx->state[3];
    uint32_t e = ctx->state[4], f = ctx->state[5], g = ctx->state[6], h = ctx->state[7];

    for (int i = 0; i < 64; i++) {
        uint32_t S1 = rotr32(e, 6) ^ rotr32(e, 11) ^ rotr32(e, 25);
        uint32_t ch = (e & f) ^ ((~e) & g);
        uint32_t temp1 = h + S1 + ch + sha256_k[i] + m[i];
        uint32_t S0 = rotr32(a, 2) ^ rotr32(a, 13) ^ rotr32(a, 22);
        uint32_t maj = (a & b) ^ (a & c) ^ (b & c);
        uint32_t temp2 = S0 + maj;

        h = g; g = f; f = e; e = d + temp1;
        d = c; c = b; b = a; a = temp1 + temp2;
    }

    ctx->state[0] += a; ctx->state[1] += b; ctx->state[2] += c; ctx->state[3] += d;
    ctx->state[4] += e; ctx->state[5] += f; ctx->state[6] += g; ctx->state[7] += h;
}

static void sha256_init(sha256_ctx_t *ctx) {
    ctx->datalen = 0;
    ctx->bitlen = 0;
    ctx->state[0] = 0x6a09e667U; ctx->state[1] = 0xbb67ae85U;
    ctx->state[2] = 0x3c6ef372U; ctx->state[3] = 0xa54ff53aU;
    ctx->state[4] = 0x510e527fU; ctx->state[5] = 0x9b05688cU;
    ctx->state[6] = 0x1f83d9abU; ctx->state[7] = 0x5be0cd19U;
}

static void sha256_update(sha256_ctx_t *ctx, const uint8_t *data, size_t len) {
    for (size_t i = 0; i < len; i++) {
        ctx->data[ctx->datalen++] = data[i];
        if (ctx->datalen == 64) {
            sha256_transform(ctx, ctx->data);
            ctx->bitlen += 512;
            ctx->datalen = 0;
        }
    }
}

static void sha256_final_hex(sha256_ctx_t *ctx, char out_hex[65]) {
    size_t i = ctx->datalen;
    if (ctx->datalen < 56) {
        ctx->data[i++] = 0x80;
        while (i < 56) ctx->data[i++] = 0x00;
    } else {
        ctx->data[i++] = 0x80;
        while (i < 64) ctx->data[i++] = 0x00;
        sha256_transform(ctx, ctx->data);
        memset(ctx->data, 0, 56);
    }
    ctx->bitlen += (uint64_t)ctx->datalen * 8ULL;
    for (int j = 0; j < 8; j++) {
        ctx->data[63 - j] = (uint8_t)(ctx->bitlen >> (j * 8));
    }
    sha256_transform(ctx, ctx->data);
    static const char hex[] = "0123456789abcdef";
    for (int j = 0; j < 8; j++) {
        uint8_t b0 = (uint8_t)(ctx->state[j] >> 24);
        uint8_t b1 = (uint8_t)(ctx->state[j] >> 16);
        uint8_t b2 = (uint8_t)(ctx->state[j] >> 8);
        uint8_t b3 = (uint8_t)(ctx->state[j]);
        out_hex[j * 8 + 0] = hex[(b0 >> 4) & 0xF];
        out_hex[j * 8 + 1] = hex[b0 & 0xF];
        out_hex[j * 8 + 2] = hex[(b1 >> 4) & 0xF];
        out_hex[j * 8 + 3] = hex[b1 & 0xF];
        out_hex[j * 8 + 4] = hex[(b2 >> 4) & 0xF];
        out_hex[j * 8 + 5] = hex[b2 & 0xF];
        out_hex[j * 8 + 6] = hex[(b3 >> 4) & 0xF];
        out_hex[j * 8 + 7] = hex[b3 & 0xF];
    }
    out_hex[64] = '\0';
}

static int sha256_stream_fd(int fd, off_t exact_bytes, uint8_t *buf, size_t buf_sz,
                            char out_hex[65]) {
    if (lseek(fd, 0, SEEK_SET) != 0) {
        return -1;
    }
    sha256_ctx_t ctx;
    sha256_init(&ctx);
    off_t rem = exact_bytes;
    while (rem > 0) {
        size_t want = (off_t)buf_sz < rem ? buf_sz : (size_t)rem;
        ssize_t n = read(fd, buf, want);
        if (n < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        if (n == 0) {
            errno = EIO;
            return -1;
        }
        sha256_update(&ctx, buf, (size_t)n);
        rem -= n;
    }
    sha256_final_hex(&ctx, out_hex);
    return 0;
}

static int read_sha256_file(const char *path, char norm_hex[65]) {
    int fd = open(path, O_RDONLY);
    if (fd < 0) {
        return -1;
    }
    char raw[128];
    ssize_t n = read(fd, raw, sizeof(raw) - 1);
    int saved = errno;
    close(fd);
    if (n < 64) {
        errno = n < 0 ? saved : EINVAL;
        return -1;
    }
    for (size_t i = 0; i < 64; i++) {
        if (!isxdigit((unsigned char)raw[i])) {
            errno = EINVAL;
            return -1;
        }
        norm_hex[i] = (char)tolower((unsigned char)raw[i]);
    }
    norm_hex[64] = '\0';
    return 0;
}

static int write_exact(int fd, const uint8_t *buf, size_t len) {
    size_t done = 0;
    while (done < len) {
        ssize_t n = write(fd, buf + done, len - done);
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

static int parse_sys_dev(const char *sys_path, unsigned *maj_out, unsigned *min_out) {
    int fd = open(sys_path, O_RDONLY);
    if (fd < 0) {
        return -1;
    }
    char buf[64];
    ssize_t n = read(fd, buf, sizeof(buf) - 1);
    int saved = errno;
    close(fd);
    if (n <= 0) {
        errno = n == 0 ? EINVAL : saved;
        return -1;
    }
    buf[n] = '\0';
    unsigned maj = 0, min = 0;
    if (sscanf(buf, "%u:%u", &maj, &min) != 2) {
        errno = EINVAL;
        return -1;
    }
    *maj_out = maj;
    *min_out = min;
    return 0;
}

static void maybe_apply_pending_rootfs(const char *sda2_dev_node) {
    unsigned maj1 = 0, min1 = 0;
    if (parse_sys_dev("/sys/block/sda/sda1/dev", &maj1, &min1) != 0) {
        return;
    }

    const char *sda1_node = "/tmp/sda1";
    const char *p1_mnt = "/tmp/p1";
    unlink(sda1_node);
    if (mknod(sda1_node, S_IFBLK | 0600, makedev(maj1, min1)) != 0) {
        logf_line("OTA check skipped: mknod %s failed: %s\n", sda1_node, strerror(errno));
        return;
    }
    rmdir(p1_mnt);
    if (mkdir(p1_mnt, 0755) != 0 && errno != EEXIST) {
        logf_line("OTA check skipped: mkdir %s failed: %s\n", p1_mnt, strerror(errno));
        unlink(sda1_node);
        return;
    }
    if (mount(sda1_node, p1_mnt, "vfat", 0, NULL) != 0) {
        logf_line("OTA check skipped: mount %s failed: %s\n", sda1_node, strerror(errno));
        rmdir(p1_mnt);
        unlink(sda1_node);
        return;
    }

    const char *pend = "/tmp/p1/rootfs-usb.sqsh.pending";
    const char *pend_sha = "/tmp/p1/rootfs-usb.sqsh.pending.sha256";
    const char *done_img = "/tmp/p1/rootfs-usb.sqsh.applied";
    const char *done_sha = "/tmp/p1/rootfs-usb.sqsh.applied.sha256";

    struct stat st;
    if (stat(pend, &st) != 0) {
        if (errno != ENOENT) {
            logf_line("OTA stat %s failed: %s\n", pend, strerror(errno));
        }
        goto out_umount;
    }

    const off_t min_sz = 1024 * 1024;
    const off_t max_sz = 60 * 1024 * 1024;
    if (st.st_size < min_sz || st.st_size > max_sz) {
        logf_line("OTA invalid size=%lld (expected 1M..60M)\n", (long long)st.st_size);
        goto out_umount;
    }

    char expect_hex[65];
    if (read_sha256_file(pend_sha, expect_hex) != 0) {
        logf_line("OTA missing/invalid %s: %s\n", pend_sha, strerror(errno));
        goto out_umount;
    }

    int src_fd = open(pend, O_RDONLY);
    if (src_fd < 0) {
        logf_line("OTA open %s failed: %s\n", pend, strerror(errno));
        goto out_umount;
    }

    uint8_t magic[4];
    if (read(src_fd, magic, 4) != 4 || memcmp(magic, "hsqs", 4) != 0) {
        logf_line("OTA invalid SquashFS magic in %s\n", pend);
        close(src_fd);
        goto out_umount;
    }

    uint8_t *buf = malloc(65536);
    if (!buf) {
        logf_line("OTA malloc(65536) failed\n");
        close(src_fd);
        goto out_umount;
    }

    char src_hex[65];
    if (sha256_stream_fd(src_fd, st.st_size, buf, 65536, src_hex) != 0) {
        logf_line("OTA source hash failed: %s\n", strerror(errno));
        free(buf);
        close(src_fd);
        goto out_umount;
    }
    if (strcmp(src_hex, expect_hex) != 0) {
        logf_line("OTA source sha256 mismatch: got=%s want=%s\n", src_hex, expect_hex);
        free(buf);
        close(src_fd);
        goto out_umount;
    }

    int dst_fd = open(sda2_dev_node, O_RDWR);
    if (dst_fd < 0) {
        logf_line("OTA open %s failed: %s\n", sda2_dev_node, strerror(errno));
        free(buf);
        close(src_fd);
        goto out_umount;
    }

    if (lseek(src_fd, 0, SEEK_SET) != 0) {
        logf_line("OTA lseek src failed: %s\n", strerror(errno));
        close(dst_fd);
        free(buf);
        close(src_fd);
        goto out_umount;
    }

    off_t rem = st.st_size;
    int copy_err = 0;
    while (rem > 0) {
        size_t want = (off_t)65536 < rem ? 65536 : (size_t)rem;
        ssize_t n = read(src_fd, buf, want);
        if (n < 0) {
            if (errno == EINTR) continue;
            copy_err = 1;
            break;
        }
        if (n == 0 || write_exact(dst_fd, buf, (size_t)n) != 0) {
            copy_err = 1;
            break;
        }
        rem -= n;
    }
    close(src_fd);

    if (copy_err || fsync(dst_fd) != 0) {
        logf_line("OTA write/fsync %s failed: %s\n", sda2_dev_node, strerror(errno));
        close(dst_fd);
        free(buf);
        goto out_umount;
    }
    close(dst_fd);

    int ver_fd = open(sda2_dev_node, O_RDONLY);
    char dst_hex[65];
    int ver_ok = (ver_fd >= 0 &&
                  sha256_stream_fd(ver_fd, st.st_size, buf, 65536, dst_hex) == 0 &&
                  strcmp(dst_hex, expect_hex) == 0);
    if (ver_fd >= 0) {
        close(ver_fd);
    }
    free(buf);

    if (!ver_ok) {
        logf_line("OTA readback verify FAILED on %s\n", sda2_dev_node);
        goto out_umount;
    }

    unlink(done_img);
    unlink(done_sha);
    if (rename(pend, done_img) != 0) {
        logf_line("OTA rename %s failed: %s\n", pend, strerror(errno));
    }
    if (rename(pend_sha, done_sha) != 0) {
        logf_line("OTA rename %s failed: %s\n", pend_sha, strerror(errno));
    }
    sync();
    logf_line("OTA_APPLIED size=%lld sha256=%s\n", (long long)st.st_size, expect_hex);

out_umount:
    umount(p1_mnt);
    rmdir(p1_mnt);
    unlink(sda1_node);
}

static int cmdline_has_token(const char *token) {
    int fd = open("/proc/cmdline", O_RDONLY);
    if (fd < 0) {
        return 0;
    }
    char buf[1024];
    ssize_t n = read(fd, buf, sizeof(buf) - 1);
    close(fd);
    if (n <= 0) {
        return 0;
    }
    buf[n] = '\0';
    return strstr(buf, token) != NULL;
}

static uint8_t *read_whole_file(const char *path, size_t max_bytes, size_t *len_out) {
    struct stat st;
    int fd = open(path, O_RDONLY);
    if (fd < 0) {
        return NULL;
    }
    if (fstat(fd, &st) != 0 || st.st_size <= 0 || (size_t)st.st_size > max_bytes) {
        close(fd);
        return NULL;
    }
    size_t sz = (size_t)st.st_size;
    uint8_t *buf = malloc(sz);
    if (!buf) {
        close(fd);
        return NULL;
    }
    size_t got = 0;
    while (got < sz) {
        ssize_t n = read(fd, buf + got, sz - got);
        if (n < 0) {
            if (errno == EINTR) continue;
            free(buf);
            close(fd);
            return NULL;
        }
        if (n == 0) {
            free(buf);
            close(fd);
            return NULL;
        }
        got += (size_t)n;
    }
    close(fd);
    *len_out = sz;
    return buf;
}

static void maybe_softboot(void) {
    if (cmdline_has_token("softboot=1")) {
        logf_line("softboot skipped: already running softboot=1\n");
        return;
    }

    unsigned maj1 = 0, min1 = 0;
    if (parse_sys_dev("/sys/block/sda/sda1/dev", &maj1, &min1) != 0) {
        return;
    }

    const char *sda1_node = "/tmp/sda1";
    const char *p1_mnt = "/tmp/p1";
    unlink(sda1_node);
    if (mknod(sda1_node, S_IFBLK | 0600, makedev(maj1, min1)) != 0) {
        logf_line("softboot skipped: mknod %s failed: %s\n", sda1_node, strerror(errno));
        return;
    }
    rmdir(p1_mnt);
    if (mkdir(p1_mnt, 0755) != 0 && errno != EEXIST) {
        logf_line("softboot skipped: mkdir %s failed: %s\n", p1_mnt, strerror(errno));
        unlink(sda1_node);
        return;
    }
    if (mount(sda1_node, p1_mnt, "vfat", 0, NULL) != 0) {
        logf_line("softboot skipped: mount %s failed: %s\n", sda1_node, strerror(errno));
        rmdir(p1_mnt);
        unlink(sda1_node);
        return;
    }

    const char *once_flag = "/tmp/p1/softboot.once";
    const char *auto_flag = "/tmp/p1/softboot.auto";
    const char *fail_flag = "/tmp/p1/softboot.fail";
    const char *wdt_flag = "/tmp/p1/softboot.wdt";
    const char *ko_path = "/tmp/p1/tc002-softboot.ko";
    const char *img_path = "/tmp/p1/Image.next";
    const char *cmd_path = "/tmp/p1/softboot.cmdline";

    int is_once = (access(once_flag, F_OK) == 0);
    int is_auto = (!is_once && access(auto_flag, F_OK) == 0);
    if (!is_once && !is_auto) {
        goto out_umount;
    }
    if (is_auto && access(fail_flag, F_OK) == 0) {
        logf_line("softboot.auto skipped: softboot.fail guard present\n");
        goto out_umount;
    }

    struct stat img_st;
    if (stat(img_path, &img_st) != 0 ||
        img_st.st_size < (off_t)(512 * 1024) ||
        img_st.st_size > (off_t)(7680 * 1024)) {
        logf_line("softboot skipped: invalid %s size\n", img_path);
        goto out_umount;
    }
    int img_fd = open(img_path, O_RDONLY);
    if (img_fd < 0) {
        logf_line("softboot skipped: open %s failed: %s\n", img_path, strerror(errno));
        goto out_umount;
    }
    uint8_t img_hdr[8];
    ssize_t hn = read(img_fd, img_hdr, sizeof(img_hdr));
    close(img_fd);
    static const uint8_t arm_thumb_head[8] = {0x01, 0x90, 0x8f, 0xe2, 0x19, 0xff, 0x2f, 0xe1};
    if (hn != 8 || memcmp(img_hdr, arm_thumb_head, 8) != 0) {
        logf_line("softboot skipped: invalid ARM Image header in %s\n", img_path);
        goto out_umount;
    }

    size_t cmd_len = 0;
    uint8_t *cmd_buf = read_whole_file(cmd_path, 1023, &cmd_len);
    if (!cmd_buf) {
        logf_line("softboot skipped: missing/invalid %s\n", cmd_path);
        goto out_umount;
    }
    char *cmd_str = malloc(cmd_len + 1);
    if (!cmd_str) {
        free(cmd_buf);
        goto out_umount;
    }
    memcpy(cmd_str, cmd_buf, cmd_len);
    cmd_str[cmd_len] = '\0';
    free(cmd_buf);
    int has_marker = (strstr(cmd_str, "softboot=1") != NULL);
    free(cmd_str);
    if (!has_marker) {
        logf_line("softboot skipped: %s lacks softboot=1\n", cmd_path);
        goto out_umount;
    }

    size_t ko_len = 0;
    uint8_t *ko_buf = read_whole_file(ko_path, 1024 * 1024, &ko_len);
    if (!ko_buf) {
        logf_line("softboot skipped: missing/invalid %s\n", ko_path);
        goto out_umount;
    }

    int wdt_sec = 0;
    size_t wdt_len = 0;
    uint8_t *wdt_buf = read_whole_file(wdt_flag, 64, &wdt_len);
    if (wdt_buf) {
        char wtmp[65];
        memcpy(wtmp, wdt_buf, wdt_len);
        wtmp[wdt_len] = '\0';
        free(wdt_buf);
        long v = strtol(wtmp, NULL, 10);
        if (v >= 10 && v <= 120) {
            wdt_sec = (int)v;
        } else {
            logf_line("softboot.wdt invalid value=%ld (expected 10..120), ignoring\n", v);
        }
        unlink(wdt_flag);
    }
    if (is_auto && wdt_sec == 0) {
        wdt_sec = 45;
    }

    /* Commit guard update before loading tc002-softboot.ko */
    if (is_once) {
        if (unlink(once_flag) != 0) {
            logf_line("softboot aborted: unlink %s failed: %s\n", once_flag, strerror(errno));
            free(ko_buf);
            goto out_umount;
        }
    } else {
        int ffd = open(fail_flag, O_WRONLY | O_CREAT | O_TRUNC, 0644);
        if (ffd < 0) {
            logf_line("softboot aborted: create %s failed: %s\n", fail_flag, strerror(errno));
            free(ko_buf);
            goto out_umount;
        }
        const char msg[] = "in-progress\n";
        ssize_t wn = write(ffd, msg, sizeof(msg) - 1);
        (void)wn;
        fsync(ffd);
        close(ffd);
    }

    logf_line("SOFTBOOT_PREP mode=%s wdt_sec=%d img_sz=%lld ko_sz=%zu\n",
              is_once ? "once" : "auto", wdt_sec, (long long)img_st.st_size, ko_len);
    flush_log_to("/tmp/p1/softboot-init.log");

    if (umount(p1_mnt) != 0) {
        logf_line("softboot aborted: umount %s failed: %s\n", p1_mnt, strerror(errno));
        free(ko_buf);
        goto out_cleanup;
    }
    sync();

    if (mount(sda1_node, p1_mnt, "vfat", MS_RDONLY, NULL) != 0) {
        logf_line("softboot aborted: ro-remount %s failed: %s\n", p1_mnt, strerror(errno));
        free(ko_buf);
        goto out_cleanup;
    }

    char mod_args[192];
    if (wdt_sec > 0) {
        snprintf(mod_args, sizeof(mod_args),
                 "image_path=/tmp/p1/Image.next cmdline_path=/tmp/p1/softboot.cmdline wdt_sec=%d",
                 wdt_sec);
    } else {
        snprintf(mod_args, sizeof(mod_args),
                 "image_path=/tmp/p1/Image.next cmdline_path=/tmp/p1/softboot.cmdline");
    }

    logf_line("SOFTBOOT_EXEC mode=%s wdt_sec=%d img_sz=%lld ko_sz=%zu\n",
              is_once ? "once" : "auto", wdt_sec, (long long)img_st.st_size, ko_len);
    if (g_log_fd >= 0) {
        fsync(g_log_fd);
    }

    long rc = syscall(SYS_init_module, ko_buf, (unsigned long)ko_len, mod_args);
    logf_line("SOFTBOOT_FAIL rc=%ld errno=%d (%s)\n", rc, errno, strerror(errno));
    flush_log_to("/data/usb-init.log");
    free(ko_buf);

out_umount:
    umount(p1_mnt);
out_cleanup:
    rmdir(p1_mnt);
    unlink(sda1_node);
}

static int verify_rootfs_tree(const char *root, const char **failed_path) {
    static const struct {
        const char *rel;
        int mode;
    } checks[] = {
        {"/sbin/init", X_OK},
        {"/etc/usb-booted", F_OK},
        {"/etc/otg_role_usb_device", F_OK},
        {"/mnt/usbotg", F_OK},
    };
    char path[256];
    for (size_t i = 0; i < sizeof(checks) / sizeof(checks[0]); i++) {
        snprintf(path, sizeof(path), "%s%s", root, checks[i].rel);
        if (access(path, checks[i].mode) != 0) {
            *failed_path = checks[i].rel;
            return -1;
        }
    }
    return 0;
}

static int run_check_only(void) {
    const char *dev_node = "/tmp/usb_init_check_dev";
    const char *mnt_dir = "/tmp/usb_init_check_mnt";
    unsigned maj = 0, min = 0;

    if (parse_sys_dev("/sys/block/sda/sda2/dev", &maj, &min) != 0) {
        fprintf(stderr, "CHECK_ONLY_FAIL: read /sys/block/sda/sda2/dev: %s\n",
                strerror(errno));
        return 1;
    }

    unlink(dev_node);
    if (mknod(dev_node, S_IFBLK | 0600, makedev(maj, min)) != 0) {
        fprintf(stderr, "CHECK_ONLY_FAIL: mknod %s (%u:%u): %s\n",
                dev_node, maj, min, strerror(errno));
        return 1;
    }

    rmdir(mnt_dir);
    if (mkdir(mnt_dir, 0755) != 0 && errno != EEXIST) {
        fprintf(stderr, "CHECK_ONLY_FAIL: mkdir %s: %s\n", mnt_dir, strerror(errno));
        unlink(dev_node);
        return 1;
    }

    if (mount(dev_node, mnt_dir, "squashfs", MS_RDONLY, NULL) != 0) {
        fprintf(stderr, "CHECK_ONLY_FAIL: mount squashfs %s on %s: %s\n",
                dev_node, mnt_dir, strerror(errno));
        rmdir(mnt_dir);
        unlink(dev_node);
        return 1;
    }

    const char *failed_rel = NULL;
    int rc = 0;
    if (verify_rootfs_tree(mnt_dir, &failed_rel) != 0) {
        fprintf(stderr, "CHECK_ONLY_FAIL: verify %s%s: %s\n",
                mnt_dir, failed_rel, strerror(errno));
        rc = 1;
    }

    if (umount(mnt_dir) != 0) {
        fprintf(stderr, "CHECK_ONLY_FAIL: umount %s: %s\n", mnt_dir, strerror(errno));
        rc = 1;
    }
    rmdir(mnt_dir);
    unlink(dev_node);

    if (rc == 0) {
        printf("CHECK_ONLY_PASS dev=%u:%u\n", maj, min);
    }
    return rc;
}

static void mount_or_ignore_busy(const char *src, const char *target, const char *fstype) {
    if (mount(src, target, fstype, 0, NULL) != 0 && errno != EBUSY) {
        logf_line("mount %s on %s failed: %s\n", fstype, target, strerror(errno));
    }
}

static void fallback_nor(void) __attribute__((noreturn));
static void fallback_nor(void) {
    flush_log_to("/data/usb-init.log");
    if (g_log_fd >= 0) {
        fsync(g_log_fd);
        close(g_log_fd);
        g_log_fd = -1;
    }
    sync();
    umount("/mnt/usb1");
    umount("/tmp");
    umount("/sys");
    umount("/proc");
    umount("/data");
    char *const init_argv[] = {"/sbin/init", NULL};
    execv("/sbin/init", init_argv);
    for (;;) {
        sleep(60);
    }
}

static void rebind_console(void) {
    int cfd = open("/dev/console", O_RDWR);
    if (cfd < 0) {
        return;
    }
    dup2(cfd, STDIN_FILENO);
    dup2(cfd, STDOUT_FILENO);
    dup2(cfd, STDERR_FILENO);
    if (cfd > STDERR_FILENO) {
        close(cfd);
    }
}

int main(int argc, char **argv) {
    if (argc == 2 && strcmp(argv[1], "--check-only") == 0) {
        return run_check_only();
    }
    if (argc != 1) {
        fprintf(stderr, "Usage: %s [--check-only]\n", argv[0]);
        return 1;
    }

    mount_or_ignore_busy("proc", "/proc", "proc");
    mount_or_ignore_busy("sysfs", "/sys", "sysfs");
    mount_or_ignore_busy("tmpfs", "/tmp", "tmpfs");

    g_log_fd = open("/tmp/usb-init.log", O_WRONLY | O_CREAT | O_TRUNC, 0644);
    logf_line("tc002-usb-init start (pid=%d)\n", (int)getpid());

    int hfd = open("/sys/bus/platform/devices/soc:usbotg/usb_host", O_RDONLY);
    if (hfd < 0) {
        if (errno == ENOENT) {
            logf_line("soc:usbotg not present (native EHCI host mode)\n");
        } else {
            logf_line("open usb_host failed: %s; fallback NOR\n", strerror(errno));
            fallback_nor();
        }
    } else {
        char hbuf[65];
        ssize_t hn = read(hfd, hbuf, sizeof(hbuf) - 1);
        close(hfd);
        if (hn > 0) {
            hbuf[hn] = '\0';
            for (ssize_t i = 0; i < hn; i++) {
                if (hbuf[i] == '\n' || hbuf[i] == '\r') {
                    hbuf[i] = ' ';
                }
            }
            logf_line("usb_host reply: %s\n", hbuf);
        } else {
            logf_line("usb_host read len=%zd errno=%s\n", hn, strerror(errno));
        }
    }

    /* Phase A: wait up to 2.5s for USB device 1-1 or sda2 */
    int found_usb = 0;
    for (int i = 0; i < 25; i++) {
        if (access("/sys/bus/usb/devices/1-1", F_OK) == 0 ||
            access("/sys/block/sda/sda2/dev", F_OK) == 0) {
            found_usb = 1;
            logf_line("phase A detected USB at tick=%d (%d ms)\n", i, i * 100);
            break;
        }
        usleep(100000);
    }
    if (!found_usb) {
        logf_line("no USB device after 2.5s; fallback NOR\n");
        fallback_nor();
    }

    /* Phase B: wait up to 6.0s for /sys/block/sda/sda2/dev */
    unsigned maj = 0, min = 0;
    int found_sda2 = 0;
    for (int i = 0; i < 60; i++) {
        if (parse_sys_dev("/sys/block/sda/sda2/dev", &maj, &min) == 0) {
            found_sda2 = 1;
            logf_line("phase B detected sda2 dev=%u:%u at tick=%d (%d ms)\n",
                      maj, min, i, i * 100);
            break;
        }
        usleep(100000);
    }
    if (!found_sda2) {
        logf_line("USB device present but no sda2 after 6.0s; fallback NOR\n");
        fallback_nor();
    }

    unlink("/tmp/sda2");
    if (mknod("/tmp/sda2", S_IFBLK | 0600, makedev(maj, min)) != 0) {
        logf_line("mknod /tmp/sda2 failed: %s; fallback NOR\n", strerror(errno));
        fallback_nor();
    }

    maybe_softboot();
    maybe_apply_pending_rootfs("/tmp/sda2");

    if (mount("/tmp/sda2", "/mnt/usb1", "squashfs", MS_RDONLY, NULL) != 0) {
        logf_line("mount /tmp/sda2 on /mnt/usb1 failed: %s; fallback NOR\n",
                  strerror(errno));
        fallback_nor();
    }

    const char *failed_rel = NULL;
    if (verify_rootfs_tree("/mnt/usb1", &failed_rel) != 0) {
        logf_line("verify /mnt/usb1%s failed: %s; fallback NOR\n",
                  failed_rel, strerror(errno));
        fallback_nor();
    }

    int want_premount = (access("/mnt/usb1/etc/usb-data-premount", F_OK) == 0);
    int data_mounted = 0;
    int data_on_sda3 = 0;

    if (want_premount) {
        unsigned maj3 = 0, min3 = 0;
        if (proc_filesystems_has("ext4") &&
            parse_sys_dev("/sys/block/sda/sda3/dev", &maj3, &min3) == 0) {
            unlink("/tmp/sda3");
            if (mknod("/tmp/sda3", S_IFBLK | 0600, makedev(maj3, min3)) != 0) {
                logf_line("sda3 mknod failed: %s\n", strerror(errno));
            } else if (mount("/tmp/sda3", "/mnt/usb1/data", "ext4",
                             MS_NOATIME | MS_NODIRATIME, NULL) != 0) {
                logf_line("sda3 ext4 mount failed: %s\n", strerror(errno));
            } else if (access("/mnt/usb1/data/awtrix-ng", F_OK) == 0 &&
                       access("/mnt/usb1/data/bin/sshd.sh", X_OK) == 0) {
                data_mounted = 1;
                data_on_sda3 = 1;
                logf_line("DATA_MOUNTED src=sda3 fstype=ext4 dev=%u:%u\n", maj3, min3);
            } else {
                logf_line("sda3 missing cloned /data payload; unmounting\n");
                umount("/mnt/usb1/data");
            }
            unlink("/tmp/sda3");
        }

        if (!data_on_sda3) {
            logf_line("DATA_FALLBACK src=mtd:data fstype=jffs2\n");
            flush_log_to("/data/usb-init.log");
            sync();
            if (mount("/data", "/mnt/usb1/data", NULL, MS_MOVE, NULL) == 0) {
                data_mounted = 1;
            } else {
                logf_line("MS_MOVE /data -> /mnt/usb1/data failed: %s; trying mtd:data\n",
                          strerror(errno));
                if (mount("mtd:data", "/mnt/usb1/data", "jffs2",
                          MS_NOATIME | MS_NODIRATIME, NULL) == 0) {
                    data_mounted = 1;
                }
                umount2("/data", MNT_DETACH);
            }
        }
    }

    logf_line("PIVOT_START dev=%u:%u premount=%d sda3=%d\n",
              maj, min, want_premount, data_on_sda3);
    if (want_premount && data_on_sda3) {
        flush_log_to("/mnt/usb1/data/usb-init.log");
    } else if (!want_premount) {
        flush_log_to("/data/usb-init.log");
    }
    if (g_log_fd >= 0) {
        fsync(g_log_fd);
        close(g_log_fd);
        g_log_fd = -1;
    }

    umount("/tmp");
    umount("/sys");
    umount("/proc");
    sync();
    if (!want_premount) {
        umount("/data");
    } else if (data_on_sda3) {
        umount2("/data", MNT_DETACH);
    }

    if (chdir("/mnt/usb1") != 0) {
        if (data_mounted) {
            umount2("/mnt/usb1/data", MNT_DETACH);
        }
        umount("/mnt/usb1");
        fallback_nor();
    }

    if (syscall(SYS_pivot_root, ".", "mnt/usbotg") != 0) {
        if (chdir("/") != 0) {
            /* ignore */
        }
        if (data_mounted) {
            umount2("/mnt/usb1/data", MNT_DETACH);
        }
        umount("/mnt/usb1");
        char *const init_argv[] = {"/sbin/init", NULL};
        execv("/sbin/init", init_argv);
        fallback_nor();
    }

    if (chdir("/") != 0) {
        /* ignore */
    }
    rebind_console();

    umount2("/mnt/usbotg/dev", MNT_DETACH);
    umount2("/mnt/usbotg", MNT_DETACH);

    char *const init_argv[] = {"/sbin/init", NULL};
    execv("/sbin/init", init_argv);
    execv("/mnt/usbotg/sbin/init", init_argv);
    for (;;) {
        sleep(60);
    }
}
