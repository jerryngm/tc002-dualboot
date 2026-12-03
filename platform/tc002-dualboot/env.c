#define _GNU_SOURCE
#include "env.h"
#include "sha256.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static const char *const MMA_HEAP_PREFIX = "mma_heap=";
static const char *const MMA_HEAP_STOCK_TOK = "mma_heap=mma_heap_name0,miu=0,sz=0x1800000";
static const char *const MMA_HEAP_UNLOCK_TOK = "mma_heap=mma_heap_name0,miu=0,sz=0x800000";
static const char *const INIT_STOCK_TOK = "init=/sbin/init";
static const char *const INIT_HOOK_TOK = "init=/bin/sh";
static const char *const HOOK_MARKER = " -- -c ";

typedef struct {
    const char *items[256];
    size_t count;
} env_entries_t;

const char *env_state_str(env_state_t s) {
    switch (s) {
        case ENV_STATE_FACTORY:     return "factory";
        case ENV_STATE_INSTALLED:   return "installed";
        case ENV_STATE_FOREIGN_ENV: return "foreign-env";
        case ENV_STATE_UNKNOWN:
        default:                    return "unknown";
    }
}

int env_is_uboot_tail_nonempty(const uint8_t *block4) {
    int all_zero = 1;
    int all_ff = 1;
    for (size_t i = 0; i < ENV_OFFSET_IN_BLOCK4; i++) {
        if (block4[i] != 0x00U) all_zero = 0;
        if (block4[i] != 0xFFU) all_ff = 0;
        if (!all_zero && !all_ff) return 1;
    }
    return 0;
}

int env_has_ipl_header(const uint8_t *mtd0) {
    return memcmp(mtd0 + 4, "IPL_", 4) == 0;
}

static int is_ws(char c) {
    return c == ' ' || c == '\t' || c == '\r' || c == '\n';
}

/* Count exact whitespace-delimited tokens in s[0..len), optionally returning first match pointer. */
static size_t count_exact_token(const char *s, size_t len, const char *tok, const char **first_out) {
    size_t tlen = strlen(tok);
    size_t count = 0;
    size_t i = 0;
    if (first_out) *first_out = NULL;

    while (i < len) {
        while (i < len && is_ws(s[i])) i++;
        if (i >= len) break;
        size_t start = i;
        while (i < len && !is_ws(s[i])) i++;
        size_t wlen = i - start;
        if (wlen == tlen && memcmp(s + start, tok, tlen) == 0) {
            if (count == 0 && first_out) *first_out = s + start;
            count++;
        }
    }
    return count;
}

/* Count whitespace-delimited tokens starting with prefix in s[0..len), optionally returning first match & its length. */
static size_t count_prefix_token(const char *s, size_t len, const char *prefix,
                                 const char **first_out, size_t *first_len_out) {
    size_t plen = strlen(prefix);
    size_t count = 0;
    size_t i = 0;
    if (first_out) *first_out = NULL;
    if (first_len_out) *first_len_out = 0;

    while (i < len) {
        while (i < len && is_ws(s[i])) i++;
        if (i >= len) break;
        size_t start = i;
        while (i < len && !is_ws(s[i])) i++;
        size_t wlen = i - start;
        if (wlen >= plen && memcmp(s + start, prefix, plen) == 0) {
            if (count == 0) {
                if (first_out) *first_out = s + start;
                if (first_len_out) *first_len_out = wlen;
            }
            count++;
        }
    }
    return count;
}

static mma_heap_state_t classify_mma_heap(const char *s, size_t len) {
    const char *tok = NULL;
    size_t tok_len = 0;
    size_t n = count_prefix_token(s, len, MMA_HEAP_PREFIX, &tok, &tok_len);
    if (n != 1 || !tok) {
        return MMA_HEAP_UNRECOGNIZED;
    }
    if (tok_len == strlen(MMA_HEAP_STOCK_TOK) &&
        memcmp(tok, MMA_HEAP_STOCK_TOK, tok_len) == 0) {
        return MMA_HEAP_STOCK;
    }
    if (tok_len == strlen(MMA_HEAP_UNLOCK_TOK) &&
        memcmp(tok, MMA_HEAP_UNLOCK_TOK, tok_len) == 0) {
        return MMA_HEAP_UNLOCKED;
    }
    return MMA_HEAP_UNRECOGNIZED;
}

