#define _GNU_SOURCE
#include "cmdline.h"
#include "manifest.h"
#include "sha256.h"
#include "state.h"
#include "stick.h"
#include "wdt.h"
#include "switcher.h"

#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/utsname.h>
#include <unistd.h>

#ifdef __linux__
#include <sys/syscall.h>
#endif

#define MAX_LOADER_BYTES (2U * 1024U * 1024U)
#define STICK_TIMEOUT_MS 6000

#ifdef TC002_STAGE1_TEST
#define STAGE1_RC_SOFTBOOT_OK      0
#define STAGE1_RC_FALLBACK_FACTORY 10
#define STAGE1_RC_FAIL_SAFE        42
#endif

static int run_probe(void) {
    /* Fast self-checks: verify binary integrity without mounting or touching /data */
    if (wdt_clamp_sec(5) != WDT_MIN_SEC ||
        wdt_clamp_sec(45) != WDT_MAX_SEC ||
        wdt_clamp_sec(90) != WDT_MAX_SEC) {
        return 1;
    }
    if (!cmdline_has_token("console=ttyS0 softboot=1 panic=5", "softboot=1") ||
        cmdline_has_token("softboot=10 nosoftboot=1", "softboot=1")) {
        return 1;
    }
    if (manifest_validate_relpath("payload/k/zImage") != 0 ||
        manifest_validate_relpath("../escape") == 0 ||
        manifest_validate_relpath("/abs/path") == 0) {
        return 1;
    }
    char empty_hex[65];
    sha256_buf_hex((const uint8_t *)"", 0, empty_hex);
    if (strcmp(empty_hex,
               "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855") != 0) {
        return 1;
    }
    return 0;
}

static int is_pid1(void) {
#ifdef TC002_STAGE1_TEST
    const stage1_sys_hooks_t *hooks = stage1_get_sys_hooks();
    if (hooks && hooks->is_pid1_fn) {
        return hooks->is_pid1_fn();
    }
#endif
    return getpid() == 1;
}

static void mount_early_vfs(void) {
    static const struct {
        const char *src;
        const char *target;
        const char *fstype;
    } mounts[] = {
        {"proc",  "/proc", "proc"},
        {"sysfs", "/sys",  "sysfs"},
        {"tmpfs", "/tmp",  "tmpfs"},
    };

    for (size_t i = 0; i < sizeof(mounts) / sizeof(mounts[0]); i++) {
        char path[256];
        if (stage1_path(path, sizeof(path), mounts[i].target) != 0) {
            continue;
        }
        if (stage1_mount(mounts[i].src, path, mounts[i].fstype, 0, NULL) != 0 &&
            errno != EBUSY) {
            stage1_kmsg_only("early mount %s on %s failed: %s\n",
                             mounts[i].fstype, path, strerror(errno));
        }
    }
}

static int get_uname_version(char *out, size_t out_sz) {
#ifdef TC002_STAGE1_TEST
    const stage1_sys_hooks_t *hooks = stage1_get_sys_hooks();
    if (hooks && hooks->uname_version_fn) {
        return hooks->uname_version_fn(out, out_sz);
    }
#endif
    struct utsname uts;
    if (uname(&uts) != 0) {
        return -1;
    }
    int n = snprintf(out, out_sz, "%s", uts.version);
    return (n < 0 || (size_t)n >= out_sz) ? -1 : 0;
}

static long call_init_module(const void *buf, unsigned long len, const char *args) {
#ifdef TC002_STAGE1_TEST
    const stage1_sys_hooks_t *hooks = stage1_get_sys_hooks();
    if (hooks && hooks->init_module_fn) {
        return hooks->init_module_fn(buf, len, args);
    }
#endif
#ifdef __linux__
    return syscall(SYS_init_module, buf, len, args);
#else
    (void)buf;
    (void)len;
    (void)args;
    errno = ENOSYS;
    return -1;
#endif
}

