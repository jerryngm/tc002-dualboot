#define _GNU_SOURCE
#include "env.h"
#include "mtd.h"
#include "sha256.h"

#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>

static int g_pass = 0;
static int g_fail = 0;

#define CHECK(cond, fmt, ...)                                                      \
    do {                                                                           \
        if (!(cond)) {                                                             \
            fprintf(stderr, "FAIL [%s:%d]: " fmt "\n", __func__, __LINE__,         \
                    ##__VA_ARGS__);                                                \
            g_fail++;                                                              \
            return;                                                                \
        }                                                                          \
    } while (0)

#define PASS_TEST()                                                                \
    do {                                                                           \
        printf("PASS: %s\n", __func__);                                            \
        g_pass++;                                                                  \
    } while (0)

static const char *g_fixtures_dir = NULL;
static const char *g_cli_bin = NULL;

static void load_fixture(const char *name, uint8_t buf[MTD0_SIZE]) {
    char path[512];
    char err[256] = {0};
    snprintf(path, sizeof(path), "%s/%s", g_fixtures_dir, name);
    if (mtd_read_file_exact(path, buf, MTD0_SIZE, err, sizeof(err)) != 0) {
        fprintf(stderr, "FATAL: cannot load fixture %s: %s\n", path, err);
        exit(1);
    }
}

static int write_file_bytes(const char *path, const void *data, size_t len, mode_t mode) {
    int fd = open(path, O_WRONLY | O_CREAT | O_TRUNC, mode);
    if (fd < 0) return -1;
    const uint8_t *p = (const uint8_t *)data;
    size_t off = 0;
    while (off < len) {
        ssize_t w = write(fd, p + off, len - off);
        if (w < 0) {
            if (errno == EINTR) continue;
            close(fd);
            return -1;
        }
        off += (size_t)w;
    }
    close(fd);
    return 0;
}

static int copy_fixture_to(const char *fixture_name, const char *dst_path) {
    uint8_t *buf = (uint8_t *)malloc(MTD0_SIZE);
    if (!buf) return -1;
    load_fixture(fixture_name, buf);
    int rc = write_file_bytes(dst_path, buf, MTD0_SIZE, 0644);
    free(buf);
    return rc;
}

static int run_cli(char *const argv[], char *stdout_buf, size_t stdout_cap,
                   char *stderr_buf, size_t stderr_cap) {
    int out_pipe[2], err_pipe[2];
    if (pipe(out_pipe) < 0) return -1;
    if (pipe(err_pipe) < 0) {
        close(out_pipe[0]); close(out_pipe[1]);
        return -1;
    }

    pid_t pid = fork();
    if (pid < 0) {
        close(out_pipe[0]); close(out_pipe[1]);
        close(err_pipe[0]); close(err_pipe[1]);
        return -1;
    }
    if (pid == 0) {
        dup2(out_pipe[1], STDOUT_FILENO);
        dup2(err_pipe[1], STDERR_FILENO);
        close(out_pipe[0]); close(out_pipe[1]);
        close(err_pipe[0]); close(err_pipe[1]);
        execv(argv[0], argv);
        _exit(127);
    }

    close(out_pipe[1]);
    close(err_pipe[1]);

    size_t out_n = 0, err_n = 0;
    if (stdout_buf && stdout_cap > 0) stdout_buf[0] = '\0';
    if (stderr_buf && stderr_cap > 0) stderr_buf[0] = '\0';

    char tmp[512];
    ssize_t r;
    while ((r = read(out_pipe[0], tmp, sizeof(tmp))) > 0) {
        if (stdout_buf && out_n + 1 < stdout_cap) {
            size_t cp = (size_t)r;
            if (out_n + cp >= stdout_cap) cp = stdout_cap - out_n - 1;
            memcpy(stdout_buf + out_n, tmp, cp);
            out_n += cp;
            stdout_buf[out_n] = '\0';
        }
    }
    while ((r = read(err_pipe[0], tmp, sizeof(tmp))) > 0) {
        if (stderr_buf && err_n + 1 < stderr_cap) {
            size_t cp = (size_t)r;
            if (err_n + cp >= stderr_cap) cp = stderr_cap - err_n - 1;
            memcpy(stderr_buf + err_n, tmp, cp);
            err_n += cp;
            stderr_buf[err_n] = '\0';
        }
    }
    close(out_pipe[0]);
    close(err_pipe[0]);

    int status = 0;
    waitpid(pid, &status, 0);
    if (WIFEXITED(status)) return WEXITSTATUS(status);
    return -1;
}

static void setup_fake_root(const char *root_dir, const char *cmdline_text) {
    char p[512];
    mkdir(root_dir, 0755);
    snprintf(p, sizeof(p), "%s/proc", root_dir); mkdir(p, 0755);
    snprintf(p, sizeof(p), "%s/data", root_dir); mkdir(p, 0755);
    snprintf(p, sizeof(p), "%s/dev", root_dir); mkdir(p, 0755);
    snprintf(p, sizeof(p), "%s/dev/mtd", root_dir); mkdir(p, 0755);
    snprintf(p, sizeof(p), "%s/proc/cmdline", root_dir);
    if (cmdline_text) {
        write_file_bytes(p, cmdline_text, strlen(cmdline_text), 0644);
    } else {
        unlink(p);
    }
}

/* ---- Fixture Scenario 1: Stock factory mtd0 (keep-RAM and --unlock-ram) ---- */
static void test_scenario_1_stock_factory(void) {
    uint8_t *cur = (uint8_t *)malloc(MTD0_SIZE);
    uint8_t *patched = (uint8_t *)malloc(MTD0_SIZE);
    CHECK(cur && patched, "oom");
    load_fixture("stock_factory.bin", cur);

    env_analysis_t a;
    env_analyze_mtd0(cur, &a);
    CHECK(a.state == ENV_STATE_FACTORY, "expected factory, got %s", env_state_str(a.state));
    CHECK(a.hook_version == 0, "expected hook_version=0");
    CHECK(a.ram_unlocked == 0, "expected ram_unlocked=0");

    /* 1a: Default keep-RAM install */
    env_plan_t plan;
    char err[256] = {0};
    int rc = env_build_patched_mtd0(cur, ENV_OP_INSTALL, ENV_RAM_KEEP, &plan, patched, err, sizeof(err));
    CHECK(rc == 0, "install keep-ram failed: %s", err);
    CHECK(plan.is_noop == 0, "expected non-noop");
    CHECK(plan.ram_unlocked_current == 0 && plan.ram_unlocked_target == 0, "expected keep-ram");
    CHECK(plan.uboot_tail_invariant == 1, "uboot tail invariant must hold");
    CHECK(memcmp(cur, patched, ENV0_OFFSET) == 0, "bytes [0..0x4DFFF] must be identical");
    CHECK(memcmp(patched + ENV0_OFFSET, patched + ENV1_OFFSET, ENV_SIZE) == 0, "ENV0 must equal ENV1");
    CHECK(patched[ENV0_OFFSET + 4] == 0x00, "ENV0 flag must be 0x00");
    CHECK(patched[ENV1_OFFSET + 4] == 0x00, "ENV1 flag must be 0x00");

    /* Hard split-placement invariants */
    const char *ba = plan.bootargs_after;
    const char *mtdp = strstr(ba, "mtdparts=");
    const char *hook = strstr(ba, " -- -c ");
    CHECK(mtdp != NULL && hook != NULL && mtdp < hook, "mtdparts= must precede -- -c");
    CHECK(strchr(hook + 7, '=') == NULL, "zero '=' allowed after -- -c");
    CHECK(strlen(ba) < 900, "bootargs len %zu must be < 900", strlen(ba));
    CHECK(strstr(ba, "mma_heap=mma_heap_name0,miu=0,sz=0x1800000") != NULL, "default install keeps 0x1800000");

    /* 1b: --unlock-ram install */
    rc = env_build_patched_mtd0(cur, ENV_OP_INSTALL, ENV_RAM_UNLOCK, &plan, patched, err, sizeof(err));
    CHECK(rc == 0, "install unlock-ram failed: %s", err);
    CHECK(plan.ram_unlocked_current == 0 && plan.ram_unlocked_target == 1, "expected unlock-ram");
    CHECK(strstr(plan.bootargs_after, "mma_heap=mma_heap_name0,miu=0,sz=0x800000") != NULL, "expected 0x800000");
    CHECK(strstr(plan.bootargs_after, "0x1800000") == NULL, "old 0x1800000 should be gone");
    CHECK(memcmp(cur, patched, ENV0_OFFSET) == 0, "bytes [0..0x4DFFF] must stay identical");

    free(cur);
    free(patched);
    PASS_TEST();
}

/* ---- Fixture Scenario 2: Already-installed ENV (idempotent) ---- */
static void test_scenario_2_installed_idempotent(void) {
    uint8_t *cur = (uint8_t *)malloc(MTD0_SIZE);
    uint8_t *patched = (uint8_t *)malloc(MTD0_SIZE);
    CHECK(cur && patched, "oom");

    load_fixture("installed_keep_ram.bin", cur);
    env_analysis_t a;
    env_analyze_mtd0(cur, &a);
    CHECK(a.state == ENV_STATE_INSTALLED, "expected installed");
    CHECK(a.hook_version == 1, "expected hook_version=1");
    CHECK(a.ram_unlocked == 0, "expected ram_unlocked=0");

    env_plan_t plan;
    char err[256] = {0};
    int rc = env_build_patched_mtd0(cur, ENV_OP_INSTALL, ENV_RAM_KEEP, &plan, patched, err, sizeof(err));
    CHECK(rc == 0 && plan.is_noop == 1, "expected noop on already installed");
    CHECK(strcmp(plan.action, "noop") == 0, "expected action=noop, got %s", plan.action);
    CHECK(strcmp(plan.current_mtd0_sha256, plan.expected_mtd0_sha256) == 0, "sha must match");

    /* Now check installed_unlock_ram.bin */
    load_fixture("installed_unlock_ram.bin", cur);
    env_analyze_mtd0(cur, &a);
    CHECK(a.state == ENV_STATE_INSTALLED && a.hook_version == 1 && a.ram_unlocked == 1,
          "expected installed + ram_unlocked=1");

    /* ram-unlock --disable toggles back to 0x1800000 while keeping hook v1 */
    rc = env_build_patched_mtd0(cur, ENV_OP_RAM_UNLOCK, ENV_RAM_LOCK, &plan, patched, err, sizeof(err));
    CHECK(rc == 0 && plan.is_noop == 0, "ram-unlock --disable failed: %s", err);
    CHECK(plan.ram_unlocked_current == 1 && plan.ram_unlocked_target == 0, "ram target mismatch");
    env_analyze_mtd0(patched, &a);
    CHECK(a.state == ENV_STATE_INSTALLED && a.ram_unlocked == 0, "post-disable state mismatch");

    free(cur);
    free(patched);
    PASS_TEST();
}

/* ---- Fixture Scenario 3: Post-saveenv rolling 0..255 flags & single-valid-copy ---- */
static void test_scenario_3_saveenv_and_single_copy(void) {
    uint8_t *cur = (uint8_t *)malloc(MTD0_SIZE);
    uint8_t *patched = (uint8_t *)malloc(MTD0_SIZE);
    CHECK(cur && patched, "oom");
    env_analysis_t a;
    env_plan_t plan;
    char err[256] = {0};

    /* 0 vs 1 -> copy 1 (installed, ram=0) */
    load_fixture("saveenv_flag_0_1.bin", cur);
    env_analyze_mtd0(cur, &a);
    CHECK(a.redund.active_copy == 1 && a.state == ENV_STATE_INSTALLED && a.ram_unlocked == 0,
          "flag 0/1 failed: copy=%d state=%s", a.redund.active_copy, env_state_str(a.state));

    /* 2 vs 1 -> copy 0 (installed, ram=1) */
    load_fixture("saveenv_flag_2_1.bin", cur);
    env_analyze_mtd0(cur, &a);
    CHECK(a.redund.active_copy == 0 && a.state == ENV_STATE_INSTALLED && a.ram_unlocked == 1,
          "flag 2/1 failed: copy=%d state=%s", a.redund.active_copy, env_state_str(a.state));

    /* 255 vs 0 wraparound -> copy 1 (installed, ram=1) */
    load_fixture("saveenv_flag_255_0.bin", cur);
    env_analyze_mtd0(cur, &a);
    CHECK(a.redund.active_copy == 1 && a.state == ENV_STATE_INSTALLED && a.ram_unlocked == 1,
          "flag 255/0 wraparound failed: copy=%d state=%s", a.redund.active_copy, env_state_str(a.state));

    /* 0 vs 255 wraparound -> copy 0 (installed, ram=0) */
    load_fixture("saveenv_flag_0_255.bin", cur);
    env_analyze_mtd0(cur, &a);
    CHECK(a.redund.active_copy == 0 && a.state == ENV_STATE_INSTALLED && a.ram_unlocked == 0,
          "flag 0/255 wraparound failed: copy=%d state=%s", a.redund.active_copy, env_state_str(a.state));

    /* Single valid copy 0 -> succeeds, secondary_corrupt=1, patching writes both copies with flag=0 */
    load_fixture("single_valid_env0.bin", cur);
    env_analyze_mtd0(cur, &a);
    CHECK(a.redund.active_copy == 0 && a.redund.secondary_corrupt == 1 && a.state == ENV_STATE_FACTORY,
          "single_valid_env0 failed");
    CHECK(env_build_patched_mtd0(cur, ENV_OP_INSTALL, ENV_RAM_KEEP, &plan, patched, err, sizeof(err)) == 0,
          "patching single_valid_env0 failed: %s", err);
    CHECK(memcmp(patched + ENV0_OFFSET, patched + ENV1_OFFSET, ENV_SIZE) == 0, "both copies must be synced");
    CHECK(patched[ENV0_OFFSET + 4] == 0x00, "flag must reset to 0x00");

    /* Single valid copy 1 -> succeeds, secondary_corrupt=1 */
    load_fixture("single_valid_env1.bin", cur);
    env_analyze_mtd0(cur, &a);
    CHECK(a.redund.active_copy == 1 && a.redund.secondary_corrupt == 1 &&
          a.state == ENV_STATE_INSTALLED && a.ram_unlocked == 1,
          "single_valid_env1 failed");

    free(cur);
    free(patched);
    PASS_TEST();
}

/* ---- Fixture Scenario 4: Extra U-Boot keys & variant mma_heap string ---- */
static void test_scenario_4_extra_keys_variant_mma(void) {
    uint8_t *cur = (uint8_t *)malloc(MTD0_SIZE);
    uint8_t *patched = (uint8_t *)malloc(MTD0_SIZE);
    CHECK(cur && patched, "oom");
    load_fixture("extra_keys_variant_mma.bin", cur);

    env_analysis_t a;
    env_analyze_mtd0(cur, &a);
    CHECK(a.state == ENV_STATE_FACTORY, "variant mma_heap should still classify as factory");
    CHECK(a.mma_heap == MMA_HEAP_UNRECOGNIZED && a.ram_unlocked == 0, "expected unrecognized mma_heap");

    env_plan_t plan;
    char err[256] = {0};
    /* Default keep-ram install MUST SUCCEED and preserve extra keys & variant mma_heap */
    CHECK(env_build_patched_mtd0(cur, ENV_OP_INSTALL, ENV_RAM_KEEP, &plan, patched, err, sizeof(err)) == 0,
          "default install on variant mma_heap failed: %s", err);
    CHECK(strstr(plan.bootargs_after, "sz=0x1000000") != NULL, "variant mma_heap must be preserved");
    /* Verify extra keys preserved in serialized ENV */
    CHECK(memmem(patched + ENV0_OFFSET, ENV_SIZE, "custom_key=unit42", 17) != NULL, "extra key 1 lost");
    CHECK(memmem(patched + ENV0_OFFSET, ENV_SIZE, "extra_boot_note=keep_me", 23) != NULL, "extra key 2 lost");

    /* --unlock-ram MUST REFUSE cleanly */
    CHECK(env_build_patched_mtd0(cur, ENV_OP_INSTALL, ENV_RAM_UNLOCK, &plan, patched, err, sizeof(err)) != 0,
          "--unlock-ram must refuse variant mma_heap");
    CHECK(env_build_patched_mtd0(cur, ENV_OP_RAM_UNLOCK, ENV_RAM_UNLOCK, &plan, patched, err, sizeof(err)) != 0,
          "ram-unlock --enable must refuse variant mma_heap");

    free(cur);
    free(patched);
    PASS_TEST();
}

/* ---- Fixture Scenario 5: Missing init=, foreign hook, foreign U-Boot, corrupt ENV ---- */
static void test_scenario_5_fail_closed_foreign(void) {
    uint8_t *cur = (uint8_t *)malloc(MTD0_SIZE);
    CHECK(cur != NULL, "oom");
    env_analysis_t a;
    env_plan_t plan;
    char err[256] = {0};

    load_fixture("missing_init.bin", cur);
    env_analyze_mtd0(cur, &a);
    CHECK(a.state == ENV_STATE_FOREIGN_ENV, "missing_init expected foreign-env, got %s", env_state_str(a.state));
    CHECK(env_build_patched_mtd0(cur, ENV_OP_INSTALL, ENV_RAM_KEEP, &plan, NULL, err, sizeof(err)) != 0,
          "missing_init must fail closed");

    load_fixture("foreign_hook.bin", cur);
    env_analyze_mtd0(cur, &a);
    CHECK(a.state == ENV_STATE_FOREIGN_ENV, "foreign_hook expected foreign-env, got %s", env_state_str(a.state));
    CHECK(env_build_patched_mtd0(cur, ENV_OP_INSTALL, ENV_RAM_KEEP, &plan, NULL, err, sizeof(err)) != 0,
          "foreign_hook must fail closed");

    load_fixture("foreign_uboot.bin", cur);
    env_analyze_mtd0(cur, &a);
    CHECK(a.state == ENV_STATE_UNKNOWN, "foreign_uboot expected unknown, got %s", env_state_str(a.state));
    CHECK(env_build_patched_mtd0(cur, ENV_OP_INSTALL, ENV_RAM_KEEP, &plan, NULL, err, sizeof(err)) != 0,
          "foreign_uboot must fail closed");

    load_fixture("both_env_corrupt.bin", cur);
    env_analyze_mtd0(cur, &a);
    CHECK(a.state == ENV_STATE_UNKNOWN, "both_env_corrupt expected unknown, got %s", env_state_str(a.state));
    CHECK(env_build_patched_mtd0(cur, ENV_OP_INSTALL, ENV_RAM_KEEP, &plan, NULL, err, sizeof(err)) != 0,
          "both_env_corrupt must fail closed");

    free(cur);
    PASS_TEST();
}

/* ---- In-process mlock() rollback unit tests ---- */
static void test_mlock_in_process_rollback(void) {
    char tmp_path[256];
    snprintf(tmp_path, sizeof(tmp_path), "/tmp/tc002_test_rollback_%d.bin", (int)getpid());
    CHECK(copy_fixture_to("stock_factory.bin", tmp_path) == 0, "copy fixture failed");

    uint8_t *cur = (uint8_t *)malloc(MTD0_SIZE);
    uint8_t *target = (uint8_t *)malloc(MTD0_SIZE);
    uint8_t *after = (uint8_t *)malloc(MTD0_SIZE);
    CHECK(cur && target && after, "oom");
    load_fixture("stock_factory.bin", cur);

    env_plan_t plan;
    char err[256] = {0};
    CHECK(env_build_patched_mtd0(cur, ENV_OP_INSTALL, ENV_RAM_KEEP, &plan, target, err, sizeof(err)) == 0,
          "build target failed");

    /* Case A: first write partially corrupts block 4, rollback restores cur_mtd0 cleanly -> exit 1 */
    mtd_set_test_fault(MTD_FAULT_CORRUPT_FIRST_WRITE);
    int attempted = 0, succeeded = 0;
    int rc = mtd_write_block4(tmp_path, cur, target, 1, &attempted, &succeeded, err, sizeof(err));
    mtd_set_test_fault(MTD_FAULT_NONE);
    CHECK(rc == MTD_ERR_PREFLIGHT, "expected MTD_ERR_PREFLIGHT (1) after clean rollback, got %d", rc);
    CHECK(attempted == 1 && succeeded == 1, "expected rollback attempted=1 succeeded=1");
    CHECK(mtd_read_file_exact(tmp_path, after, MTD0_SIZE, err, sizeof(err)) == 0, "readback failed");
    CHECK(memcmp(after, cur, MTD0_SIZE) == 0, "rollback must restore exact pre-write bytes");

    /* Case B: both write AND rollback fail -> exit 2 */
    mtd_set_test_fault(MTD_FAULT_CORRUPT_ALL_WRITES);
    attempted = 0; succeeded = 0;
    rc = mtd_write_block4(tmp_path, cur, target, 1, &attempted, &succeeded, err, sizeof(err));
    mtd_set_test_fault(MTD_FAULT_NONE);
    CHECK(rc == MTD_ERR_FLASH_CORRUPT, "expected MTD_ERR_FLASH_CORRUPT (2) when rollback fails, got %d", rc);
    CHECK(attempted == 1 && succeeded == 0, "expected rollback attempted=1 succeeded=0");

    /* Case C: hardware WP (noop write, readback == cur) -> exit 1, no rollback needed */
    CHECK(copy_fixture_to("stock_factory.bin", tmp_path) == 0, "re-copy failed");
    mtd_set_test_fault(MTD_FAULT_NOOP_WRITE);
    attempted = 0; succeeded = 0;
    rc = mtd_write_block4(tmp_path, cur, target, 1, &attempted, &succeeded, err, sizeof(err));
    mtd_set_test_fault(MTD_FAULT_NONE);
    CHECK(rc == MTD_ERR_PREFLIGHT, "expected MTD_ERR_PREFLIGHT on WP, got %d", rc);
    CHECK(attempted == 0, "no rollback needed when flash untouched");

    unlink(tmp_path);
    free(cur); free(target); free(after);
    PASS_TEST();
}

static void test_res_write_and_rollback(void) {
    char path[256];
    snprintf(path, sizeof(path), "/tmp/tc002_test_res_%d.bin", (int)getpid());
    uint8_t *cur = (uint8_t *)malloc(RES_SIZE);
    uint8_t *img = (uint8_t *)malloc(RES_SIZE);
    uint8_t *after = (uint8_t *)malloc(RES_SIZE);
    CHECK(cur && img && after, "oom");
    for (uint32_t i = 0; i < RES_SIZE; i++) cur[i] = (uint8_t)(i * 7 + (i >> 16));
    memcpy(img, cur, RES_SIZE);
    memset(img + 0x20000, 0x5A, 300);
    memset(img + RES_SIZE - 10, 0xA5, 10);
    char err[256] = {0};
    int fd = open(path, O_WRONLY | O_CREAT | O_TRUNC, 0644);
    CHECK(fd >= 0 && write(fd, cur, RES_SIZE) == (ssize_t)RES_SIZE, "write fixture");
    close(fd);

    /* A failure on the first changed block puts that block back: res is unchanged. */
    mtd_set_test_fault(MTD_FAULT_CORRUPT_FIRST_WRITE);
    int rc = mtd_write_res(path, img, err, sizeof(err));
    mtd_set_test_fault(MTD_FAULT_NONE);
    CHECK(rc == MTD_ERR_PREFLIGHT, "failed res write must restore and return 1, got %d (%s)", rc, err);
    CHECK(mtd_read_file_exact(path, after, RES_SIZE, err, sizeof(err)) == 0 && memcmp(after, cur, RES_SIZE) == 0,
          "res must hold its previous contents after a failed write");

    /* A block whose write and restore both fail is reported as corrupt. */
    mtd_set_test_fault(MTD_FAULT_CORRUPT_ALL_WRITES);
    rc = mtd_write_res(path, img, err, sizeof(err));
    mtd_set_test_fault(MTD_FAULT_NONE);
    CHECK(rc == MTD_ERR_FLASH_CORRUPT, "expected 2 when restore fails, got %d", rc);

    /* A failure after an earlier block changed leaves res mixed: reported as corrupt,
       and writing the previous image again repairs it. */
    fd = open(path, O_WRONLY | O_TRUNC);
    CHECK(fd >= 0 && write(fd, cur, RES_SIZE) == (ssize_t)RES_SIZE, "rewrite fixture");
    close(fd);
    mtd_set_test_fault(MTD_FAULT_CORRUPT_FIRST_WRITE);
    (void)mtd_write_res(path, img, err, sizeof(err)); /* first changed block fails, restored */
    mtd_set_test_fault(MTD_FAULT_NONE);
    char hx[65];
    CHECK(mtd_res_sha256_hex(path, hx) == 0, "hash res");
    rc = mtd_write_res(path, cur, err, sizeof(err));
    CHECK(rc == MTD_OK, "rewriting the previous image must succeed: %s", err);
    CHECK(mtd_read_file_exact(path, after, RES_SIZE, err, sizeof(err)) == 0 && memcmp(after, cur, RES_SIZE) == 0,
          "res must be back to its previous contents");

    /* A good write lands exactly. */
    fd = open(path, O_WRONLY | O_TRUNC);
    CHECK(fd >= 0 && write(fd, cur, RES_SIZE) == (ssize_t)RES_SIZE, "rewrite fixture");
    close(fd);
    rc = mtd_write_res(path, img, err, sizeof(err));
    CHECK(rc == MTD_OK, "res write failed: %s", err);
    CHECK(mtd_read_file_exact(path, after, RES_SIZE, err, sizeof(err)) == 0 && memcmp(after, img, RES_SIZE) == 0,
          "res must equal the new image");
    unlink(path);
    free(cur); free(img); free(after);
    PASS_TEST();
}

/* ---- Fixture Scenario 6 & CLI end-to-end tests: restore-block4, install, status, plan, uninstall ---- */
static void test_scenario_6_cli_and_restore_block4(void) {
    char root[256], mtd_file[320], bak_ok[320], bak_empty_tail[320], bak_bad_env[320], bak_diff03[320];
    snprintf(root, sizeof(root), "/tmp/tc002_test_root6_%d", (int)getpid());
    setup_fake_root(root, "console=ttyS0,115200 root=/dev/mtdblock2 init=/sbin/init\n");

    snprintf(mtd_file, sizeof(mtd_file), "%s/dev/mtd/mtd0", root);
    snprintf(bak_ok, sizeof(bak_ok), "%s/stock_factory.bin", g_fixtures_dir);
    snprintf(bak_empty_tail, sizeof(bak_empty_tail), "%s/corrupt_backup_empty_tail.bin", g_fixtures_dir);
    snprintf(bak_bad_env, sizeof(bak_bad_env), "%s/corrupt_backup_bad_env.bin", g_fixtures_dir);
    snprintf(bak_diff03, sizeof(bak_diff03), "%s/differing_blocks0_3.bin", g_fixtures_dir);

    char out[8192], err[2048];
    int rc;

    /* 6a: Default MTD resolution (/dev/mtd/mtd0) + status --json schema */
    CHECK(copy_fixture_to("stock_factory.bin", mtd_file) == 0, "copy stock failed");
    {
        char *args[] = { (char *)g_cli_bin, "status", "--json", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0, "status --json failed: rc=%d err=%s", rc, err);
        CHECK(strstr(out, "\"state\": \"factory\"") != NULL, "missing state=factory");
        CHECK(strstr(out, "\"hook_version\": 0") != NULL, "missing hook_version=0");
        CHECK(strstr(out, "\"softboot\": false") != NULL, "missing softboot=false");
        CHECK(strstr(out, "\"ram_unlocked\": false") != NULL, "missing ram_unlocked=false");
        CHECK(strstr(out, "\"mtd0_sha256\": \"") != NULL, "missing mtd0_sha256");
        CHECK(strstr(out, "\"uboot_sha256\": \"") != NULL, "missing uboot_sha256");
        CHECK(strstr(out, "\"stage1_sha256\": \"\"") != NULL, "missing stage1_sha256");
        CHECK(strstr(out, "\"uname_v\": \"") != NULL, "missing uname_v");
        CHECK(strstr(out, "\"device_id\": \"") != NULL, "missing device_id");
    }

    /* Fallback to /dev/mtd0 when /dev/mtd/mtd0 does not exist */
    unlink(mtd_file);
    char mtd_fallback[320];
    snprintf(mtd_fallback, sizeof(mtd_fallback), "%s/dev/mtd0", root);
    CHECK(copy_fixture_to("stock_factory.bin", mtd_fallback) == 0, "copy fallback failed");
    {
        char *args[] = { (char *)g_cli_bin, "status", "--json", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0 && strstr(out, "\"state\": \"factory\"") != NULL, "fallback /dev/mtd0 failed");
    }
    unlink(mtd_fallback);
    CHECK(copy_fixture_to("stock_factory.bin", mtd_file) == 0, "restore primary mtd0");

    /* Exact token softboot=10 and nosoftboot=1 must NOT trigger softboot=true */
    setup_fake_root(root, "console=ttyS0 softboot=10 nosoftboot=1 init=/sbin/init\n");
    {
        char *args[] = { (char *)g_cli_bin, "status", "--json", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0 && strstr(out, "\"softboot\": false") != NULL, "softboot token false positive");
    }

    /* plan --json schema */
    {
        char *args[] = { (char *)g_cli_bin, "plan", "--json", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0, "plan --json failed: rc=%d err=%s", rc, err);
        CHECK(strstr(out, "\"state\": \"factory\"") != NULL, "plan missing state");
        CHECK(strstr(out, "\"action\": \"install\"") != NULL, "plan missing action");
        CHECK(strstr(out, "\"ram_unlocked_current\": false") != NULL, "plan missing ram_unlocked_current");
        CHECK(strstr(out, "\"ram_unlocked_target\": false") != NULL, "plan missing ram_unlocked_target");
        CHECK(strstr(out, "\"bootargs_before\": \"") != NULL, "plan missing bootargs_before");
        CHECK(strstr(out, "\"bootargs_after\": \"") != NULL, "plan missing bootargs_after");
        CHECK(strstr(out, "\"current_mtd0_sha256\": \"") != NULL, "plan missing current_mtd0_sha256");
        CHECK(strstr(out, "\"expected_mtd0_sha256\": \"") != NULL, "plan missing expected_mtd0_sha256");
        CHECK(strstr(out, "\"uboot_tail_invariant\": true") != NULL, "plan missing uboot_tail_invariant");
    }

    /* install refuses without --i-accept-uboot-erase-window */
    {
        char *args[] = { (char *)g_cli_bin, "install", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 1, "install without C3 ack must return 1, got %d", rc);
    }

    /* install succeeds with C3 ack, then status == installed, then second install is noop */
    {
        char *args[] = { (char *)g_cli_bin, "install", "--i-accept-uboot-erase-window", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0, "install failed: rc=%d err=%s", rc, err);

        char *st_args[] = { (char *)g_cli_bin, "status", "--json", "--root", root, NULL };
        rc = run_cli(st_args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0 && strstr(out, "\"state\": \"installed\"") != NULL &&
              strstr(out, "\"hook_version\": 1") != NULL &&
              strstr(out, "\"ram_unlocked\": false") != NULL,
              "post-install status mismatch: %s", out);

        /* Idempotent second install */
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0 && strstr(out, "NOOP") != NULL, "second install should be NOOP");
    }

    /* ram-unlock --enable then --disable */
    {
        char *en_args[] = { (char *)g_cli_bin, "ram-unlock", "--enable", "--i-accept-uboot-erase-window", "--root", root, NULL };
        rc = run_cli(en_args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0, "ram-unlock --enable failed: rc=%d err=%s", rc, err);

        char *st_args[] = { (char *)g_cli_bin, "status", "--json", "--root", root, NULL };
        rc = run_cli(st_args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0 && strstr(out, "\"ram_unlocked\": true") != NULL, "expected ram_unlocked=true");

        char *dis_args[] = { (char *)g_cli_bin, "ram-unlock", "--disable", "--i-accept-uboot-erase-window", "--root", root, NULL };
        rc = run_cli(dis_args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0, "ram-unlock --disable failed: rc=%d err=%s", rc, err);

        rc = run_cli(st_args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0 && strstr(out, "\"ram_unlocked\": false") != NULL, "expected ram_unlocked=false");
    }

    /* 6b: restore-block4 on zeroed block 4 */
    CHECK(copy_fixture_to("zeroed_block4.bin", mtd_file) == 0, "copy zeroed_block4 failed");

    /* Refuses corrupt backup (empty U-Boot tail) */
    {
        char *args[] = { (char *)g_cli_bin, "restore-block4", "--backup", bak_empty_tail,
                         "--i-accept-uboot-erase-window", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 1, "restore-block4 must refuse empty U-Boot tail backup, got %d", rc);
    }

    /* Refuses corrupt backup (bad ENV CRC) */
    {
        char *args[] = { (char *)g_cli_bin, "restore-block4", "--backup", bak_bad_env,
                         "--i-accept-uboot-erase-window", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 1, "restore-block4 must refuse bad ENV backup, got %d", rc);
    }

    /* Refuses differing blocks 0..3 */
    {
        char *args[] = { (char *)g_cli_bin, "restore-block4", "--backup", bak_diff03,
                         "--i-accept-uboot-erase-window", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 1, "restore-block4 must refuse differing blocks 0..3, got %d", rc);
    }

    /* Refuses under softboot=1 */
    setup_fake_root(root, "softboot=1 console=ttyS0,115200\n");
    {
        char *args[] = { (char *)g_cli_bin, "restore-block4", "--backup", bak_ok,
                         "--i-accept-uboot-erase-window", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 1, "restore-block4 must refuse under softboot=1, got %d", rc);
    }
    {
        char *args[] = { (char *)g_cli_bin, "status", "--json", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0 && strstr(out, "\"softboot\": true") != NULL, "status must report softboot=true");
    }

    /* Succeeds on zeroed block 4 with valid backup under stock cmdline */
    setup_fake_root(root, "console=ttyS0,115200 init=/sbin/init\n");
    {
        char *args[] = { (char *)g_cli_bin, "restore-block4", "--backup", bak_ok,
                         "--i-accept-uboot-erase-window", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0, "restore-block4 on zeroed block 4 failed: rc=%d err=%s", rc, err);

        char live_sha[65], bak_sha[65];
        CHECK(sha256_file_hex(mtd_file, live_sha) == 0 && sha256_file_hex(bak_ok, bak_sha) == 0, "sha failed");
        CHECK(strcmp(live_sha, bak_sha) == 0, "restored mtd0 SHA mismatch");
    }

    /* Uninstall restores block 4 and deletes /data/tc002 */
    CHECK(copy_fixture_to("installed_keep_ram.bin", mtd_file) == 0, "copy installed failed");
    char s1_dir[320], s1_file[360];
    snprintf(s1_dir, sizeof(s1_dir), "%s/data/tc002", root); mkdir(s1_dir, 0755);
    snprintf(s1_file, sizeof(s1_file), "%s/data/tc002/stage1", root);
    write_file_bytes(s1_file, "dummy", 5, 0755);
    {
        char *args[] = { (char *)g_cli_bin, "uninstall", "--backup", bak_ok,
                         "--i-accept-uboot-erase-window", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0, "uninstall failed: rc=%d err=%s", rc, err);
        CHECK(access(s1_file, F_OK) != 0 && access(s1_dir, F_OK) != 0, "/data/tc002 should be removed");
    }

    /* Cleanup temp files */
    unlink(mtd_file);
    char p[360];
    snprintf(p, sizeof(p), "%s/proc/cmdline", root); unlink(p);
    snprintf(p, sizeof(p), "%s/proc", root); rmdir(p);
    snprintf(p, sizeof(p), "%s/data", root); rmdir(p);
    snprintf(p, sizeof(p), "%s/dev/mtd", root); rmdir(p);
    snprintf(p, sizeof(p), "%s/dev", root); rmdir(p);
    rmdir(root);

    PASS_TEST();
}