int env_select_redund(const uint8_t *env0, const uint8_t *env1, env_redund_info_t *out) {
    memset(out, 0, sizeof(*out));
    uint32_t stored0 = read_le32(env0);
    uint32_t stored1 = read_le32(env1);
    uint32_t calc0 = crc32_ieee(env0 + 5, ENV_PAYLOAD_SIZE);
    uint32_t calc1 = crc32_ieee(env1 + 5, ENV_PAYLOAD_SIZE);

    out->crc0 = stored0;
    out->crc1 = stored1;
    out->crc0_ok = (stored0 == calc0);
    out->crc1_ok = (stored1 == calc1);
    out->flag0 = env0[4];
    out->flag1 = env1[4];
    out->copies_differ = (memcmp(env0, env1, ENV_SIZE) != 0);

    if (!out->crc0_ok && !out->crc1_ok) {
        return -1;
    }
    if (out->crc0_ok && !out->crc1_ok) {
        out->active_copy = 0;
        out->secondary_corrupt = 1;
        return 0;
    }
    if (!out->crc0_ok && out->crc1_ok) {
        out->active_copy = 1;
        out->secondary_corrupt = 1;
        return 0;
    }

    /* Both CRC32 valid: U-Boot env_import_redund() rolling 8-bit serial counter */
    if (out->flag0 == out->flag1) {
        out->active_copy = 0;
    } else if (out->flag0 == 255U && out->flag1 == 0U) {
        out->active_copy = 1;
    } else if (out->flag1 == 255U && out->flag0 == 0U) {
        out->active_copy = 0;
    } else if (out->flag0 > out->flag1) {
        out->active_copy = 0;
    } else {
        out->active_copy = 1;
    }
    return 0;
}

static int parse_env_entries(const uint8_t *env_block, env_entries_t *entries) {
    memset(entries, 0, sizeof(*entries));
    size_t pos = 5;
    if (env_block[pos] == '\0') {
        return -1; /* Empty environment */
    }
    int found_term = 0;
    while (pos < ENV_SIZE) {
        if (env_block[pos] == '\0') {
            found_term = 1;
            break;
        }
        const char *entry = (const char *)(env_block + pos);
        size_t avail = ENV_SIZE - pos;
        size_t slen = strnlen(entry, avail);
        if (slen == avail) {
            return -1; /* Unterminated string before end of 4KB block */
        }
        if (entries->count >= (sizeof(entries->items) / sizeof(entries->items[0]))) {
            return -1; /* Too many entries */
        }
        entries->items[entries->count++] = entry;
        pos += slen + 1;
    }
    return found_term ? 0 : -1;
}

static int serialize_env_block(const char *const *entries, size_t count, uint8_t out_env[ENV_SIZE]) {
    uint8_t *payload = out_env + 5;
    memset(payload, 0, ENV_PAYLOAD_SIZE);

    size_t pos = 0;
    for (size_t i = 0; i < count; i++) {
        size_t len = strlen(entries[i]);
        /* Need len + 1 (entry NUL) + 1 (final extra NUL for \0\0) */
        if (pos + len + 2 > ENV_PAYLOAD_SIZE) {
            return -1;
        }
        memcpy(payload + pos, entries[i], len);
        pos += len;
        payload[pos++] = '\0';
    }
    /* Final terminating NUL (already zeroed, set explicitly for clarity) */
    if (pos + 1 > ENV_PAYLOAD_SIZE) {
        return -1;
    }
    payload[pos] = '\0';

    uint32_t crc = crc32_ieee(payload, ENV_PAYLOAD_SIZE);
    write_le32(out_env, crc);
    out_env[4] = 0x00U;
    return 0;
}

