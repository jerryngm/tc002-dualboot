#define _GNU_SOURCE
#include <ctype.h>
#include <errno.h>
#include <fcntl.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/ioctl.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <unistd.h>

/* Exact kernel UAPI structs matching scripts/tc002-mtd-lockcheck.c */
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

#define MEMGETINFO _IOR('M', 1, struct mtd_info_user)
#define MEMERASE   _IOW('M', 2, struct erase_info_user)

#define MTD_NORFLASH 3
#define EXPECTED_MTD0_SIZE   0x50000U
#define EXPECTED_ERASE_SIZE  0x10000U
#define EXPECTED_BLOCK_INDEX 4U
#define ENV_OFFSET_IN_BLOCK  0xE000U
#define ENV_SIZE             0x1000U

static const char *const STOCK_MTDPARTS =
    "mtdparts=nor0:0x50000(BOOT0),0x1f0000(KERNEL),0x450000(rootfs),"
    "0x800000(res),0xB0000(config),0x40000(MISC),0x800000(data),0x880000(UDISK)";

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

static void sha256_final(sha256_ctx_t *ctx, uint8_t hash[32]) {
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
    for (int j = 0; j < 8; j++) {
        hash[j * 4 + 0] = (uint8_t)(ctx->state[j] >> 24);
        hash[j * 4 + 1] = (uint8_t)(ctx->state[j] >> 16);
        hash[j * 4 + 2] = (uint8_t)(ctx->state[j] >> 8);
        hash[j * 4 + 3] = (uint8_t)(ctx->state[j]);
    }
}

static void sha256_hex(const uint8_t *buf, size_t len, char out_hex[65]) {
    sha256_ctx_t ctx;
    uint8_t digest[32];
    sha256_init(&ctx);
    sha256_update(&ctx, buf, len);
    sha256_final(&ctx, digest);
    static const char hex[] = "0123456789abcdef";
    for (size_t i = 0; i < 32; i++) {
        out_hex[i * 2 + 0] = hex[(digest[i] >> 4) & 0xF];
        out_hex[i * 2 + 1] = hex[digest[i] & 0xF];
    }
    out_hex[64] = '\0';
}

/* ---- Embedded IEEE 802.3 CRC32 (matches zlib.crc32) ---- */
static uint32_t crc32_ieee(const uint8_t *buf, size_t len) {
    uint32_t crc = 0xFFFFFFFFU;
    for (size_t i = 0; i < len; i++) {
        crc ^= buf[i];
        for (int b = 0; b < 8; b++) {
            uint32_t mask = (uint32_t)-(int32_t)(crc & 1U);
            crc = (crc >> 1) ^ (0xEDB88320U & mask);
        }
    }
    return ~crc;
}

static uint32_t read_le32(const uint8_t *p) {
    return (uint32_t)p[0] |
           ((uint32_t)p[1] << 8) |
           ((uint32_t)p[2] << 16) |
           ((uint32_t)p[3] << 24);
}