/* ---- Uninstall removes a nested /data/tc002 tree without following symlinks ---- */
static void rm_rf_path(const char *path) {
    char *args[] = { (char *)"rm", (char *)"-rf", (char *)path, NULL };
    char out[64], err[64];
    (void)run_cli(args, out, sizeof(out), err, sizeof(err));
}

static void test_uninstall_nested_tree_and_symlinks(void) {
    char root[256], mtd_file[320], bak[320], p[600];
    char out[8192], err[2048];
    int rc;
    snprintf(root, sizeof(root), "/tmp/tc002_test_root9_%d", (int)getpid());
    snprintf(bak, sizeof(bak), "%s/stock_factory.bin", g_fixtures_dir);
    snprintf(mtd_file, sizeof(mtd_file), "%s/dev/mtd/mtd0", root);
    char outside[320], keep[360], tc[320];
    snprintf(outside, sizeof(outside), "%s/outside", root);
    snprintf(keep, sizeof(keep), "%s/keep.txt", outside);
    snprintf(tc, sizeof(tc), "%s/data/tc002", root);

    /* Case A: nested tree plus a symlink pointing outside; live mtd0 == backup so no flash write. */
    setup_fake_root(root, "console=ttyS0,115200 init=/sbin/init\n");
    CHECK(copy_fixture_to("stock_factory.bin", mtd_file) == 0, "copy stock failed");
    mkdir(outside, 0755);
    CHECK(write_file_bytes(keep, "keep", 4, 0644) == 0, "write keep failed");
    mkdir(tc, 0755);
    snprintf(p, sizeof(p), "%s/stage1", tc); write_file_bytes(p, "x", 1, 0755);
    snprintf(p, sizeof(p), "%s/state", tc); mkdir(p, 0755);
    snprintf(p, sizeof(p), "%s/state/boot-fails", tc); write_file_bytes(p, "1", 1, 0644);
    snprintf(p, sizeof(p), "%s/state/config", tc); mkdir(p, 0755);
    snprintf(p, sizeof(p), "%s/state/credentials", tc); mkdir(p, 0700);
    snprintf(p, sizeof(p), "%s/state/credentials/tokens", tc); write_file_bytes(p, "t", 1, 0600);
    snprintf(p, sizeof(p), "%s/escape", tc);
    CHECK(symlink(outside, p) == 0, "symlink failed");
    {
        char *args[] = { (char *)g_cli_bin, "uninstall", "--backup", bak,
                         "--i-accept-uboot-erase-window", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0, "uninstall failed: rc=%d err=%s", rc, err);
        CHECK(strstr(out, "UNINSTALL_PASS") != NULL, "missing UNINSTALL_PASS: %s", out);
        struct stat st;
        CHECK(lstat(tc, &st) != 0 && errno == ENOENT, "/data/tc002 should be gone");
        CHECK(access(keep, F_OK) == 0, "symlink target content must survive");
    }

    /* Case B: /data/tc002 itself is a symlink to an outside directory. */
    CHECK(symlink(outside, tc) == 0, "symlink tc002 failed");
    {
        char *args[] = { (char *)g_cli_bin, "uninstall", "--backup", bak,
                         "--i-accept-uboot-erase-window", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0, "uninstall (symlinked dir) failed: rc=%d err=%s", rc, err);
        CHECK(strstr(out, "UNINSTALL_PASS") != NULL, "missing UNINSTALL_PASS: %s", out);
        struct stat st;
        CHECK(lstat(tc, &st) != 0 && errno == ENOENT, "symlink should be removed");
        CHECK(access(keep, F_OK) == 0, "outside dir contents must survive");
    }

    rm_rf_path(root);
    PASS_TEST();
}