static int fail_safe_exit(const char *reason) {
    /*
     * C1 fail-closed guard:
     * Log to /dev/kmsg ONLY, sync(), arm 1 s WDT + reboot(RB_AUTOBOOT).
     * NEVER touch /data, NEVER access FAT/USB, NEVER exec /sbin/init.
     */
    stage1_kmsg_only("FAIL_SAFE_EXIT: %s\n", reason ? reason : "guard triggered");
    stage1_sync();
    wdt_arm_reboot_1s();
#ifdef TC002_STAGE1_TEST
    return STAGE1_RC_FAIL_SAFE;
#else
    for (;;) {
        sleep(1);
    }
#endif
}

static int fallback_factory(stick_info_t *stick) {
    if (stick && stick->mounted) {
        char tc002boot_dir[300];
        int n = snprintf(tc002boot_dir, sizeof(tc002boot_dir),
                         "%s/tc002boot", stick->mnt_path);
        if (n > 0 && (size_t)n < sizeof(tc002boot_dir)) {
            if (stick->ro) {
                (void)stick_remount_rw_for_log(stick);
            }
            if (!stick->ro) {
                (void)state_flush_log(tc002boot_dir);
            }
        }
    }

    char cmd_tmp[256];
    if (stage1_path(cmd_tmp, sizeof(cmd_tmp), "/tmp/stage1.cmdline") == 0) {
        unlink(cmd_tmp);
    }
    if (stick && stick->dev_node[0] != '\0') {
        unlink(stick->dev_node);
    }

    stage1_sync();

    /* Unmount in strict clean order before execv("/sbin/init") */
    static const char *const umount_order[] = {
        "/mnt/usb1",
        "/tmp",
        "/sys",
        "/proc",
        "/data"
    };
    for (size_t i = 0; i < sizeof(umount_order) / sizeof(umount_order[0]); i++) {
        char path[256];
        if (stage1_path(path, sizeof(path), umount_order[i]) == 0) {
            (void)stage1_umount(path);
        }
    }

    char init_path[256];
    if (stage1_path(init_path, sizeof(init_path), "/sbin/init") != 0) {
        snprintf(init_path, sizeof(init_path), "/sbin/init");
    }
    char *const init_argv[] = {init_path, NULL};

#ifdef TC002_STAGE1_TEST
    const stage1_sys_hooks_t *hooks = stage1_get_sys_hooks();
    if (hooks && hooks->execv_init_fn) {
        (void)hooks->execv_init_fn(init_path, init_argv);
        return STAGE1_RC_FALLBACK_FACTORY;
    }
#endif

    execv(init_path, init_argv);
    stage1_kmsg_only("execv(%s) failed: %s\n", init_path, strerror(errno));
#ifdef TC002_STAGE1_TEST
    return STAGE1_RC_FALLBACK_FACTORY;
#else
    for (;;) {
        sleep(60);
    }
#endif
}