static int is_valid_sha256_hex(const char *s, char norm[65]) {
    if (!s || strlen(s) != 64) return 0;
    for (size_t i = 0; i < 64; i++) {
        if (!isxdigit((unsigned char)s[i])) return 0;
        norm[i] = (char)tolower((unsigned char)s[i]);
    }
    norm[64] = '\0';
    return 1;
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

static int read_exact_file(const char *path, uint8_t *buf, size_t expected_len) {
    int fd = open(path, O_RDONLY);
    if (fd < 0) {
        fprintf(stderr, "ERROR: open(%s) failed: %s\n", path, strerror(errno));
        return -1;
    }
    struct stat st;
    if (fstat(fd, &st) < 0) {
        fprintf(stderr, "ERROR: fstat(%s) failed: %s\n", path, strerror(errno));
        close(fd);
        return -1;
    }
    if ((uint64_t)st.st_size != (uint64_t)expected_len) {
        fprintf(stderr, "ERROR: %s size %lld != expected %zu\n",
                path, (long long)st.st_size, expected_len);
        close(fd);
        return -1;
    }
    if (pread_exact(fd, buf, expected_len, 0) < 0) {
        fprintf(stderr, "ERROR: read(%s) failed: %s\n", path, strerror(errno));
        close(fd);
        return -1;
    }
    uint8_t extra;
    ssize_t tail = pread(fd, &extra, 1, (off_t)expected_len);
    close(fd);
    if (tail != 0) {
        fprintf(stderr, "ERROR: %s has unexpected extra bytes beyond %zu\n",
                path, expected_len);
        return -1;
    }
    return 0;
}

static int validate_env_block(const uint8_t *block4) {
    const uint8_t *env = block4 + ENV_OFFSET_IN_BLOCK;
    const uint8_t *env1 = block4 + ENV_OFFSET_IN_BLOCK + ENV_SIZE;

    if (memcmp(env, env1, ENV_SIZE) != 0) {
        fprintf(stderr, "ERROR: ENV (0xE000) != ENV1 (0xF000) in image\n");
        return -1;
    }
    if (env[4] != 0x00) {
        fprintf(stderr, "ERROR: ENV flag byte 0x%02x != 0x00\n", env[4]);
        return -1;
    }
    uint32_t stored_crc = read_le32(env);
    uint32_t calc_crc = crc32_ieee(env + 5, ENV_SIZE - 5);
    if (stored_crc != calc_crc) {
        fprintf(stderr, "ERROR: ENV CRC32 mismatch: stored=0x%08x calc=0x%08x\n",
                stored_crc, calc_crc);
        return -1;
    }

    size_t pos = 5;
    int found_term = 0;
    int found_bootargs = 0;
    int found_mtdparts = 0;
    while (pos < ENV_SIZE) {
        if (env[pos] == '\0') {
            if (pos > 5) {
                found_term = 1;
            }
            break;
        }
        const char *entry = (const char *)(env + pos);
        size_t max_len = ENV_SIZE - pos;
        size_t slen = strnlen(entry, max_len);
        if (slen == max_len) {
            fprintf(stderr, "ERROR: ENV entry unterminated before end of 4KB page\n");
            return -1;
        }
        if (strncmp(entry, "bootargs=", 9) == 0) {
            found_bootargs = 1;
            if (strstr(entry, STOCK_MTDPARTS) != NULL) {
                found_mtdparts = 1;
            }
        }
        pos += slen + 1;
    }
    if (!found_term) {
        fprintf(stderr, "ERROR: ENV missing \\x00\\x00 terminator\n");
        return -1;
    }
    if (!found_bootargs) {
        fprintf(stderr, "ERROR: ENV missing bootargs= entry\n");
        return -1;
    }
    if (!found_mtdparts) {
        fprintf(stderr, "ERROR: ENV bootargs= missing exact stock mtdparts=\n");
        return -1;
    }
    printf("ENV check OK: CRC32=0x%08x flag=0x00 ENV==ENV1 stock_mtdparts=OK\n", calc_crc);
    return 0;
}

static void usage(const char *prog) {
    fprintf(stderr,
        "Usage: %s --mtd <dev> --block-index 4 --image <64k-file> "
        "--expect-old-sha256 <hex> --expect-new-sha256 <hex> "
        "(--verify-only | --write)\n",
        prog);
}

int main(int argc, char **argv) {
    const char *mtd_path = NULL;
    const char *image_path = NULL;
    long block_index = -1;
    char expect_old[65] = {0};
    char expect_new[65] = {0};
    int mode_verify = 0;
    int mode_write = 0;

    for (int i = 1; i < argc; i++) {
        if (strcmp(argv[i], "--mtd") == 0 && i + 1 < argc) {
            mtd_path = argv[++i];
        } else if (strcmp(argv[i], "--image") == 0 && i + 1 < argc) {
            image_path = argv[++i];
        } else if (strcmp(argv[i], "--block-index") == 0 && i + 1 < argc) {
            char *endp = NULL;
            block_index = strtol(argv[++i], &endp, 10);
            if (!endp || *endp != '\0' || block_index < 0) {
                fprintf(stderr, "ERROR: invalid --block-index\n");
                return 1;
            }
        } else if (strcmp(argv[i], "--expect-old-sha256") == 0 && i + 1 < argc) {
            if (!is_valid_sha256_hex(argv[++i], expect_old)) {
                fprintf(stderr, "ERROR: invalid --expect-old-sha256\n");
                return 1;
            }
        } else if (strcmp(argv[i], "--expect-new-sha256") == 0 && i + 1 < argc) {
            if (!is_valid_sha256_hex(argv[++i], expect_new)) {
                fprintf(stderr, "ERROR: invalid --expect-new-sha256\n");
                return 1;
            }
        } else if (strcmp(argv[i], "--verify-only") == 0) {
            mode_verify = 1;
        } else if (strcmp(argv[i], "--write") == 0) {
            mode_write = 1;
        } else {
            usage(argv[0]);
            return 1;
        }
    }

    if (!mtd_path || !image_path || block_index < 0 ||
        !expect_old[0] || !expect_new[0] || (mode_verify == mode_write)) {
        usage(argv[0]);
        return 1;
    }

    if ((uint32_t)block_index != EXPECTED_BLOCK_INDEX) {
        fprintf(stderr, "ERROR: --block-index must be %u for mtd0 ENV guard\n",
                EXPECTED_BLOCK_INDEX);
        return 1;
    }

    int open_flags = mode_write ? (O_RDWR | O_SYNC) : O_RDONLY;
    int fd = open(mtd_path, open_flags);
    if (fd < 0) {
        fprintf(stderr, "ERROR: open(%s) failed: %s\n", mtd_path, strerror(errno));
        return 1;
    }

    struct mtd_info_user info;
    memset(&info, 0, sizeof(info));
    if (ioctl(fd, MEMGETINFO, &info) < 0) {
        fprintf(stderr, "ERROR: MEMGETINFO(%s) failed: %s\n", mtd_path, strerror(errno));
        close(fd);
        return 1;
    }
    if (info.type != MTD_NORFLASH || info.size != EXPECTED_MTD0_SIZE ||
        info.erasesize != EXPECTED_ERASE_SIZE || info.writesize != 1U) {
        fprintf(stderr,
                "ERROR: unexpected MTD geometry: type=%u size=0x%x erasesize=0x%x writesize=0x%x\n",
                info.type, info.size, info.erasesize, info.writesize);
        close(fd);
        return 1;
    }

    uint32_t block_off = (uint32_t)block_index * info.erasesize;
    if (block_off + info.erasesize > info.size) {
        fprintf(stderr, "ERROR: block offset 0x%x out of range for size 0x%x\n",
                block_off, info.size);
        close(fd);
        return 1;
    }

    uint8_t *cur_mtd0 = malloc(EXPECTED_MTD0_SIZE);
    uint8_t *new_block4 = malloc(EXPECTED_ERASE_SIZE);
    uint8_t *expected_mtd0 = malloc(EXPECTED_MTD0_SIZE);
    if (!cur_mtd0 || !new_block4 || !expected_mtd0) {
        fprintf(stderr, "ERROR: out of memory\n");
        free(cur_mtd0); free(new_block4); free(expected_mtd0);
        close(fd);
        return 1;
    }

    if (read_exact_file(image_path, new_block4, EXPECTED_ERASE_SIZE) < 0) {
        free(cur_mtd0); free(new_block4); free(expected_mtd0);
        close(fd);
        return 1;
    }

    if (pread_exact(fd, cur_mtd0, EXPECTED_MTD0_SIZE, 0) < 0) {
        fprintf(stderr, "ERROR: pre-read %s failed: %s\n", mtd_path, strerror(errno));
        free(cur_mtd0); free(new_block4); free(expected_mtd0);
        close(fd);
        return 1;
    }

    char cur_sha[65];
    sha256_hex(cur_mtd0, EXPECTED_MTD0_SIZE, cur_sha);
    if (strcmp(cur_sha, expect_old) != 0) {
        fprintf(stderr, "ERROR: pre-read SHA-256 mismatch!\n  actual:   %s\n  expected: %s\n",
                cur_sha, expect_old);
        free(cur_mtd0); free(new_block4); free(expected_mtd0);
        close(fd);
        return 1;
    }
    printf("Pre-read %s OK: sha256=%s\n", mtd_path, cur_sha);

    if (memcmp(cur_mtd0 + block_off, new_block4, ENV_OFFSET_IN_BLOCK) != 0) {
        fprintf(stderr, "ERROR: U-Boot tail [0x0000..0xDFFF] in %s differs from live flash!\n",
                image_path);
        free(cur_mtd0); free(new_block4); free(expected_mtd0);
        close(fd);
        return 1;
    }
    printf("U-Boot tail [0x40000..0x4DFFF] byte-for-byte match OK\n");

    if (validate_env_block(new_block4) < 0) {
        free(cur_mtd0); free(new_block4); free(expected_mtd0);
        close(fd);
        return 1;
    }

    memcpy(expected_mtd0, cur_mtd0, EXPECTED_MTD0_SIZE);
    memcpy(expected_mtd0 + block_off, new_block4, EXPECTED_ERASE_SIZE);

    char new_sha[65];
    sha256_hex(expected_mtd0, EXPECTED_MTD0_SIZE, new_sha);
    if (strcmp(new_sha, expect_new) != 0) {
        fprintf(stderr, "ERROR: expected new mtd0 SHA-256 mismatch!\n  computed: %s\n  expected: %s\n",
                new_sha, expect_new);
        free(cur_mtd0); free(new_block4); free(expected_mtd0);
        close(fd);
        return 1;
    }
    printf("Expected post-write SHA-256 OK: sha256=%s\n", new_sha);

    if (mode_verify) {
        close(fd);
        free(cur_mtd0); free(new_block4); free(expected_mtd0);
        printf("VERIFY_ONLY_PASS\n");
        return 0;
    }

    /* ---- Write mode ---- */
    if (mlock(cur_mtd0, EXPECTED_MTD0_SIZE) < 0 ||
        mlock(new_block4, EXPECTED_ERASE_SIZE) < 0 ||
        mlock(expected_mtd0, EXPECTED_MTD0_SIZE) < 0) {
        fprintf(stderr, "WARNING: mlock failed (%s); continuing as root\n", strerror(errno));
    }

    sync();

    struct erase_info_user eb = { .start = block_off, .length = info.erasesize };
    printf("Erasing %s block %u (0x%05x..0x%05x)...\n",
           mtd_path, (unsigned)block_index, block_off, block_off + info.erasesize - 1U);
    if (ioctl(fd, MEMERASE, &eb) < 0) {
        fprintf(stderr, "ERROR: MEMERASE failed: %s\n", strerror(errno));
        free(cur_mtd0); free(new_block4); free(expected_mtd0);
        close(fd);
        return 2;
    }

    printf("Writing %u bytes to %s offset 0x%05x...\n",
           info.erasesize, mtd_path, block_off);
    if (pwrite_exact(fd, new_block4, EXPECTED_ERASE_SIZE, (off_t)block_off) < 0) {
        fprintf(stderr, "CRITICAL: pwrite failed (%s) — DO NOT REBOOT!\n", strerror(errno));
        free(cur_mtd0); free(new_block4); free(expected_mtd0);
        close(fd);
        return 2;
    }

    if (fsync(fd) < 0) {
        fprintf(stderr, "WARNING: fsync(%s) returned %s\n", mtd_path, strerror(errno));
    }
    close(fd);
    sync();

    int rfd = open(mtd_path, O_RDONLY);
    if (rfd < 0) {
        fprintf(stderr, "CRITICAL: reopen(%s, O_RDONLY) failed (%s) — DO NOT REBOOT!\n",
                mtd_path, strerror(errno));
        free(cur_mtd0); free(new_block4); free(expected_mtd0);
        return 2;
    }
    uint8_t *readback = malloc(EXPECTED_MTD0_SIZE);
    if (!readback) {
        fprintf(stderr, "CRITICAL: out of memory for readback — DO NOT REBOOT!\n");
        close(rfd);
        free(cur_mtd0); free(new_block4); free(expected_mtd0);
        return 2;
    }
    if (pread_exact(rfd, readback, EXPECTED_MTD0_SIZE, 0) < 0) {
        fprintf(stderr, "CRITICAL: post-write readback failed (%s) — DO NOT REBOOT!\n",
                strerror(errno));
        free(readback); close(rfd);
        free(cur_mtd0); free(new_block4); free(expected_mtd0);
        return 2;
    }
    close(rfd);

    char rb_sha[65];
    sha256_hex(readback, EXPECTED_MTD0_SIZE, rb_sha);
    if (strcmp(rb_sha, expect_new) != 0 ||
        memcmp(readback, expected_mtd0, EXPECTED_MTD0_SIZE) != 0) {
        fprintf(stderr, "CRITICAL: POST-WRITE READBACK MISMATCH — DO NOT REBOOT!\n");
        fprintf(stderr, "  readback sha256: %s\n", rb_sha);
        fprintf(stderr, "  expected sha256: %s\n", expect_new);
        if (memcmp(readback, cur_mtd0, EXPECTED_MTD0_SIZE) == 0) {
            fprintf(stderr, "  DIAGNOSIS: flash is STILL IDENTICAL to pre-write contents (likely hardware WP).\n");
        } else {
            fprintf(stderr, "  DIAGNOSIS: PARTIAL OR CORRUPTED WRITE! Restore block 4 while SSH is live!\n");
        }
        free(readback);
        free(cur_mtd0); free(new_block4); free(expected_mtd0);
        return 2;
    }

    printf("WRITE_AND_VERIFY_PASS: readback sha256=%s\n", rb_sha);
    free(readback);
    free(cur_mtd0); free(new_block4); free(expected_mtd0);
    return 0;
}