static int validate_installed_bootargs(const char *val, char *reason, size_t rlen) {
    size_t vlen = strlen(val);
    if (vlen >= BOOTARGS_MAX_LEN) {
        snprintf(reason, rlen, "bootargs length %zu >= %u", vlen, BOOTARGS_MAX_LEN);
        return -1;
    }

    const char *hook_pos = strstr(val, HOOK_MARKER);
    if (!hook_pos) {
        snprintf(reason, rlen, "missing L0 hook marker");
        return -1;
    }

    size_t suffix_len = strlen(L0_HOOK_V1_SUFFIX);
    if ((size_t)(hook_pos - val) + suffix_len != vlen ||
        strcmp(hook_pos, L0_HOOK_V1_SUFFIX) != 0) {
        snprintf(reason, rlen, "unrecognized or non-terminal -- -c hook script");
        return -1;
    }

    /* Hard invariant: zero '=' characters follow " -- -c " */
    if (strchr(hook_pos + strlen(HOOK_MARKER), '=') != NULL) {
        snprintf(reason, rlen, "unexpected '=' character after -- -c");
        return -1;
    }

    size_t prefix_len = (size_t)(hook_pos - val);

    /* Hard invariant: mtdparts= precedes " -- -c " */
    const char *mtdparts_pos = NULL;
    if (count_prefix_token(val, prefix_len, "mtdparts=", &mtdparts_pos, NULL) < 1 || !mtdparts_pos) {
        snprintf(reason, rlen, "mtdparts= missing before -- -c");
        return -1;
    }

    /* No stray "--" token before our hook */
    if (count_exact_token(val, prefix_len, "--", NULL) != 0) {
        snprintf(reason, rlen, "unexpected '--' token before L0 hook");
        return -1;
    }

    /* Exactly one init=/bin/sh and zero init=/sbin/init before hook */
    if (count_exact_token(val, prefix_len, INIT_HOOK_TOK, NULL) != 1 ||
        count_exact_token(val, prefix_len, INIT_STOCK_TOK, NULL) != 0) {
        snprintf(reason, rlen, "expected single init=/bin/sh and zero init=/sbin/init");
        return -1;
    }

    return 0;
}

