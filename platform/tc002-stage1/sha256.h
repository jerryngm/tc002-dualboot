#ifndef TC002_STAGE1_SHA256_H
#define TC002_STAGE1_SHA256_H

#include <stddef.h>
#include <stdint.h>

typedef struct {
    uint32_t state[8];
    uint64_t bitlen;
    uint8_t data[64];
    size_t datalen;
} sha256_ctx_t;

void sha256_init(sha256_ctx_t *ctx);
void sha256_update(sha256_ctx_t *ctx, const uint8_t *data, size_t len);
void sha256_final(sha256_ctx_t *ctx, uint8_t out[32]);
void sha256_final_hex(sha256_ctx_t *ctx, char out_hex[65]);

void sha256_buf_hex(const uint8_t *data, size_t len, char out_hex[65]);
int sha256_file_hex(const char *path, char out_hex[65]);

int sha256_normalize_hex(const char *in, char out_hex[65]);
int sha256_hex_eq(const char *a, const char *b);

#endif /* TC002_STAGE1_SHA256_H */