/* ---- Fixture Scenario 7: upgrade-stage1 pre-rename --probe gating ---- */
static void test_scenario_7_upgrade_stage1_probe_gate(void) {
    char root[256], good_src[320], bad_src[320], installed_s1[320], new_s1[320];
    snprintf(root, sizeof(root), "/tmp/tc002_test_root7_%d", (int)getpid());
    setup_fake_root(root, "console=ttyS0,115200 init=/sbin/init\n");

    snprintf(good_src, sizeof(good_src), "%s/good_stage1.sh", root);
    snprintf(bad_src, sizeof(bad_src), "%s/bad_stage1.sh", root);
    snprintf(installed_s1, sizeof(installed_s1), "%s/data/tc002/stage1", root);
    snprintf(new_s1, sizeof(new_s1), "%s/data/tc002/stage1.new", root);

    const char *good_script = "#!/bin/sh\nif [ \"$1\" = \"--probe\" ]; then exit 0; fi\nexit 1\n";
    const char *bad_script = "#!/bin/sh\nexit 42\n";
    CHECK(write_file_bytes(good_src, good_script, strlen(good_script), 0644) == 0, "write good_src failed");
    CHECK(write_file_bytes(bad_src, bad_script, strlen(bad_script), 0644) == 0, "write bad_src failed");

    char good_sha[65], bad_sha[65], out[4096], err[2048];
    CHECK(sha256_file_hex(good_src, good_sha) == 0, "hash good_src failed");
    CHECK(sha256_file_hex(bad_src, bad_sha) == 0, "hash bad_src failed");

    /* 7a: Install good stage1 (note: no mtd0 exists at all -> proves zero mtd0 access!) */
    {
        char *args[] = { (char *)g_cli_bin, "upgrade-stage1", "--src", good_src,
                         "--sha256", good_sha, "--root", root, NULL };
        int rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0, "upgrade-stage1 (good) failed: rc=%d err=%s", rc, err);

        char live_sha[65];
        CHECK(sha256_file_hex(installed_s1, live_sha) == 0, "installed stage1 missing");
        CHECK(strcmp(live_sha, good_sha) == 0, "installed stage1 sha mismatch");
        CHECK(access(new_s1, F_OK) != 0, "stage1.new should have been renamed");
    }

    /* 7b: Attempt upgrade with failing --probe -> MUST fail & leave existing stage1 intact */
    {
        char *args[] = { (char *)g_cli_bin, "upgrade-stage1", "--src", bad_src,
                         "--sha256", bad_sha, "--root", root, NULL };
        int rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 1, "upgrade-stage1 (bad probe) must return 1, got %d", rc);

        char live_sha[65];
        CHECK(sha256_file_hex(installed_s1, live_sha) == 0, "existing stage1 disappeared!");
        CHECK(strcmp(live_sha, good_sha) == 0, "existing stage1 was overwritten despite failed --probe!");
        CHECK(access(new_s1, F_OK) != 0, "stage1.new should be cleaned up on probe failure");
    }

    /* 7c: Attempt upgrade with mismatched SHA-256 -> MUST fail & leave existing stage1 intact */
    {
        char *args[] = { (char *)g_cli_bin, "upgrade-stage1", "--src", bad_src,
                         "--sha256", good_sha, "--root", root, NULL };
        int rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 1, "upgrade-stage1 (bad sha) must return 1, got %d", rc);

        char live_sha[65];
        CHECK(sha256_file_hex(installed_s1, live_sha) == 0 && strcmp(live_sha, good_sha) == 0,
              "existing stage1 altered on sha mismatch");
    }

    /* 7d: Refuse upgrade-stage1 under softboot=1 */
    setup_fake_root(root, "softboot=1 console=ttyS0,115200\n");
    {
        char *args[] = { (char *)g_cli_bin, "upgrade-stage1", "--src", good_src,
                         "--sha256", good_sha, "--root", root, NULL };
        int rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 1, "upgrade-stage1 must refuse under softboot=1, got %d", rc);
    }

    /* Cleanup */
    unlink(good_src);
    unlink(bad_src);
    unlink(installed_s1);
    char p[360];
    snprintf(p, sizeof(p), "%s/data/tc002", root); rmdir(p);
    snprintf(p, sizeof(p), "%s/data", root); rmdir(p);
    snprintf(p, sizeof(p), "%s/proc/cmdline", root); unlink(p);
    snprintf(p, sizeof(p), "%s/proc", root); rmdir(p);
    snprintf(p, sizeof(p), "%s/dev/mtd", root); rmdir(p);
    snprintf(p, sizeof(p), "%s/dev", root); rmdir(p);
    rmdir(root);

    PASS_TEST();
}