int env_analyze_mtd0(const uint8_t *mtd0, env_analysis_t *out) {
    memset(out, 0, sizeof(*out));
    out->state = ENV_STATE_UNKNOWN;
    out->has_ipl_header = env_has_ipl_header(mtd0);
    out->uboot_tail_nonempty = env_is_uboot_tail_nonempty(mtd0 + BLOCK4_OFFSET);

    const uint8_t *env0 = mtd0 + ENV0_OFFSET;
    const uint8_t *env1 = mtd0 + ENV1_OFFSET;
    int redund_rc = env_select_redund(env0, env1, &out->redund);

    if (!out->has_ipl_header) {
        snprintf(out->reason, sizeof(out->reason), "foreign or corrupt U-Boot: missing IPL_ header at 0x04");
        return 0;
    }
    if (!out->uboot_tail_nonempty) {
        snprintf(out->reason, sizeof(out->reason), "corrupt block 4: U-Boot tail 0x40000..0x4DFFF is empty");
        return 0;
    }
    if (redund_rc != 0) {
        snprintf(out->reason, sizeof(out->reason), "both ENV copies (0x4E000 and 0x4F000) failed CRC32");
        return 0;
    }

    const uint8_t *active = (out->redund.active_copy == 0) ? env0 : env1;
    env_entries_t entries;
    if (parse_env_entries(active, &entries) != 0) {
        snprintf(out->reason, sizeof(out->reason), "active ENV copy %d structurally malformed", out->redund.active_copy);
        return 0;
    }

    const char *bootargs_val = NULL;
    size_t bootargs_count = 0;
    for (size_t i = 0; i < entries.count; i++) {
        if (strncmp(entries.items[i], "bootargs=", 9) == 0) {
            bootargs_val = entries.items[i] + 9;
            bootargs_count++;
        } else if (strncmp(entries.items[i], "ethaddr=", 8) == 0 && out->ethaddr[0] == '\0') {
            snprintf(out->ethaddr, sizeof(out->ethaddr), "%s", entries.items[i] + 8);
        }
    }

    if (bootargs_count != 1 || !bootargs_val) {
        out->state = ENV_STATE_FOREIGN_ENV;
        snprintf(out->reason, sizeof(out->reason), "expected exactly 1 bootargs= entry, found %zu", bootargs_count);
        return 0;
    }

    snprintf(out->bootargs, sizeof(out->bootargs), "%s", bootargs_val);
    size_t vlen = strlen(bootargs_val);

    const char *hook_pos = strstr(bootargs_val, HOOK_MARKER);
    size_t inspect_len = hook_pos ? (size_t)(hook_pos - bootargs_val) : vlen;

    out->mma_heap = classify_mma_heap(bootargs_val, inspect_len);
    out->ram_unlocked = (out->mma_heap == MMA_HEAP_UNLOCKED) ? 1 : 0;

    if (hook_pos) {
        char hook_reason[256] = {0};
        if (validate_installed_bootargs(bootargs_val, hook_reason, sizeof(hook_reason)) == 0) {
            out->state = ENV_STATE_INSTALLED;
            out->hook_version = 1;
            snprintf(out->reason, sizeof(out->reason), "L0 hook v1 installed");
        } else {
            out->state = ENV_STATE_FOREIGN_ENV;
            out->hook_version = 0;
            snprintf(out->reason, sizeof(out->reason), "foreign ENV hook: %s", hook_reason);
        }
        return 0;
    }

    /* No -- -c marker: check if clean factory bootargs */
    if (count_prefix_token(bootargs_val, vlen, "mtdparts=", NULL, NULL) < 1) {
        out->state = ENV_STATE_FOREIGN_ENV;
        snprintf(out->reason, sizeof(out->reason), "bootargs missing mtdparts=");
        return 0;
    }
    if (count_exact_token(bootargs_val, vlen, "--", NULL) != 0) {
        out->state = ENV_STATE_FOREIGN_ENV;
        snprintf(out->reason, sizeof(out->reason), "bootargs contains unexpected '--' token");
        return 0;
    }
    size_t n_stock_init = count_exact_token(bootargs_val, vlen, INIT_STOCK_TOK, NULL);
    size_t n_hook_init = count_exact_token(bootargs_val, vlen, INIT_HOOK_TOK, NULL);
    if (n_stock_init == 1 && n_hook_init == 0) {
        out->state = ENV_STATE_FACTORY;
        out->hook_version = 0;
        snprintf(out->reason, sizeof(out->reason), "stock factory ENV");
        return 0;
    }

    out->state = ENV_STATE_FOREIGN_ENV;
    snprintf(out->reason, sizeof(out->reason),
             "bootargs has unsupported init= configuration (init=/sbin/init=%zu, init=/bin/sh=%zu)",
             n_stock_init, n_hook_init);
    return 0;
}

