#ifndef TC002_SHA256_H
#define TC002_SHA256_H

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
void sha256_final(sha256_ctx_t *ctx, uint8_t hash[32]);

void sha256_digest_to_hex(const uint8_t digest[32], char out_hex[65]);
void sha256_hex(const uint8_t *buf, size_t len, char out_hex[65]);
int sha256_file_hex(const char *path, char out_hex[65]);
int is_valid_sha256_hex(const char *s, char norm_out[65]);

uint32_t crc32_ieee(const uint8_t *buf, size_t len);
uint32_t read_le32(const uint8_t *p);
void write_le32(uint8_t *p, uint32_t v);

#endif /* TC002_SHA256_H */