static void test_scenario_8_read_chunk(void) {
    char src_path[300], out_path[300], out[512], err[512];
    snprintf(src_path, sizeof(src_path), "/tmp/tc002_src_%d.bin", (int)getpid());
    snprintf(out_path, sizeof(out_path), "/tmp/tc002_chunk_%d.bin", (int)getpid());

    uint8_t src_buf[1000];
    for (size_t i = 0; i < sizeof(src_buf); i++) {
        src_buf[i] = (uint8_t)((i * 37U + 11U) & 0xFFU);
    }
    CHECK(write_file_bytes(src_path, src_buf, sizeof(src_buf), 0600) == 0, "write src");

    /* Slice from offset 250, len 300 */
    {
        char *args[] = { (char *)g_cli_bin, "read-chunk", "--src", src_path,
                         "--offset", "250", "--len", "300", "--out", out_path, NULL };
        int rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0, "read-chunk slice rc=%d err=%s", rc, err);
        uint8_t got[300];
        FILE *f = fopen(out_path, "rb");
        CHECK(f != NULL, "open chunk out");
        size_t nr = fread(got, 1, sizeof(got), f);
        int extra = fgetc(f);
        fclose(f);
        CHECK(nr == 300 && extra == EOF, "expected exact 300 bytes, got %zu", nr);
        CHECK(memcmp(got, src_buf + 250, 300) == 0, "slice bytes mismatch");
    }

    /* Slice past EOF (offset 900, len 300 -> 100 bytes) */
    {
        char *args[] = { (char *)g_cli_bin, "read-chunk", "--src", src_path,
                         "--offset", "900", "--len", "300", "--out", out_path, NULL };
        int rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0, "read-chunk EOF rc=%d err=%s", rc, err);
        uint8_t got[300];
        FILE *f = fopen(out_path, "rb");
        CHECK(f != NULL, "open eof chunk out");
        size_t nr = fread(got, 1, sizeof(got), f);
        fclose(f);
        CHECK(nr == 100, "expected 100 bytes at EOF, got %zu", nr);
        CHECK(memcmp(got, src_buf + 900, 100) == 0, "EOF slice bytes mismatch");
    }

    /* Non-/tmp/ output MUST be refused */
    {
        char *args[] = { (char *)g_cli_bin, "read-chunk", "--src", src_path,
                         "--offset", "0", "--len", "10", "--out", "/data/bad_out.bin", NULL };
        int rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 1, "read-chunk non-/tmp/ must return 1, got %d", rc);
    }

    unlink(src_path);
    unlink(out_path);
    PASS_TEST();
}