int env_validate_backup_for_restore(const uint8_t *backup_mtd0, char *errbuf, size_t errlen) {
    if (!env_is_uboot_tail_nonempty(backup_mtd0 + BLOCK4_OFFSET)) {
        snprintf(errbuf, errlen, "backup block 4 U-Boot tail [0x40000..0x4DFFF] is all 0x00 or 0xFF");
        return -1;
    }

    env_redund_info_t redund;
    if (env_select_redund(backup_mtd0 + ENV0_OFFSET, backup_mtd0 + ENV1_OFFSET, &redund) != 0) {
        snprintf(errbuf, errlen, "backup block 4 ENV failed CRC32 on both copies");
        return -1;
    }

    const uint8_t *active = (redund.active_copy == 0) ? (backup_mtd0 + ENV0_OFFSET)
                                                      : (backup_mtd0 + ENV1_OFFSET);
    env_entries_t entries;
    if (parse_env_entries(active, &entries) != 0) {
        snprintf(errbuf, errlen, "backup block 4 active ENV copy %d is structurally malformed",
                 redund.active_copy);
        return -1;
    }

    const char *bootargs_val = NULL;
    size_t bootargs_count = 0;
    for (size_t i = 0; i < entries.count; i++) {
        if (strncmp(entries.items[i], "bootargs=", 9) == 0) {
            bootargs_val = entries.items[i] + 9;
            bootargs_count++;
        }
    }
    if (bootargs_count != 1 || !bootargs_val) {
        snprintf(errbuf, errlen, "backup block 4 ENV expected 1 bootargs=, found %zu", bootargs_count);
        return -1;
    }
    if (count_prefix_token(bootargs_val, strlen(bootargs_val), "mtdparts=", NULL, NULL) < 1) {
        snprintf(errbuf, errlen, "backup block 4 bootargs missing mtdparts=");
        return -1;
    }

    return 0;
}

/* Replace one exact token within prefix s[0..prefix_len), preserving rest of string s[prefix_len..]. */
static int replace_exact_token_in_range(
    const char *src,
    size_t range_len,
    const char *old_tok,
    const char *new_tok,
    char *dst,
    size_t dst_cap
) {
    const char *match = NULL;
    size_t n = count_exact_token(src, range_len, old_tok, &match);
    if (n != 1 || !match) return -1;

    size_t before_len = (size_t)(match - src);
    size_t old_len = strlen(old_tok);
    size_t new_len = strlen(new_tok);
    const char *after = match + old_len;
    size_t after_len = strlen(after);

    if (before_len + new_len + after_len + 1 > dst_cap) return -1;

    memcpy(dst, src, before_len);
    memcpy(dst + before_len, new_tok, new_len);
    memcpy(dst + before_len + new_len, after, after_len + 1);
    return 0;
}

