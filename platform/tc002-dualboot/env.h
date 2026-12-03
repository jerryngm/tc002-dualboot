#ifndef TC002_ENV_H
#define TC002_ENV_H

#include <stddef.h>
#include <stdint.h>

#define MTD0_SIZE            0x50000U
#define MTD_BLOCK_SIZE       0x10000U
#define BLOCK4_OFFSET        0x40000U
#define ENV_OFFSET_IN_BLOCK4 0x0E000U
#define ENV0_OFFSET          0x4E000U
#define ENV1_OFFSET          0x4F000U
#define ENV_SIZE             0x01000U
#define ENV_PAYLOAD_SIZE     (ENV_SIZE - 5U)
#define BOOTARGS_MAX_LEN     900U

#define L0_HOOK_V1_SUFFIX \
    " -- -c \"(/bin/mount -t jffs2 mtd:data /data || /bin/mount -t jffs2 /dev/mtdblock6 /data); " \
    "[ -x /data/tc002/stage1 ] && /data/tc002/stage1 --probe && exec /data/tc002/stage1; " \
    "/bin/umount /data; exec /sbin/init\""

typedef enum {
    ENV_STATE_UNKNOWN = 0,
    ENV_STATE_FACTORY = 1,
    ENV_STATE_INSTALLED = 2,
    ENV_STATE_FOREIGN_ENV = 3
} env_state_t;

typedef enum {
    MMA_HEAP_UNRECOGNIZED = 0,
    MMA_HEAP_STOCK = 1,
    MMA_HEAP_UNLOCKED = 2
} mma_heap_state_t;

typedef enum {
    ENV_OP_INSTALL = 0,
    ENV_OP_RAM_UNLOCK = 1
} env_op_t;

typedef enum {
    ENV_RAM_KEEP = 0,
    ENV_RAM_UNLOCK = 1,
    ENV_RAM_LOCK = 2
} env_ram_mode_t;

typedef struct {
    int crc0_ok;
    int crc1_ok;
    uint32_t crc0;
    uint32_t crc1;
    uint8_t flag0;
    uint8_t flag1;
    int active_copy;       /* 0 or 1 */
    int secondary_corrupt; /* 1 if exactly one copy failed CRC32 */
    int copies_differ;     /* 1 if raw env0 != env1 */
} env_redund_info_t;

typedef struct {
    env_state_t state;
    int hook_version;
    mma_heap_state_t mma_heap;
    int ram_unlocked;
    int has_ipl_header;
    int uboot_tail_nonempty;
    env_redund_info_t redund;
    char bootargs[ENV_SIZE];
    char ethaddr[64];
    char reason[256];
} env_analysis_t;

typedef struct {
    env_state_t state;
    char action[32];
    int is_noop;
    int ram_unlocked_current;
    int ram_unlocked_target;
    char bootargs_before[ENV_SIZE];
    char bootargs_after[ENV_SIZE];
    char current_mtd0_sha256[65];
    char expected_mtd0_sha256[65];
    int uboot_tail_invariant;
} env_plan_t;

const char *env_state_str(env_state_t s);
int env_is_uboot_tail_nonempty(const uint8_t *block4);
int env_has_ipl_header(const uint8_t *mtd0);

int env_select_redund(const uint8_t *env0, const uint8_t *env1, env_redund_info_t *out);
int env_analyze_mtd0(const uint8_t *mtd0, env_analysis_t *out);
int env_validate_backup_for_restore(const uint8_t *backup_mtd0, char *errbuf, size_t errlen);

int env_build_patched_mtd0(
    const uint8_t *cur_mtd0,
    env_op_t op,
    env_ram_mode_t ram_mode,
    env_plan_t *plan_out,
    uint8_t *new_mtd0_out,
    char *errbuf,
    size_t errlen
);

#endif /* TC002_ENV_H */