static uint8_t *read_file_bounded(const char *path, size_t max_bytes, size_t *len_out) {
    int fd = open(path, O_RDONLY);
    if (fd < 0) {
        return NULL;
    }
    struct stat st;
    if (fstat(fd, &st) != 0 || !S_ISREG(st.st_mode) ||
        st.st_size <= 0 || (size_t)st.st_size > max_bytes) {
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

static int verify_artifact_sha256(const char *tc002boot_dir,
                                  const char *relpath,
                                  const char *expect_hex,
                                  const char *label) {
    char full_path[512];
    int n = snprintf(full_path, sizeof(full_path), "%s/%s", tc002boot_dir, relpath);
    if (n < 0 || (size_t)n >= sizeof(full_path)) {
        stage1_logf("SHA256_FAIL %s: path overflow\n", label);
        return -1;
    }
    char actual_hex[65];
    if (sha256_file_hex(full_path, actual_hex) != 0) {
        stage1_logf("SHA256_FAIL %s: read %s failed: %s\n",
                    label, relpath, strerror(errno));
        return -1;
    }
    if (!sha256_hex_eq(actual_hex, expect_hex)) {
        stage1_logf("SHA256_MISMATCH %s: got=%s want=%s\n",
                    label, actual_hex, expect_hex);
        return -1;
    }
    return 0;
}

int stage1_main(int argc, char **argv) {
    if (argc == 2 && strcmp(argv[1], "--probe") == 0) {
        return run_probe();
    }
    if (argc == 2 && !strcmp(argv[1], "--set-password"))
        return switcher_password_stdin();
    if (argc == 2 && !strcmp(argv[1], "--web"))
        return switcher_web(8088, -1);
    if (argc == 2 && !strcmp(argv[1], "--stock-web")) {
        return switcher_web(8088, 3);
    }
    if (argc == 3 && !strcmp(argv[1], "--web")) {
        char *end;
        long port = strtol(argv[2], &end, 10);
        if (*end || port <= 0 || port > 65535)
            return 1;
        return switcher_web((int)port, -1);
    }
    if (argc != 1) {
        fprintf(stderr, "Usage: %s [--probe | --web [port] | --set-password]\n", argc > 0 ? argv[0] : "stage1");
        return 1;
    }

    /* Step 1a: Early VFS mounts when PID 1 */
    if (is_pid1()) {
        mount_early_vfs();
    }

    /* Step 1b: Fail-closed softboot=1 guard before touching USB or /data */
    char proc_cmdline_path[256];
    if (stage1_path(proc_cmdline_path, sizeof(proc_cmdline_path), "/proc/cmdline") != 0) {
        return fail_safe_exit("cannot resolve /proc/cmdline path");
    }
    char proc_cmdline[4096];
    int sb = cmdline_check_softboot(proc_cmdline_path, proc_cmdline, sizeof(proc_cmdline));
    if (sb < 0) {
        return fail_safe_exit("/proc/cmdline unreadable");
    }
    if (sb > 0) {
        return fail_safe_exit("softboot=1 present in /proc/cmdline");
    }

    stage1_logf("tc002-stage1 start (pid=%d)\n", (int)getpid());

    /* Step 2: USB host enable + stick discovery by FAT volume label TC002BOOT */
    stick_info_t stick;
    memset(&stick, 0, sizeof(stick));

    if (stick_enable_usb_host() != 0) {
        stage1_logf("USB_HOST_FAILED: fallback to Pure Factory\n");
        return fallback_factory(&stick);
    }

#ifdef TC002_STAGE1_TEST
    const int discover_timeout_ms = 0;
#else
    const int discover_timeout_ms = STICK_TIMEOUT_MS;
#endif
    if (stick_discover_and_mount(&stick, discover_timeout_ms) != 0) {
        stage1_logf("NO_TC002BOOT: fallback to Pure Factory\n");
        return fallback_factory(&stick);
    }

    char tc002boot_dir[300];
    int dn = snprintf(tc002boot_dir, sizeof(tc002boot_dir),
                      "%s/tc002boot", stick.mnt_path);
    if (dn <= 0 || (size_t)dn >= sizeof(tc002boot_dir)) {
        return fallback_factory(&stick);
    }

    int boot_dir = open(tc002boot_dir, O_RDONLY | O_DIRECTORY | O_CLOEXEC);
    if (boot_dir >= 0) {
        int stock = switcher_mode(boot_dir);
        close(boot_dir);
        if (stock) {
            int ready = switcher_launch() == 0;
            stage1_logf("STOCK_MODE listener %s\n", ready ? "ready" : "unavailable");
            return fallback_factory(&stick);
        }
    }

    /* Step 3: Strict manifest.txt (format=1) parsing & validation */
    char manifest_path[352];
    snprintf(manifest_path, sizeof(manifest_path), "%s/manifest.txt", tc002boot_dir);

    stage1_manifest_t mf;
    char mf_err[128];
    if (manifest_parse_file(manifest_path, &mf, mf_err, sizeof(mf_err)) != 0) {
        stage1_logf("MANIFEST_INVALID: %s\n", mf_err);
        return fallback_factory(&stick);
    }

    /* Step 4: Verbatim trimmed-line loader.compat check (preserving leading '#') */
    char uname_v[256];
    if (get_uname_version(uname_v, sizeof(uname_v)) != 0) {
        stage1_logf("LOADER_INCOMPATIBLE: uname() failed\n");
        return fallback_factory(&stick);
    }
    char compat_path[384];
    snprintf(compat_path, sizeof(compat_path), "%s/loader/loader.compat", tc002boot_dir);
    if (manifest_check_loader_compat(compat_path, uname_v) != 1) {
        stage1_logf("LOADER_INCOMPATIBLE: running='%s'\n", uname_v);
        return fallback_factory(&stick);
    }

    /* Step 5: Verify SHA-256 of loader (in-memory), kernel, and optional dtb/initrd */
    char loader_full[512];
    snprintf(loader_full, sizeof(loader_full), "%s/%s", tc002boot_dir, mf.loader);
    size_t ko_len = 0;
    uint8_t *ko_buf = read_file_bounded(loader_full, MAX_LOADER_BYTES, &ko_len);
    if (!ko_buf) {
        stage1_logf("LOADER_READ_FAILED: %s\n", mf.loader);
        return fallback_factory(&stick);
    }
    char ko_hex[65];
    sha256_buf_hex(ko_buf, ko_len, ko_hex);
    if (!sha256_hex_eq(ko_hex, mf.loader_sha256)) {
        stage1_logf("SHA256_MISMATCH loader: got=%s want=%s\n",
                    ko_hex, mf.loader_sha256);
        free(ko_buf);
        return fallback_factory(&stick);
    }

    if (verify_artifact_sha256(tc002boot_dir, mf.kernel, mf.kernel_sha256, "kernel") != 0) {
        free(ko_buf);
        return fallback_factory(&stick);
    }
    if (mf.dtb[0] != '\0' &&
        verify_artifact_sha256(tc002boot_dir, mf.dtb, mf.dtb_sha256, "dtb") != 0) {
        free(ko_buf);
        return fallback_factory(&stick);
    }
    if (mf.initrd[0] != '\0' &&
        verify_artifact_sha256(tc002boot_dir, mf.initrd, mf.initrd_sha256, "initrd") != 0) {
        free(ko_buf);
        return fallback_factory(&stick);
    }

    /* Read durable state and pre-validate enforced cmdline before mutating FAT */
    stage1_state_t st;
    if (state_read(tc002boot_dir, &st) != 0) {
        stage1_logf("STATE_READ_FAILED\n");
        free(ko_buf);
        return fallback_factory(&stick);
    }

    char enforced_cmdline[STAGE1_CMDLINE_MAX];
    if (cmdline_build_enforced(proc_cmdline, mf.cmdline,
                               (unsigned int)(st.attempts + 1),
                               enforced_cmdline, sizeof(enforced_cmdline)) != 0) {
        stage1_logf("CMDLINE_ENFORCE_FAILED: missing mtdparts or cmdline too long\n");
        free(ko_buf);
        return fallback_factory(&stick);
    }

    /* Step 6: Durable boot.once / state.txt transition */
    int is_once = 0;
    if (state_consume_boot_once(tc002boot_dir, &is_once) != 0) {
        stage1_logf("BOOT_ONCE_CONSUME_FAILED: %s\n", strerror(errno));
        free(ko_buf);
        return fallback_factory(&stick);
    }

    unsigned int attempt_num = 0;
    if (is_once) {
        attempt_num = (unsigned int)st.attempts;
        stage1_logf("BOOT_ONCE_TRIAL payload=%s attempts=%d\n",
                    mf.payload, st.attempts);
    } else if (st.attempts >= mf.max_attempts) {
        stage1_logf("MAX_ATTEMPTS_GIVEUP payload=%s attempts=%d max=%d\n",
                    mf.payload, st.attempts, mf.max_attempts);
        (void)state_write_durable(tc002boot_dir, st.attempts, "giveup");
        free(ko_buf);
        return fallback_factory(&stick);
    } else {
        int next_attempt = st.attempts + 1;
        if (state_write_durable(tc002boot_dir, next_attempt, "booting") != 0) {
            stage1_logf("STATE_WRITE_FAILED: %s\n", strerror(errno));
            free(ko_buf);
            return fallback_factory(&stick);
        }
        attempt_num = (unsigned int)next_attempt;
        stage1_logf("SOFTBOOT_ATTEMPT payload=%s attempt=%d/%d\n",
                    mf.payload, next_attempt, mf.max_attempts);
    }

    /* Rebuild enforced cmdline with exact committed attempt number */
    if (cmdline_build_enforced(proc_cmdline, mf.cmdline, attempt_num,
                               enforced_cmdline, sizeof(enforced_cmdline)) != 0) {
        stage1_logf("CMDLINE_BUILD_FAILED\n");
        free(ko_buf);
        return fallback_factory(&stick);
    }

    /* Flush pre-launch diagnostics before unmounting RW FAT */
    (void)state_flush_log(tc002boot_dir);

    /* Frozen Contract #2: umount("/mnt/usb1"), sync(), immediately remount MS_RDONLY */
    if (stick_remount_ro_clean(&stick) != 0) {
        stage1_logf("RO_REMOUNT_FAILED\n");
        free(ko_buf);
        return fallback_factory(&stick);
    }

    /* Step 7: Write platform-enforced cmdline to /tmp/stage1.cmdline */
    char cmdline_tmp_path[256];
    if (stage1_path(cmdline_tmp_path, sizeof(cmdline_tmp_path),
                    "/tmp/stage1.cmdline") != 0 ||
        cmdline_write_file(cmdline_tmp_path, enforced_cmdline) != 0) {
        stage1_logf("CMDLINE_WRITE_FAILED\n");
        free(ko_buf);
        return fallback_factory(&stick);
    }

    /* Step 8: Clamp WDT to 10..45 (default 45, including boot.once) and invoke SYS_init_module */
    int wdt_sec = wdt_clamp_sec(mf.wdt);

    char mod_args[1024];
    int pos = snprintf(mod_args, sizeof(mod_args),
                       "image_path=/mnt/usb1/tc002boot/%s "
                       "image_sha256=%s "
                       "cmdline_path=/tmp/stage1.cmdline "
                       "kernel_addr=0x%08x "
                       "wdt_sec=%d",
                       mf.kernel, mf.kernel_sha256, mf.kernel_addr, wdt_sec);
    if (pos < 0 || (size_t)pos >= sizeof(mod_args)) {
        stage1_logf("MOD_ARGS_OVERFLOW\n");
        free(ko_buf);
        return fallback_factory(&stick);
    }

    if (mf.dtb[0] != '\0') {
        int add = snprintf(mod_args + pos, sizeof(mod_args) - (size_t)pos,
                           " dtb_path=/mnt/usb1/tc002boot/%s "
                           "dtb_sha256=%s "
                           "dtb_addr=0x%08x",
                           mf.dtb, mf.dtb_sha256, mf.dtb_addr);
        if (add < 0 || (size_t)(pos + add) >= sizeof(mod_args)) {
            stage1_logf("MOD_ARGS_DTB_OVERFLOW\n");
            free(ko_buf);
            return fallback_factory(&stick);
        }
        pos += add;
    }

    if (mf.initrd[0] != '\0') {
        int add = snprintf(mod_args + pos, sizeof(mod_args) - (size_t)pos,
                           " initrd_path=/mnt/usb1/tc002boot/%s "
                           "initrd_sha256=%s "
                           "initrd_addr=0x%08x",
                           mf.initrd, mf.initrd_sha256, mf.initrd_addr);
        if (add < 0 || (size_t)(pos + add) >= sizeof(mod_args)) {
            stage1_logf("MOD_ARGS_INITRD_OVERFLOW\n");
            free(ko_buf);
            return fallback_factory(&stick);
        }
        pos += add;
    }

    stage1_kmsg_only("SOFTBOOT_EXEC payload=%s wdt_sec=%d attempt=%u\n",
                     mf.payload, wdt_sec, attempt_num);

    long rc = call_init_module(ko_buf, (unsigned long)ko_len, mod_args);
    int saved_errno = errno;
    free(ko_buf);

#ifdef TC002_STAGE1_TEST
    if (rc == 0) {
        return STAGE1_RC_SOFTBOOT_OK;
    }
#endif

    stage1_logf("INIT_MODULE_FAILED rc=%ld errno=%d (%s)\n",
                rc, saved_errno, strerror(saved_errno));
    return fallback_factory(&stick);
}

#ifndef TC002_STAGE1_TEST
int main(int argc, char **argv) {
    return stage1_main(argc, argv);
}
#endif