int env_build_patched_mtd0(
    const uint8_t *cur_mtd0,
    env_op_t op,
    env_ram_mode_t ram_mode,
    env_plan_t *plan_out,
    uint8_t *new_mtd0_out,
    char *errbuf,
    size_t errlen
) {
    memset(plan_out, 0, sizeof(*plan_out));
    sha256_hex(cur_mtd0, MTD0_SIZE, plan_out->current_mtd0_sha256);

    env_analysis_t analysis;
    env_analyze_mtd0(cur_mtd0, &analysis);
    plan_out->state = analysis.state;
    plan_out->ram_unlocked_current = analysis.ram_unlocked;
    snprintf(plan_out->bootargs_before, sizeof(plan_out->bootargs_before), "%s", analysis.bootargs);

    if (analysis.state != ENV_STATE_FACTORY && analysis.state != ENV_STATE_INSTALLED) {
        snprintf(errbuf, errlen, "cannot patch ENV in state '%s': %s",
                 env_state_str(analysis.state), analysis.reason);
        return -1;
    }

    char working[ENV_SIZE];
    char tmp[ENV_SIZE];
    snprintf(working, sizeof(working), "%s", analysis.bootargs);

    int expect_installed = (op == ENV_OP_INSTALL) || (analysis.state == ENV_STATE_INSTALLED);

    /* Step 1: Apply L0 hook v1 if installing on factory */
    if (op == ENV_OP_INSTALL && analysis.state == ENV_STATE_FACTORY) {
        if (replace_exact_token_in_range(working, strlen(working),
                                         INIT_STOCK_TOK, INIT_HOOK_TOK,
                                         tmp, sizeof(tmp)) != 0) {
            snprintf(errbuf, errlen, "failed to replace init=/sbin/init in-place");
            return -1;
        }
        /* Trim trailing spaces before appending " -- -c ..." */
        size_t tlen = strlen(tmp);
        while (tlen > 0 && tmp[tlen - 1] == ' ') {
            tmp[--tlen] = '\0';
        }
        size_t slen = strlen(L0_HOOK_V1_SUFFIX);
        if (tlen + slen + 1 > sizeof(working)) {
            snprintf(errbuf, errlen, "patched bootargs exceeds buffer");
            return -1;
        }
        memcpy(working, tmp, tlen);
        memcpy(working + tlen, L0_HOOK_V1_SUFFIX, slen + 1);
    }

    /* Step 2: Apply optional RAM unlock/lock toggle */
    int ram_target = analysis.ram_unlocked;
    if (ram_mode == ENV_RAM_UNLOCK || ram_mode == ENV_RAM_LOCK) {
        if (analysis.mma_heap == MMA_HEAP_UNRECOGNIZED) {
            snprintf(errbuf, errlen,
                     "unrecognized or missing mma_heap format in bootargs; refusing RAM toggle");
            return -1;
        }
        const char *hook_pos = strstr(working, HOOK_MARKER);
        size_t range_len = hook_pos ? (size_t)(hook_pos - working) : strlen(working);

        if (ram_mode == ENV_RAM_UNLOCK) {
            ram_target = 1;
            if (analysis.mma_heap == MMA_HEAP_STOCK) {
                if (replace_exact_token_in_range(working, range_len,
                                                 MMA_HEAP_STOCK_TOK, MMA_HEAP_UNLOCK_TOK,
                                                 tmp, sizeof(tmp)) != 0) {
                    snprintf(errbuf, errlen, "failed to patch mma_heap to 0x800000");
                    return -1;
                }
                snprintf(working, sizeof(working), "%s", tmp);
            }
        } else { /* ENV_RAM_LOCK */
            ram_target = 0;
            if (analysis.mma_heap == MMA_HEAP_UNLOCKED) {
                if (replace_exact_token_in_range(working, range_len,
                                                 MMA_HEAP_UNLOCK_TOK, MMA_HEAP_STOCK_TOK,
                                                 tmp, sizeof(tmp)) != 0) {
                    snprintf(errbuf, errlen, "failed to patch mma_heap to 0x1800000");
                    return -1;
                }
                snprintf(working, sizeof(working), "%s", tmp);
            }
        }
    }

    plan_out->ram_unlocked_target = ram_target;
    snprintf(plan_out->bootargs_after, sizeof(plan_out->bootargs_after), "%s", working);

    /* Step 3: Check for idempotent no-op */
    if (strcmp(analysis.bootargs, working) == 0 &&
        (op == ENV_OP_RAM_UNLOCK || analysis.state == ENV_STATE_INSTALLED)) {
        plan_out->is_noop = 1;
        snprintf(plan_out->action, sizeof(plan_out->action), "noop");
        snprintf(plan_out->expected_mtd0_sha256, sizeof(plan_out->expected_mtd0_sha256),
                 "%s", plan_out->current_mtd0_sha256);
        plan_out->uboot_tail_invariant = 1;
        if (new_mtd0_out) {
            memcpy(new_mtd0_out, cur_mtd0, MTD0_SIZE);
        }
        return 0;
    }

    /* Step 4: Enforce hard bootargs invariants */
    if (strlen(working) >= BOOTARGS_MAX_LEN) {
        snprintf(errbuf, errlen, "resulting bootargs length %zu >= %u byte limit",
                 strlen(working), BOOTARGS_MAX_LEN);
        return -1;
    }
    if (expect_installed) {
        char hook_err[256] = {0};
        if (validate_installed_bootargs(working, hook_err, sizeof(hook_err)) != 0) {
            snprintf(errbuf, errlen, "split-placement invariant failed: %s", hook_err);
            return -1;
        }
    } else {
        if (count_prefix_token(working, strlen(working), "mtdparts=", NULL, NULL) < 1) {
            snprintf(errbuf, errlen, "resulting bootargs missing mtdparts=");
            return -1;
        }
    }

    /* Step 5: Rebuild active ENV with replaced bootargs= entry */
    const uint8_t *active = (analysis.redund.active_copy == 0)
                                ? (cur_mtd0 + ENV0_OFFSET)
                                : (cur_mtd0 + ENV1_OFFSET);
    env_entries_t entries;
    if (parse_env_entries(active, &entries) != 0) {
        snprintf(errbuf, errlen, "failed to re-parse active ENV");
        return -1;
    }

    char new_bootargs_entry[ENV_SIZE + 16];
    int n_written = snprintf(new_bootargs_entry, sizeof(new_bootargs_entry), "bootargs=%s", working);
    if (n_written < 0 || (size_t)n_written >= sizeof(new_bootargs_entry)) {
        snprintf(errbuf, errlen, "bootargs= entry overflow");
        return -1;
    }

    const char *new_items[256];
    size_t replaced = 0;
    for (size_t i = 0; i < entries.count; i++) {
        if (strncmp(entries.items[i], "bootargs=", 9) == 0) {
            new_items[i] = new_bootargs_entry;
            replaced++;
        } else {
            new_items[i] = entries.items[i];
        }
    }
    if (replaced != 1) {
        snprintf(errbuf, errlen, "expected 1 bootargs= replacement, got %zu", replaced);
        return -1;
    }

    uint8_t new_env[ENV_SIZE];
    if (serialize_env_block(new_items, entries.count, new_env) != 0) {
        snprintf(errbuf, errlen, "serialized ENV exceeds 4 KiB page");
        return -1;
    }

    uint8_t *built = new_mtd0_out ? new_mtd0_out : (uint8_t *)malloc(MTD0_SIZE);
    if (!built) {
        snprintf(errbuf, errlen, "out of memory");
        return -1;
    }

    /* Preserve blocks 0..3 and block-4 U-Boot tail [0x40000..0x4DFFF] byte-for-byte */
    memcpy(built, cur_mtd0, ENV0_OFFSET);
    /* Write both redundant ENV copies identically with flag = 0x00 */
    memcpy(built + ENV0_OFFSET, new_env, ENV_SIZE);
    memcpy(built + ENV1_OFFSET, new_env, ENV_SIZE);

    plan_out->uboot_tail_invariant =
        (memcmp(cur_mtd0 + BLOCK4_OFFSET, built + BLOCK4_OFFSET, ENV_OFFSET_IN_BLOCK4) == 0) ? 1 : 0;
    if (!plan_out->uboot_tail_invariant) {
        if (!new_mtd0_out) free(built);
        snprintf(errbuf, errlen, "INTERNAL ERROR: U-Boot tail invariant violated");
        return -1;
    }

    /* Self-check rebuilt mtd0 */
    env_analysis_t post;
    env_analyze_mtd0(built, &post);
    env_state_t want_state = expect_installed ? ENV_STATE_INSTALLED : ENV_STATE_FACTORY;
    if (post.state != want_state || post.ram_unlocked != ram_target) {
        if (!new_mtd0_out) free(built);
        snprintf(errbuf, errlen, "INTERNAL ERROR: post-build validation failed (state=%s ram=%d)",
                 env_state_str(post.state), post.ram_unlocked);
        return -1;
    }

    sha256_hex(built, MTD0_SIZE, plan_out->expected_mtd0_sha256);
    if (!new_mtd0_out) free(built);

    if (op == ENV_OP_INSTALL) {
        if (analysis.state == ENV_STATE_FACTORY) {
            snprintf(plan_out->action, sizeof(plan_out->action), "install");
        } else {
            snprintf(plan_out->action, sizeof(plan_out->action),
                     ram_target ? "ram-unlock" : "ram-lock");
        }
    } else {
        snprintf(plan_out->action, sizeof(plan_out->action),
                 ram_target ? "ram-unlock" : "ram-lock");
    }

    return 0;
}