/* ---- write-res --detach: stock UI stop, write, log and reboot in a detached child ---- */

static int read_text(const char *path, char *buf, size_t cap) {
    int fd = open(path, O_RDONLY);
    if (fd < 0) return -1;
    ssize_t n = read(fd, buf, cap - 1);
    close(fd);
    if (n < 0) return -1;
    buf[n] = '\0';
    return 0;
}

/* Waits (up to 30 s) until the file contains needle. */
static int wait_for_text(const char *path, const char *needle, char *buf, size_t cap) {
    for (int i = 0; i < 600; i++) {
        if (read_text(path, buf, cap) == 0 && strstr(buf, needle) != NULL) return 0;
        struct timespec ts = { 0, 50 * 1000000L };
        nanosleep(&ts, NULL);
    }
    return -1;
}

/* Fake stock tools: setprop records its arguments; getprop reports "stopping"
 * for the first query of each service and "stopped" afterwards, or "running"
 * forever when <root>/stuck exists; reboot leaves a marker. */
static void write_fake_tools(const char *root) {
    char p[512], script[2048];
    snprintf(p, sizeof(p), "%s/bin", root); mkdir(p, 0755);
    snprintf(p, sizeof(p), "%s/state", root); mkdir(p, 0755);

    snprintf(p, sizeof(p), "%s/bin/setprop", root);
    snprintf(script, sizeof(script), "#!/bin/sh\necho \"$1 $2\" >> '%s/state/setprop.log'\n", root);
    write_file_bytes(p, script, strlen(script), 0755);

    snprintf(p, sizeof(p), "%s/bin/getprop", root);
    snprintf(script, sizeof(script),
             "#!/bin/sh\n"
             "if [ -e '%s/stuck' ]; then echo running; exit 0; fi\n"
             /* Like stock getprop: without the inherited property-workspace fd it prints nothing. */
             "if [ -n \"$ANDROID_PROPERTY_WORKSPACE\" ]; then\n"
             "  fd=${ANDROID_PROPERTY_WORKSPACE%%%%,*}\n"
             "  if [ -d /proc/self/fd ]; then\n"
             "    [ -e \"/proc/self/fd/$fd\" ] || exit 0\n"
             "  else\n"
             "    (eval \"exec <&$fd\") 2>/dev/null || exit 0\n"
             "  fi\n"
             "fi\n"
             "f='%s/state/'\"$1\"\n"
             "if [ -e \"$f\" ]; then echo stopped; else : > \"$f\"; echo stopping; fi\n",
             root, root);
    write_file_bytes(p, script, strlen(script), 0755);

    snprintf(p, sizeof(p), "%s/bin/reboot", root);
    snprintf(script, sizeof(script), "#!/bin/sh\n: > '%s/state/rebooted'\n", root);
    write_file_bytes(p, script, strlen(script), 0755);
}

static void test_res_write_detached(void) {
    char root[256], mtd3[320], src[320], log_file[320], marker[320], setlog[320], p[400];
    char out[4096], err[4096], buf[16384], sha[65], full_sha[65];
    int rc;
    snprintf(root, sizeof(root), "/tmp/tc002_test_root10_%d", (int)getpid());
    rm_rf_path(root);
    setup_fake_root(root, "console=ttyS0,115200 init=/sbin/init\n");
    write_fake_tools(root);
    snprintf(mtd3, sizeof(mtd3), "%s/dev/mtd/mtd3", root);
    snprintf(src, sizeof(src), "%s/res.img", root);
    snprintf(log_file, sizeof(log_file), "%s/data/tc002-res-write.log", root);
    snprintf(marker, sizeof(marker), "%s/state/rebooted", root);
    snprintf(setlog, sizeof(setlog), "%s/state/setprop.log", root);

    uint8_t *cur = (uint8_t *)malloc(RES_SIZE);
    uint8_t *img = (uint8_t *)malloc(RES_SIZE);
    uint8_t *after = (uint8_t *)malloc(RES_SIZE);
    CHECK(cur && img && after, "oom");
    for (uint32_t i = 0; i < RES_SIZE; i++) cur[i] = (uint8_t)(i * 3 + (i >> 12));
    const size_t img_len = 300000;
    memset(img, 0xFF, RES_SIZE);
    memcpy(img, "hsqs", 4);
    for (size_t i = 4; i < img_len; i++) img[i] = (uint8_t)(i * 13);
    sha256_hex(img, RES_SIZE, full_sha);
    CHECK(write_file_bytes(mtd3, cur, RES_SIZE, 0644) == 0, "write mtd3");

    /* Bad SHA-256: refused before detaching; nothing runs, nothing is written. */
    CHECK(write_file_bytes(src, img, img_len, 0644) == 0, "write src");
    {
        char *args[] = { (char *)g_cli_bin, "write-res", "--src", src, "--sha256", (char *)"0000000000000000000000000000000000000000000000000000000000000000",
                         "--detach", "--log", "/data/tc002-res-write.log", "--reboot", "--stop-stock-ui", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 1 && strstr(out, "RES_WRITE_ACCEPTED") == NULL, "bad sha must fail synchronously: rc=%d out=%s", rc, out);
        CHECK(strstr(err, "mismatch") != NULL, "expected mismatch error: %s", err);
        CHECK(access(log_file, F_OK) != 0 && access(setlog, F_OK) != 0 && access(marker, F_OK) != 0,
              "nothing may run after a refused request");
    }

    /* Stopping the UI without a detached, rebooting writer is refused. */
    {
        char *args[] = { (char *)g_cli_bin, "write-res", "--src", src, "--sha256", full_sha,
                         "--stop-stock-ui", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 1 && access(setlog, F_OK) != 0, "--stop-stock-ui without --detach must be refused");
        char *args2[] = { (char *)g_cli_bin, "write-res", "--src", src, "--sha256", full_sha, "--detach",
                          "--log", "/tmp/x.log", "--reboot", "--root", root, NULL };
        rc = run_cli(args2, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 1, "--log outside /data/ must be refused");
    }

    /* Success: watchdog stopped before the UI, res written, logged, rebooted. */
    CHECK(sha256_file_hex(src, sha) == 0, "hash src");
    {
        char *args[] = { (char *)g_cli_bin, "write-res", "--src", src, "--sha256", sha,
                         "--detach", "--log", "/data/tc002-res-write.log", "--reboot", "--stop-stock-ui",
                         "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0 && strstr(out, "RES_WRITE_ACCEPTED pid=") != NULL, "detach failed: rc=%d out=%s err=%s", rc, out, err);
        CHECK(wait_for_text(log_file, "reboot (test root)", buf, sizeof(buf)) == 0, "detached run did not finish: %s", buf);
        char want[256];
        snprintf(want, sizeof(want), "RES_WRITE_RESULT ok reason=none image_sha256=%s res_sha256=%s", sha, full_sha);
        CHECK(strstr(buf, want) != NULL, "missing ok result line in log:\n%s", buf);
        CHECK(access(marker, F_OK) == 0, "reboot was not run");
        char sl[256];
        CHECK(read_text(setlog, sl, sizeof(sl)) == 0 &&
              strcmp(sl, "ctl.stop zkdaemon\nctl.stop zkswe\n") == 0, "setprop order: %s", sl);
        CHECK(strstr(buf, "init.svc.zkdaemon=stopping") != NULL && strstr(buf, "init.svc.zkswe=stopped") != NULL,
              "service polling not logged:\n%s", buf);
        char *dargs[] = { (char *)g_cli_bin, "res-digest", "--root", root, NULL };
        rc = run_cli(dargs, out, sizeof(out), err, sizeof(err));
        char dwant[100];
        snprintf(dwant, sizeof(dwant), "RES_SHA256 %s", full_sha);
        CHECK(rc == 0 && strstr(out, dwant) != NULL, "res-digest: rc=%d out=%s err=%s", rc, out, err);
        CHECK(mtd_read_file_exact(mtd3, after, RES_SIZE, err, sizeof(err)) == 0 && memcmp(after, img, RES_SIZE) == 0,
              "mtd3 must hold the padded image");
    }

    /* The detached child keeps the property workspace fd named in the environment:
     * stock getprop prints nothing without it and the UI stop would time out. */
    CHECK(write_file_bytes(mtd3, cur, RES_SIZE, 0644) == 0, "reset mtd3");
    CHECK(write_file_bytes(src, img, img_len, 0644) == 0, "rewrite src");
    unlink(marker);
    snprintf(p, sizeof(p), "%s/state/init.svc.zkdaemon", root); unlink(p);
    snprintf(p, sizeof(p), "%s/state/init.svc.zkswe", root); unlink(p);
    {
        int devnull = open("/dev/null", O_RDONLY);
        int wsfd = devnull >= 0 ? fcntl(devnull, F_DUPFD, 20) : -1;
        CHECK(wsfd >= 20, "could not open a workspace fd");
        close(devnull);
        char wsenv[32];
        snprintf(wsenv, sizeof(wsenv), "%d,4096", wsfd);
        setenv("ANDROID_PROPERTY_WORKSPACE", wsenv, 1);
        char *args[] = { (char *)g_cli_bin, "write-res", "--src", src, "--sha256", sha,
                         "--detach", "--log", "/data/tc002-res-write.log", "--reboot", "--stop-stock-ui",
                         "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        unsetenv("ANDROID_PROPERTY_WORKSPACE");
        CHECK(rc == 0 && strstr(out, "RES_WRITE_ACCEPTED") != NULL, "detach (workspace fd) failed: rc=%d err=%s", rc, err);
        CHECK(wait_for_text(log_file, "reboot (test root)", buf, sizeof(buf)) == 0, "workspace-fd run did not finish: %s", buf);
        close(wsfd);
        CHECK(strstr(buf, "RES_WRITE_RESULT ok reason=none") != NULL,
              "stock-like getprop needs the property workspace fd in the detached child:\n%s", buf);
        CHECK(strstr(buf, "ui_stop_timeout") == NULL, "UI stop timed out:\n%s", buf);
    }

    /* Timeout: the UI never stops; nothing is written, the clock still restarts. */
    CHECK(write_file_bytes(mtd3, cur, RES_SIZE, 0644) == 0, "reset mtd3");
    CHECK(write_file_bytes(src, img, img_len, 0644) == 0, "rewrite src");
    unlink(marker);
    snprintf(p, sizeof(p), "%s/stuck", root);
    CHECK(write_file_bytes(p, "", 0, 0644) == 0, "stuck marker");
    {
        char *args[] = { (char *)g_cli_bin, "write-res", "--src", src, "--sha256", sha,
                         "--detach", "--log", "/data/tc002-res-write.log", "--reboot", "--stop-stock-ui",
                         "--ui-stop-timeout", "1", "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 0 && strstr(out, "RES_WRITE_ACCEPTED") != NULL, "detach (timeout case) failed: rc=%d err=%s", rc, err);
        CHECK(wait_for_text(log_file, "reboot (test root)", buf, sizeof(buf)) == 0, "timeout run did not finish: %s", buf);
        CHECK(strstr(buf, "RES_WRITE_RESULT not_written reason=ui_stop_timeout") != NULL, "missing not_written line:\n%s", buf);
        CHECK(strstr(buf, "RES_WRITE_RESULT ok") == NULL, "stale ok result must not survive (log is truncated)");
        CHECK(access(marker, F_OK) == 0, "the clock must restart after a timeout");
        CHECK(mtd_read_file_exact(mtd3, after, RES_SIZE, err, sizeof(err)) == 0 && memcmp(after, cur, RES_SIZE) == 0,
              "mtd3 must be untouched after a UI stop timeout");
    }

    /* Softboot: refused synchronously. */
    setup_fake_root(root, "softboot=1 console=ttyS0\n");
    CHECK(write_file_bytes(src, img, img_len, 0644) == 0, "rewrite src");
    unlink(log_file);
    {
        char *args[] = { (char *)g_cli_bin, "write-res", "--src", src, "--sha256", sha,
                         "--detach", "--log", "/data/tc002-res-write.log", "--reboot", "--stop-stock-ui",
                         "--root", root, NULL };
        rc = run_cli(args, out, sizeof(out), err, sizeof(err));
        CHECK(rc == 1 && access(log_file, F_OK) != 0, "softboot must be refused before detaching");
    }

    free(cur); free(img); free(after);
    rm_rf_path(root);
    PASS_TEST();
}

int main(int argc, char **argv) {
    if (argc < 3) {
        fprintf(stderr, "Usage: %s <fixtures-dir> <tc002-dualboot-bin>\n", argv[0]);
        return 2;
    }
    g_fixtures_dir = argv[1];
    g_cli_bin = argv[2];

    test_scenario_1_stock_factory();
    test_scenario_2_installed_idempotent();
    test_scenario_3_saveenv_and_single_copy();
    test_scenario_4_extra_keys_variant_mma();
    test_scenario_5_fail_closed_foreign();
    test_mlock_in_process_rollback();
    test_res_write_and_rollback();
    test_scenario_6_cli_and_restore_block4();
    test_uninstall_nested_tree_and_symlinks();
    test_scenario_7_upgrade_stage1_probe_gate();
    test_scenario_8_read_chunk();
    test_res_write_detached();

    printf("\nSUMMARY: %d passed, %d failed\n", g_pass, g_fail);
    return (g_fail == 0) ? 0 : 1;
}
