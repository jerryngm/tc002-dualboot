#define _GNU_SOURCE
#include "../cmdline.h"
#include "../manifest.h"
#include "../sha256.h"
#include "../state.h"
#include "../stick.h"
#include "../wdt.h"
#include "../switcher.h"

#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <time.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>
#ifdef __linux__
#include <signal.h>
#include <sys/wait.h>
#include <sys/socket.h>
#include <arpa/inet.h>
#endif

extern int stage1_main(int argc, char **argv);

#define STAGE1_RC_SOFTBOOT_OK      0
#define STAGE1_RC_FALLBACK_FACTORY 10
#define STAGE1_RC_FAIL_SAFE        42

static int g_pass = 0;
static int g_fail = 0;

#define CHECK(cond, msg) do { \
    if (!(cond)) { \
        fprintf(stderr, "FAIL [%s:%d]: %s\n", __func__, __LINE__, (msg)); \
        g_fail++; \
        return; \
    } \
} while (0)

/* ---- Mock syscall state for full TC002_ROOT= integration scenarios ---- */

#define MAX_EVENTS 64

typedef struct {
    char root[256];
    char uname_version[256];
    int is_pid1;
    int early_mount_ebusy;
    int init_module_rc;
    int init_module_errno;
    int mount_ro_active;
    int usb_ever_unmounted_before_ro;
    int sync_after_umount_before_ro;
    int saw_ro_remount_before_init_module;
    int listener_count;
    int listener_result;
    int fail_safe_called;
    int execv_called;
    char execv_path[256];
    int init_module_called;
    char init_module_args[1024];
    size_t init_module_len;
    char last_mounted_usb_src[256];

    char events[MAX_EVENTS][128];
    int event_count;

    char umounts[16][256];
    int umount_count;

    char early_mounts[8][64];
    int early_mount_count;
} mock_env_t;

static mock_env_t g_mock;

static void mock_reset(const char *root) {
    memset(&g_mock, 0, sizeof(g_mock));
    snprintf(g_mock.root, sizeof(g_mock.root), "%s", root);
    snprintf(g_mock.uname_version, sizeof(g_mock.uname_version),
             "#1624 SMP PREEMPT Wed May 27 13:08:02 UTC 2026");
    g_mock.is_pid1 = 1;
    g_mock.init_module_rc = 0;
    g_mock.init_module_errno = 0;
    stage1_log_reset();
}

static void record_event(const char *ev) {
    if (g_mock.event_count < MAX_EVENTS) {
        snprintf(g_mock.events[g_mock.event_count++], 128, "%s", ev);
    }
}

static const char *strip_root(const char *path) {
    size_t rlen = strlen(g_mock.root);
    if (rlen > 0 && strncmp(path, g_mock.root, rlen) == 0) {
        return path + rlen;
    }
    return path;
}

static int mock_mount(const char *src, const char *target, const char *fstype,
                      unsigned long flags, const void *data) {
    (void)data;
    const char *rel = strip_root(target);
    char ev[128];
    snprintf(ev, sizeof(ev), "mount:%s:%s:flags=%lu", fstype ? fstype : "", rel, flags);
    record_event(ev);

    if (strcmp(rel, "/proc") == 0 || strcmp(rel, "/sys") == 0 || strcmp(rel, "/tmp") == 0) {
        if (g_mock.early_mount_count < 8) {
            snprintf(g_mock.early_mounts[g_mock.early_mount_count++], 64, "%s:%s",
                     fstype ? fstype : "", rel);
        }
        if (g_mock.early_mount_ebusy) {
            errno = EBUSY;
            return -1;
        }
        return 0;
    }

    if (strcmp(rel, "/mnt/usb1") == 0) {
        snprintf(g_mock.last_mounted_usb_src, sizeof(g_mock.last_mounted_usb_src), "%s", src);
        if ((flags & STAGE1_MS_RDONLY) != 0) {
            g_mock.mount_ro_active = 1;
            if (g_mock.usb_ever_unmounted_before_ro && g_mock.sync_after_umount_before_ro) {
                g_mock.saw_ro_remount_before_init_module = 1;
            }
        } else {
            g_mock.mount_ro_active = 0;
        }
        return 0;
    }

    return 0;
}

static int mock_umount(const char *target) {
    const char *rel = strip_root(target);
    char ev[128];
    snprintf(ev, sizeof(ev), "umount:%s", rel);
    record_event(ev);

    if (g_mock.umount_count < 16) {
        snprintf(g_mock.umounts[g_mock.umount_count++], 256, "%s", rel);
    }
    if (strcmp(rel, "/mnt/usb1") == 0) {
        g_mock.usb_ever_unmounted_before_ro = 1;
        g_mock.mount_ro_active = 0;
    }
    return 0;
}

static void mock_sync(void) {
    record_event("sync");
    if (g_mock.usb_ever_unmounted_before_ro && !g_mock.mount_ro_active) {
        g_mock.sync_after_umount_before_ro = 1;
    }
}

static int mock_mknod_blk(const char *path, unsigned int maj, unsigned int min) {
    char ev[128];
    snprintf(ev, sizeof(ev), "mknod:%s:%u:%u", strip_root(path), maj, min);
    record_event(ev);
    int fd = open(path, O_WRONLY | O_CREAT | O_TRUNC, 0600);
    if (fd >= 0) {
        close(fd);
    }
    return 0;
}

static int mock_uname_version(char *buf, size_t buf_sz) {
    snprintf(buf, buf_sz, "%s", g_mock.uname_version);
    return 0;
}

static long mock_init_module(const void *buf, unsigned long len, const char *args) {
    (void)buf;
    record_event("init_module");
    g_mock.init_module_called++;
    g_mock.init_module_len = (size_t)len;
    snprintf(g_mock.init_module_args, sizeof(g_mock.init_module_args), "%s", args ? args : "");
    errno = g_mock.init_module_errno;
    return g_mock.init_module_rc;
}

static int mock_execv_init(const char *path, char *const argv[]) {
    (void)argv;
    record_event("execv");
    g_mock.execv_called++;
    snprintf(g_mock.execv_path, sizeof(g_mock.execv_path), "%s", strip_root(path));
    return 0;
}

static void mock_wdt_reboot_1s(void) {
    record_event("wdt_reboot_1s");
    g_mock.fail_safe_called++;
}

static int mock_is_pid1(void) {
    return g_mock.is_pid1;
}

static int mock_launch_switcher(void) {
    g_mock.listener_count++;
    return g_mock.listener_result;
}

static const stage1_sys_hooks_t g_hooks = {
    .launch_switcher_fn = mock_launch_switcher,
    .mount_fn         = mock_mount,
    .umount_fn        = mock_umount,
    .sync_fn          = mock_sync,
    .mknod_blk_fn     = mock_mknod_blk,
    .uname_version_fn = mock_uname_version,
    .init_module_fn   = mock_init_module,
    .execv_init_fn    = mock_execv_init,
    .wdt_reboot_1s    = mock_wdt_reboot_1s,
    .is_pid1_fn       = mock_is_pid1,
};

/* ---- Filesystem & FAT32 fixture helpers ---- */

static void mkdir_p(const char *path) {
    char tmp[512];
    snprintf(tmp, sizeof(tmp), "%s", path);
    for (char *p = tmp + 1; *p != '\0'; p++) {
        if (*p == '/') {
            *p = '\0';
            (void)mkdir(tmp, 0755);
            *p = '/';
        }
    }
    (void)mkdir(tmp, 0755);
}

static int write_text(const char *path, const char *content) {
    int fd = open(path, O_WRONLY | O_CREAT | O_TRUNC, 0644);
    if (fd < 0) return -1;
    size_t len = strlen(content);
    ssize_t w = write(fd, content, len);
    close(fd);
    return (w == (ssize_t)len) ? 0 : -1;
}

static int read_text(const char *path, char *buf, size_t buf_sz) {
    int fd = open(path, O_RDONLY);
    if (fd < 0) return -1;
    ssize_t n = read(fd, buf, buf_sz - 1);
    close(fd);
    if (n < 0) return -1;
    buf[n] = '\0';
    return 0;
}

/* Build a valid 512-byte FAT32 BPB sector, optionally with a root dir cluster */
static int write_fat32_image(const char *path, const char *bpb_label,
                             const char *root_dir_label) {
    /*
     * Layout:
     *   rsvd_sec_cnt = 2, num_fats = 2, fat_sz_32 = 1, sec_per_clus = 1, root_clus = 2
     *   data_start_sec = 2 + 2*1 = 4 -> offset 4*512 = 2048
     * Total image size: 5 sectors (2560 bytes) if root_dir_label != NULL, else 512 bytes.
     */
    size_t img_sz = root_dir_label ? 2560U : 512U;
    uint8_t img[2560];
    memset(img, 0, sizeof(img));

    img[0] = 0xEB; img[1] = 0x58; img[2] = 0x90;
    memcpy(img + 3, "MSDOS5.0", 8);
    /* bytes_per_sec = 512 */
    img[11] = 0x00; img[12] = 0x02;
    /* sec_per_clus = 1 */
    img[13] = 1;
    /* rsvd_sec_cnt = 2 */
    img[14] = 2; img[15] = 0;
    /* num_fats = 2 */
    img[16] = 2;
    /* root_ent_cnt = 0, fat_sz_16 = 0 */
    /* fat_sz_32 = 1 */
    img[36] = 1;
    /* root_clus = 2 */
    img[44] = 2;
    /* extended boot signature */
    img[66] = 0x29;
    /* BPB volume label (11 bytes space-padded at offset 71 / 0x47) */
    memset(img + 71, ' ', 11);
    if (bpb_label) {
        size_t l = strlen(bpb_label);
        if (l > 11) l = 11;
        memcpy(img + 71, bpb_label, l);
    }
    memcpy(img + 82, "FAT32   ", 8);
    img[510] = 0x55; img[511] = 0xAA;

    if (root_dir_label) {
        uint8_t *root = img + 4 * 512;
        memset(root, ' ', 11);
        size_t l = strlen(root_dir_label);
        if (l > 11) l = 11;
        memcpy(root, root_dir_label, l);
        root[11] = 0x08; /* ATTR_VOLUME_ID */
    }

    int fd = open(path, O_WRONLY | O_CREAT | O_TRUNC, 0644);
    if (fd < 0) return -1;
    ssize_t w = write(fd, img, img_sz);
    close(fd);
    return (w == (ssize_t)img_sz) ? 0 : -1;
}

static void make_sandbox(char *root_out, size_t root_sz) {
    snprintf(root_out, root_sz, "/tmp/tc002_s1_test_XXXXXX");
    char *d = mkdtemp(root_out);
    if (!d) {
        perror("mkdtemp");
        exit(1);
    }
    char p[512];
    snprintf(p, sizeof(p), "%s/proc", root_out); mkdir_p(p);
    snprintf(p, sizeof(p), "%s/sys/block", root_out); mkdir_p(p);
    snprintf(p, sizeof(p), "%s/tmp", root_out); mkdir_p(p);
    snprintf(p, sizeof(p), "%s/dev", root_out); mkdir_p(p);
    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/loader", root_out); mkdir_p(p);
    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/payload/testp", root_out); mkdir_p(p);
    snprintf(p, sizeof(p), "%s/data", root_out); mkdir_p(p);

    /* Create mock /dev/kmsg file so stage1_kmsg_only appends to it */
    snprintf(p, sizeof(p), "%s/dev/kmsg", root_out);
    write_text(p, "");

    setenv("TC002_ROOT", root_out, 1);
    mock_reset(root_out);
}

static void setup_stock_cmdline(const char *root, const char *cmdline) {
    char p[512];
    snprintf(p, sizeof(p), "%s/proc/cmdline", root);
    write_text(p, cmdline);
}

static const char *STOCK_CMDLINE =
    "console=ttyS0,115200 root=/dev/mtdblock2 ro init=/bin/sh LX_MEM=0x3FE0000 "
    "mma_heap=mma_heap_name0,miu=0,sz=0x1800000 "
    "mtdparts=nor0:0x50000(BOOT0),0x1f0000(KERNEL),0x450000(rootfs),"
    "0x800000(res),0xB0000(config),0x40000(MISC),0x800000(data),0x880000(UDISK) "
    "-- -c \"exec /data/tc002/stage1\"";

/* Populate a complete valid TC002BOOT stick on sdb1 (with wrong-label sda1) */
static void setup_valid_stick(const char *root, const char *wdt_str,
                              int with_dtb, int with_initrd,
                              const char *extra_cmdline) {
    char p[512];

    /* sda with wrong label OTHERDISK on sda1 */
    snprintf(p, sizeof(p), "%s/sys/block/sda/sda1", root); mkdir_p(p);
    snprintf(p, sizeof(p), "%s/sys/block/sda/dev", root); write_text(p, "8:0\n");
    snprintf(p, sizeof(p), "%s/sys/block/sda/sda1/dev", root); write_text(p, "8:1\n");
    snprintf(p, sizeof(p), "%s/dev/sda", root); write_text(p, "MBR-NOT-FAT");
    snprintf(p, sizeof(p), "%s/dev/sda1", root); write_fat32_image(p, "OTHERDISK", NULL);

    /* sdb with TC002BOOT on sdb1 (root dir label overrides NO NAME in BPB) */
    snprintf(p, sizeof(p), "%s/sys/block/sdb/sdb1", root); mkdir_p(p);
    snprintf(p, sizeof(p), "%s/sys/block/sdb/dev", root); write_text(p, "8:16\n");
    snprintf(p, sizeof(p), "%s/sys/block/sdb/sdb1/dev", root); write_text(p, "8:17\n");
    snprintf(p, sizeof(p), "%s/dev/sdb", root); write_text(p, "MBR-NOT-FAT");
    snprintf(p, sizeof(p), "%s/dev/sdb1", root); write_fat32_image(p, "NO NAME", "TC002BOOT");

    /* Write payload & loader files and compute real SHA-256 digests */
    const char *k_data = "FAKE-ZIMAGE-PAYLOAD-BYTES-1234567890";
    const char *l_data = "FAKE-SOFTBOOT-KO-MODULE-BYTES-ABCDEF";
    const char *d_data = "FAKE-DTB-BLOB-BYTES";
    const char *i_data = "FAKE-INITRD-CPIO-GZ-BYTES";

    char k_hex[65], l_hex[65], d_hex[65], i_hex[65];
    sha256_buf_hex((const uint8_t *)k_data, strlen(k_data), k_hex);
    sha256_buf_hex((const uint8_t *)l_data, strlen(l_data), l_hex);
    sha256_buf_hex((const uint8_t *)d_data, strlen(d_data), d_hex);
    sha256_buf_hex((const uint8_t *)i_data, strlen(i_data), i_hex);

    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/payload/testp/zImage", root);
    write_text(p, k_data);
    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/loader/tc002-softboot-1624.ko", root);
    write_text(p, l_data);
    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/payload/testp/board.dtb", root);
    write_text(p, d_data);
    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/payload/testp/initrd.cpio.gz", root);
    write_text(p, i_data);

    /* loader.compat with verbatim stock #1624 line starting with '#' */
    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/loader/loader.compat", root);
    write_text(p, "#1624 SMP PREEMPT Wed May 27 13:08:02 UTC 2026\n");

    char mf[2048];
    snprintf(mf, sizeof(mf),
             "format=1\n"
             "payload=testp\n"
             "kernel=payload/testp/zImage\n"
             "kernel_sha256=%s\n"
             "dtb=%s\n"
             "dtb_sha256=%s\n"
             "initrd=%s\n"
             "initrd_sha256=%s\n"
             "loader=loader/tc002-softboot-1624.ko\n"
             "loader_sha256=%s\n"
             "kernel_addr=0x20008000\n"
             "dtb_addr=0x21f00000\n"
             "initrd_addr=0x22000000\n"
             "cmdline=%s\n"
             "%s%s%s"
             "max_attempts=2\n",
             k_hex,
             with_dtb ? "payload/testp/board.dtb" : "",
             with_dtb ? d_hex : "",
             with_initrd ? "payload/testp/initrd.cpio.gz" : "",
             with_initrd ? i_hex : "",
             l_hex,
             extra_cmdline ? extra_cmdline : "console=ttyS0,115200 LX_MEM=0x3FE0000 loglevel=0",
             wdt_str ? "wdt=" : "",
             wdt_str ? wdt_str : "",
             wdt_str ? "\n" : "");

    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/manifest.txt", root);
    write_text(p, mf);
}

/* ==================== UNIT & INTEGRATION TESTS ==================== */

static void test_probe(void) {
    char root[256];
    make_sandbox(root, sizeof(root));
    /* Remove /proc/cmdline to ensure --probe never even opens it */
    char *argv[] = {"tc002-stage1", "--probe"};
    int rc = stage1_main(2, argv);
    CHECK(rc == 0, "--probe must return 0");
    CHECK(g_mock.early_mount_count == 0, "--probe must not mount VFS");
    CHECK(g_mock.fail_safe_called == 0, "--probe must not call fail_safe_exit");
    CHECK(g_mock.execv_called == 0, "--probe must not execv");
    CHECK(g_mock.init_module_called == 0, "--probe must not call init_module");
    g_pass++;
}

static void test_softboot_guard_fail_closed(void) {
    char root[256];
    char *argv[] = {"tc002-stage1"};

    /* 1. Unreadable /proc/cmdline -> fail_safe_exit, never touch /data or /sbin/init */
    make_sandbox(root, sizeof(root));
    int rc = stage1_main(1, argv);
    CHECK(rc == STAGE1_RC_FAIL_SAFE, "missing /proc/cmdline must trigger fail_safe_exit");
    CHECK(g_mock.fail_safe_called == 1, "wdt_reboot_1s must be called");
    CHECK(g_mock.execv_called == 0, "must never execv /sbin/init on fail_safe_exit");
    CHECK(g_mock.umount_count == 0, "must never unmount /data on fail_safe_exit");
    /* Verify early VFS mounts happened when PID 1 */
    CHECK(g_mock.early_mount_count == 3, "PID 1 must mount /proc, /sys, /tmp");
    CHECK(strcmp(g_mock.early_mounts[0], "proc:/proc") == 0, "first mount /proc");
    CHECK(strcmp(g_mock.early_mounts[1], "sysfs:/sys") == 0, "second mount /sys");
    CHECK(strcmp(g_mock.early_mounts[2], "tmpfs:/tmp") == 0, "third mount /tmp");

    /* 2. Exact softboot=1 token -> fail_safe_exit (and verify /dev/kmsg logged, EBUSY ignored) */
    make_sandbox(root, sizeof(root));
    g_mock.early_mount_ebusy = 1;
    setup_stock_cmdline(root, "console=ttyS0 softboot=1 panic=5");
    rc = stage1_main(1, argv);
    CHECK(rc == STAGE1_RC_FAIL_SAFE, "softboot=1 must trigger fail_safe_exit");
    CHECK(g_mock.fail_safe_called == 1, "wdt_reboot_1s called for softboot=1");
    CHECK(g_mock.execv_called == 0, "never exec /sbin/init under softboot=1");
    CHECK(g_mock.umount_count == 0, "never touch /data under softboot=1");
    {
        char kmsg_path[512], kmsg_buf[512];
        snprintf(kmsg_path, sizeof(kmsg_path), "%s/dev/kmsg", root);
        CHECK(read_text(kmsg_path, kmsg_buf, sizeof(kmsg_buf)) == 0, "read /dev/kmsg");
        CHECK(strstr(kmsg_buf, "FAIL_SAFE_EXIT") != NULL, "kmsg contains FAIL_SAFE_EXIT");
        CHECK(strstr(kmsg_buf, "early mount") == NULL, "EBUSY on early mounts must be ignored silently");
    }

    /* 3. False-positive tokens softboot=10 and nosoftboot=1 must NOT trigger fail_safe_exit */
    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, "console=ttyS0 softboot=10 nosoftboot=1 mysoftboot=1");
    rc = stage1_main(1, argv);
    CHECK(rc == STAGE1_RC_FALLBACK_FACTORY, "softboot=10 / nosoftboot=1 must not fail_safe_exit");
    CHECK(g_mock.fail_safe_called == 0, "fail_safe must not be called for softboot=10");
    CHECK(g_mock.execv_called == 1, "should fall back cleanly to /sbin/init when no stick");
    g_pass++;
}

static void test_cmdline_mtdparts_ro_and_injection(void) {
    /* Exact token checks */
    CHECK(cmdline_has_token("softboot=1", "softboot=1") == 1, "exact start");
    CHECK(cmdline_has_token("a softboot=1 b", "softboot=1") == 1, "exact middle");
    CHECK(cmdline_has_token("a\tsoftboot=1\n", "softboot=1") == 1, "exact tab/nl");
    CHECK(cmdline_has_token("softboot=10", "softboot=1") == 0, "reject softboot=10");
    CHECK(cmdline_has_token("nosoftboot=1", "softboot=1") == 0, "reject nosoftboot=1");

    /* Forbidden manifest cmdline tokens */
    CHECK(cmdline_validate_manifest("console=ttyS0,115200 loglevel=0") == 0, "safe cmdline");
    CHECK(cmdline_validate_manifest("console=ttyS0 -- init=/bin/sh") != 0, "reject --");
    CHECK(cmdline_validate_manifest("cmdlinepart.mtdparts=nor0:1M(a)") != 0, "reject cmdlinepart.");
    CHECK(cmdline_validate_manifest("mtdparts=nor0:1M(a)") != 0, "reject mtdparts=");
    CHECK(cmdline_validate_manifest("softboot=0 console=ttyS0") != 0, "reject softboot=");
    CHECK(cmdline_validate_manifest("panic=0 console=ttyS0") != 0, "reject panic=");
    CHECK(cmdline_validate_manifest("console=ttyS0\nloglevel=0") != 0, "reject control char");
    CHECK(cmdline_validate_manifest("   ") != 0, "reject whitespace-only");

    /* Dynamic mtdparts extraction + idempotent ro */
    char out1[512], out2[512];
    CHECK(cmdline_extract_mtdparts_ro(STOCK_CMDLINE, out1, sizeof(out1)) == 0, "extract stock mtdparts");
    CHECK(strcmp(out1,
                 "mtdparts=nor0:0x50000(BOOT0)ro,0x1f0000(KERNEL)ro,0x450000(rootfs)ro,"
                 "0x800000(res)ro,0xB0000(config)ro,0x40000(MISC)ro,0x800000(data)ro,"
                 "0x880000(UDISK)ro") == 0,
          "every partition gets ro");

    /* Idempotency */
    CHECK(cmdline_extract_mtdparts_ro(out1, out2, sizeof(out2)) == 0, "idempotent extract");
    CHECK(strcmp(out1, out2) == 0, "mtdparts ro must be idempotent");

    /* lk -> rolk */
    CHECK(cmdline_extract_mtdparts_ro("mtdparts=nor0:0x50000(BOOT0)lk,0x10000(a)ro",
                                      out1, sizeof(out1)) == 0, "lk extract");
    CHECK(strcmp(out1, "mtdparts=nor0:0x50000(BOOT0)rolk,0x10000(a)ro") == 0, "lk becomes rolk");

    /* mtdparts after -- must be ignored -> fail closed */
    CHECK(cmdline_extract_mtdparts_ro("console=ttyS0 -- mtdparts=nor0:0x50000(a)",
                                      out1, sizeof(out1)) != 0, "ignore mtdparts after --");
    g_pass++;
}

static void test_stick_discovery_and_happy_path(void) {
    char root[256];
    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, STOCK_CMDLINE);
    setup_valid_stick(root, "30", 1, 1, NULL);

    char *argv[] = {"tc002-stage1"};
    int rc = stage1_main(1, argv);
    CHECK(rc == STAGE1_RC_SOFTBOOT_OK, "happy path should launch init_module");
    CHECK(g_mock.init_module_called == 1, "init_module called once");
    CHECK(strstr(g_mock.last_mounted_usb_src, "tc002_sdb1") != NULL,
          "must select sdb1 TC002BOOT over sda1 OTHERDISK");
    CHECK(g_mock.saw_ro_remount_before_init_module == 1,
          "must umount, sync, and remount MS_RDONLY before init_module");
    CHECK(g_mock.mount_ro_active == 1, "TC002BOOT must be mounted MS_RDONLY at init_module");

    /* Verify exact Frozen Contract #2 event ordering: umount -> sync -> mount(MS_RDONLY) -> init_module */
    {
        char expected_ro[64];
        snprintf(expected_ro, sizeof(expected_ro), "mount:vfat:/mnt/usb1:flags=%lu",
                 (unsigned long)STAGE1_MS_RDONLY);
        CHECK(g_mock.event_count >= 4, "at least 4 events recorded");
        int n = g_mock.event_count;
        CHECK(strcmp(g_mock.events[n - 4], "umount:/mnt/usb1") == 0, "event -4: umount /mnt/usb1");
        CHECK(strcmp(g_mock.events[n - 3], "sync") == 0, "event -3: sync");
        CHECK(strcmp(g_mock.events[n - 2], expected_ro) == 0, "event -2: mount MS_RDONLY /mnt/usb1");
        CHECK(strcmp(g_mock.events[n - 1], "init_module") == 0, "event -1: init_module");
    }

    /* Check exact frozen init_module params */
    CHECK(strstr(g_mock.init_module_args, "image_path=/mnt/usb1/tc002boot/payload/testp/zImage ") != NULL,
          "image_path param");
    CHECK(strstr(g_mock.init_module_args, "image_sha256=") != NULL, "image_sha256 param");
    CHECK(strstr(g_mock.init_module_args, "cmdline_path=/tmp/stage1.cmdline ") != NULL,
          "cmdline_path param");
    CHECK(strstr(g_mock.init_module_args, "kernel_addr=0x20008000 ") != NULL, "kernel_addr param");
    CHECK(strstr(g_mock.init_module_args, "wdt_sec=30") != NULL, "wdt_sec=30");
    CHECK(strstr(g_mock.init_module_args, "dtb_path=/mnt/usb1/tc002boot/payload/testp/board.dtb ") != NULL,
          "dtb_path param");
    CHECK(strstr(g_mock.init_module_args, "dtb_sha256=") != NULL, "dtb_sha256 param");
    CHECK(strstr(g_mock.init_module_args, "dtb_addr=0x21f00000") != NULL, "dtb_addr param");
    CHECK(strstr(g_mock.init_module_args, "initrd_path=/mnt/usb1/tc002boot/payload/testp/initrd.cpio.gz ") != NULL,
          "initrd_path param");
    CHECK(strstr(g_mock.init_module_args, "initrd_sha256=") != NULL, "initrd_sha256 param");
    CHECK(strstr(g_mock.init_module_args, "initrd_addr=0x22000000") != NULL, "initrd_addr param");

    /* Verify /tmp/stage1.cmdline has prepended enforced tokens */
    char cmd_path[512], cmd_buf[1024];
    snprintf(cmd_path, sizeof(cmd_path), "%s/tmp/stage1.cmdline", root);
    CHECK(read_text(cmd_path, cmd_buf, sizeof(cmd_buf)) == 0, "stage1.cmdline written");
    CHECK(strncmp(cmd_buf, "softboot=1 mtdparts=nor0:0x50000(BOOT0)ro,", 42) == 0,
          "enforced prefix with softboot=1 + mtdparts ro");
    CHECK(strstr(cmd_buf, " panic=5 tc002.attempt=1 console=ttyS0,115200") != NULL,
          "panic=5 + tc002.attempt=1 + manifest cmdline");

    /* Verify state.txt updated to attempts=1, last=booting */
    char st_path[512], st_buf[256];
    snprintf(st_path, sizeof(st_path), "%s/mnt/usb1/tc002boot/state.txt", root);
    CHECK(read_text(st_path, st_buf, sizeof(st_buf)) == 0, "state.txt written");
    CHECK(strcmp(st_buf, "attempts=1\nlast=booting\n") == 0, "state.txt == attempts=1 booting");
    g_pass++;
}

static void test_superfloppy_fat_discovery(void) {
    char root[256];
    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, STOCK_CMDLINE);
    setup_valid_stick(root, NULL, 0, 0, NULL);

    /* Remove sdb1 and make whole-disk sda a superfloppy FAT32 with BPB label TC002BOOT */
    char p[512];
    snprintf(p, sizeof(p), "%s/sys/block/sdb/sdb1/dev", root); unlink(p);
    snprintf(p, sizeof(p), "%s/sys/block/sda/sda1/dev", root); unlink(p);
    snprintf(p, sizeof(p), "%s/dev/sda", root);
    CHECK(write_fat32_image(p, "TC002BOOT", NULL) == 0, "write superfloppy BPB");

    char *argv[] = {"tc002-stage1"};
    int rc = stage1_main(1, argv);
    CHECK(rc == STAGE1_RC_SOFTBOOT_OK, "superfloppy whole-disk FAT must boot");
    CHECK(strstr(g_mock.last_mounted_usb_src, "tc002_sda") != NULL, "selected whole-disk sda");
    CHECK(strstr(g_mock.init_module_args, "wdt_sec=45") != NULL, "default wdt_sec=45");
    CHECK(strstr(g_mock.init_module_args, "dtb_path=") == NULL, "no dtb_path when omitted");
    CHECK(strstr(g_mock.init_module_args, "initrd_path=") == NULL, "no initrd_path when omitted");
    g_pass++;
}

static void test_manifest_and_sha256_rejections(void) {
    char root[256], p[512];
    char *argv[] = {"tc002-stage1"};

    /* 1. format=2 rejected */
    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, STOCK_CMDLINE);
    setup_valid_stick(root, "45", 0, 0, NULL);
    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/manifest.txt", root);
    write_text(p,
               "format=2\npayload=p\nkernel=payload/testp/zImage\n"
               "kernel_sha256=e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\n"
               "loader=loader/tc002-softboot-1624.ko\n"
               "loader_sha256=e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\n"
               "cmdline=console=ttyS0\n");
    CHECK(stage1_main(1, argv) == STAGE1_RC_FALLBACK_FACTORY, "format=2 must fall back");
    CHECK(g_mock.init_module_called == 0, "format=2 must not call init_module");

    /* 2. Missing required key (loader_sha256) */
    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, STOCK_CMDLINE);
    setup_valid_stick(root, "45", 0, 0, NULL);
    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/manifest.txt", root);
    write_text(p,
               "format=1\npayload=p\nkernel=payload/testp/zImage\n"
               "kernel_sha256=e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\n"
               "loader=loader/tc002-softboot-1624.ko\n"
               "cmdline=console=ttyS0\n");
    CHECK(stage1_main(1, argv) == STAGE1_RC_FALLBACK_FACTORY, "missing key must fall back");

    /* 3. Disallowed manifest paths */
    CHECK(manifest_validate_relpath("/abs/kernel") != 0, "reject leading /");
    CHECK(manifest_validate_relpath("../escape") != 0, "reject ..");
    CHECK(manifest_validate_relpath("payload/a/../b") != 0, "reject inner ..");
    CHECK(manifest_validate_relpath("payload/\"quoted\"") != 0, "reject quotes");
    CHECK(manifest_validate_relpath("payload/with space") != 0, "reject whitespace");
    CHECK(manifest_validate_relpath("payload/semi;colon") != 0, "reject semicolon");
    CHECK(manifest_validate_relpath("payload/./zImage") != 0, "reject . segment");
    CHECK(manifest_validate_relpath("payload/custom-4.9.84_r17/zImage") == 0, "allow valid relpath");

    /* 4. Cmdline injection via manifest.txt (e.g., -- or cmdlinepart. or mtdparts=) */
    static const char *const bad_cmds[] = {
        "console=ttyS0 -- init=/bin/sh",
        "console=ttyS0 cmdlinepart.mtdparts=nor0:1M(x)",
        "console=ttyS0 mtdparts=nor0:1M(x)",
        "console=ttyS0 softboot=0",
        "console=ttyS0 panic=0"
    };
    for (size_t i = 0; i < sizeof(bad_cmds) / sizeof(bad_cmds[0]); i++) {
        make_sandbox(root, sizeof(root));
        setup_stock_cmdline(root, STOCK_CMDLINE);
        setup_valid_stick(root, "45", 0, 0, bad_cmds[i]);
        CHECK(stage1_main(1, argv) == STAGE1_RC_FALLBACK_FACTORY, "bad manifest cmdline falls back");
        CHECK(g_mock.init_module_called == 0, "bad manifest cmdline never calls init_module");
    }

    /* 5. SHA-256 mismatch on kernel */
    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, STOCK_CMDLINE);
    setup_valid_stick(root, "45", 0, 0, NULL);
    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/payload/testp/zImage", root);
    write_text(p, "CORRUPTED-KERNEL-BYTES");
    CHECK(stage1_main(1, argv) == STAGE1_RC_FALLBACK_FACTORY, "kernel sha mismatch falls back");
    CHECK(g_mock.init_module_called == 0, "kernel sha mismatch never calls init_module");

    /* 6. SHA-256 mismatch on loader */
    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, STOCK_CMDLINE);
    setup_valid_stick(root, "45", 0, 0, NULL);
    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/loader/tc002-softboot-1624.ko", root);
    write_text(p, "CORRUPTED-LOADER-BYTES");
    CHECK(stage1_main(1, argv) == STAGE1_RC_FALLBACK_FACTORY, "loader sha mismatch falls back");
    CHECK(g_mock.init_module_called == 0, "loader sha mismatch never calls init_module");

    /* 7. SHA-256 mismatch on dtb */
    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, STOCK_CMDLINE);
    setup_valid_stick(root, "45", 1, 0, NULL);
    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/payload/testp/board.dtb", root);
    write_text(p, "CORRUPTED-DTB-BYTES");
    CHECK(stage1_main(1, argv) == STAGE1_RC_FALLBACK_FACTORY, "dtb sha mismatch falls back");
    CHECK(g_mock.init_module_called == 0, "dtb sha mismatch never calls init_module");

    /* 8. SHA-256 mismatch on initrd */
    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, STOCK_CMDLINE);
    setup_valid_stick(root, "45", 0, 1, NULL);
    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/payload/testp/initrd.cpio.gz", root);
    write_text(p, "CORRUPTED-INITRD-BYTES");
    CHECK(stage1_main(1, argv) == STAGE1_RC_FALLBACK_FACTORY, "initrd sha mismatch falls back");
    CHECK(g_mock.init_module_called == 0, "initrd sha mismatch never calls init_module");

    /* 9. Missing mtdparts= in /proc/cmdline fails closed to Pure Factory without incrementing attempts */
    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, "console=ttyS0,115200 root=/dev/mtdblock2 ro");
    setup_valid_stick(root, "45", 0, 0, NULL);
    CHECK(stage1_main(1, argv) == STAGE1_RC_FALLBACK_FACTORY, "missing mtdparts falls back");
    CHECK(g_mock.init_module_called == 0, "missing mtdparts never calls init_module");
    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/state.txt", root);
    CHECK(access(p, F_OK) != 0, "missing mtdparts must not mutate state.txt");

    /* 10. Embedded NUL byte in manifest.txt rejected */
    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, STOCK_CMDLINE);
    setup_valid_stick(root, "45", 0, 0, NULL);
    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/manifest.txt", root);
    {
        int fd = open(p, O_WRONLY | O_APPEND);
        CHECK(fd >= 0, "open manifest for NUL test");
        char nul_tail[4] = {'\n', '\0', 'x', '\n'};
        CHECK(write(fd, nul_tail, sizeof(nul_tail)) == 4, "append NUL");
        close(fd);
    }
    CHECK(stage1_main(1, argv) == STAGE1_RC_FALLBACK_FACTORY, "embedded NUL in manifest rejected");
    CHECK(g_mock.init_module_called == 0, "embedded NUL never calls init_module");
    g_pass++;
}

static void test_loader_compat_verbatim_hash(void) {
    char root[256], p[512], log_buf[1024];
    char *argv[] = {"tc002-stage1"};

    /* 1. Verbatim match against stock #1624 starting with '#' */
    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, STOCK_CMDLINE);
    setup_valid_stick(root, "45", 0, 0, NULL);
    snprintf(g_mock.uname_version, sizeof(g_mock.uname_version),
             "#1624 SMP PREEMPT Wed May 27 13:08:02 UTC 2026");
    CHECK(stage1_main(1, argv) == STAGE1_RC_SOFTBOOT_OK,
          "verbatim #1624 line must match without treating '#' as comment");

    /* 2. Mismatch logs LOADER_INCOMPATIBLE and falls back cleanly */
    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, STOCK_CMDLINE);
    setup_valid_stick(root, "45", 0, 0, NULL);
    snprintf(g_mock.uname_version, sizeof(g_mock.uname_version),
             "#1625 SMP PREEMPT Thu May 28 01:00:00 UTC 2026");
    CHECK(stage1_main(1, argv) == STAGE1_RC_FALLBACK_FACTORY, "mismatched uname must fall back");
    CHECK(g_mock.init_module_called == 0, "mismatched loader never calls init_module");

    snprintf(p, sizeof(p), "%s/mnt/usb1/tc002boot/logs/stage1.log", root);
    CHECK(read_text(p, log_buf, sizeof(log_buf)) == 0, "stage1.log written on mismatch");
    CHECK(strstr(log_buf, "LOADER_INCOMPATIBLE") != NULL, "log contains LOADER_INCOMPATIBLE");
    g_pass++;
}

static void test_attempts_state_machine_and_boot_once_and_wdt_clamp(void) {
    char root[256], st_path[512], once_path[512], st_buf[256];
    char *argv[] = {"tc002-stage1"};

    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, STOCK_CMDLINE);
    setup_valid_stick(root, "5", 0, 0, NULL); /* wdt=5 -> clamps to 10 */

    snprintf(st_path, sizeof(st_path), "%s/mnt/usb1/tc002boot/state.txt", root);
    snprintf(once_path, sizeof(once_path), "%s/mnt/usb1/tc002boot/boot.once", root);

    /* Attempt 1: 0 -> 1 */
    CHECK(stage1_main(1, argv) == STAGE1_RC_SOFTBOOT_OK, "attempt 1 succeeds");
    CHECK(strstr(g_mock.init_module_args, "wdt_sec=10") != NULL, "wdt<10 clamps to 10");
    CHECK(read_text(st_path, st_buf, sizeof(st_buf)) == 0, "read state.txt after attempt 1");
    CHECK(strcmp(st_buf, "attempts=1\nlast=booting\n") == 0, "state 0 -> 1");

    /* Attempt 2: 1 -> 2, test wdt=99 -> clamps to 45 */
    mock_reset(root);
    setup_valid_stick(root, "99", 0, 0, NULL);
    CHECK(stage1_main(1, argv) == STAGE1_RC_SOFTBOOT_OK, "attempt 2 succeeds");
    CHECK(strstr(g_mock.init_module_args, "wdt_sec=45") != NULL, "wdt>45 clamps to 45");
    CHECK(read_text(st_path, st_buf, sizeof(st_buf)) == 0, "read state.txt after attempt 2");
    CHECK(strcmp(st_buf, "attempts=2\nlast=booting\n") == 0, "state 1 -> 2");

    /* Attempt 3: attempts==2 >= max_attempts(2) -> giveup & Pure Factory */
    mock_reset(root);
    CHECK(stage1_main(1, argv) == STAGE1_RC_FALLBACK_FACTORY, "attempt 3 must giveup");
    CHECK(g_mock.init_module_called == 0, "giveup must not call init_module");
    CHECK(read_text(st_path, st_buf, sizeof(st_buf)) == 0, "read state.txt after giveup");
    CHECK(strcmp(st_buf, "attempts=2\nlast=giveup\n") == 0, "state 2 -> giveup");

    /* boot.once present: deletes boot.once, runs trial WITHOUT incrementing attempts, enforces default wdt=45 */
    mock_reset(root);
    setup_valid_stick(root, NULL, 0, 0, NULL); /* no wdt -> default 45 */
    write_text(once_path, "1\n");
    CHECK(stage1_main(1, argv) == STAGE1_RC_SOFTBOOT_OK, "boot.once runs single trial");
    CHECK(access(once_path, F_OK) != 0 && errno == ENOENT, "boot.once deleted before launch");
    CHECK(strstr(g_mock.init_module_args, "wdt_sec=45") != NULL, "boot.once still enforces wdt=45");
    CHECK(g_mock.saw_ro_remount_before_init_module == 1, "boot.once remounts RO before init_module");
    CHECK(read_text(st_path, st_buf, sizeof(st_buf)) == 0, "state.txt preserved after boot.once");
    CHECK(strcmp(st_buf, "attempts=2\nlast=giveup\n") == 0, "boot.once must not increment attempts");
    g_pass++;
}

static void test_fallback_unmount_order_and_log_after_init_module_fail(void) {
    char root[256], log_path[512], log_buf[1024];
    char *argv[] = {"tc002-stage1"};

    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, STOCK_CMDLINE);
    setup_valid_stick(root, "45", 0, 0, NULL);
    g_mock.init_module_rc = -1;
    g_mock.init_module_errno = EINVAL;

    int rc = stage1_main(1, argv);
    CHECK(rc == STAGE1_RC_FALLBACK_FACTORY, "failed init_module must fall back cleanly");
    CHECK(g_mock.execv_called == 1, "must execv /sbin/init");
    CHECK(strcmp(g_mock.execv_path, "/sbin/init") == 0, "execv target is /sbin/init");

    /* Verify log was flushed after RW remount */
    snprintf(log_path, sizeof(log_path), "%s/mnt/usb1/tc002boot/logs/stage1.log", root);
    CHECK(read_text(log_path, log_buf, sizeof(log_buf)) == 0, "stage1.log flushed after init_module failure");
    CHECK(strstr(log_buf, "INIT_MODULE_FAILED") != NULL, "stage1.log records INIT_MODULE_FAILED");

    /*
     * Last 5 umount calls must be in exact order:
     *   /mnt/usb1, /tmp, /sys, /proc, /data
     */
    CHECK(g_mock.umount_count >= 5, "at least 5 umount calls");
    int base = g_mock.umount_count - 5;
    CHECK(strcmp(g_mock.umounts[base + 0], "/mnt/usb1") == 0, "umount 1: /mnt/usb1");
    CHECK(strcmp(g_mock.umounts[base + 1], "/tmp") == 0, "umount 2: /tmp");
    CHECK(strcmp(g_mock.umounts[base + 2], "/sys") == 0, "umount 3: /sys");
    CHECK(strcmp(g_mock.umounts[base + 3], "/proc") == 0, "umount 4: /proc");
    CHECK(strcmp(g_mock.umounts[base + 4], "/data") == 0, "umount 5: /data");
    g_pass++;
}

static void test_stock_routing(void) {
    char root[256], path[512], st_path[512], st_buf[128];
    char *argv[] = {"tc002-stage1"};
    for (int result = -1; result <= 0; result++) {
        make_sandbox(root, sizeof(root));
        setup_stock_cmdline(root, STOCK_CMDLINE);
        setup_valid_stick(root, "30", 1, 0, NULL);
        snprintf(st_path, sizeof(st_path), "%s/mnt/usb1/tc002boot/state.txt", root);
        write_text(st_path, "attempts=1\nlast=booting\n");
        snprintf(path, sizeof(path), "%s/mnt/usb1/tc002boot/boot.mode", root);
        write_text(path, " StOcK \n");
        g_mock.listener_result = result;
        CHECK(stage1_main(1, argv) == STAGE1_RC_FALLBACK_FACTORY, "stock requested");
        CHECK(g_mock.listener_count == 1 && g_mock.execv_called == 1 &&
              !g_mock.init_module_called, "listener result must not block factory init");
        CHECK(read_text(st_path, st_buf, sizeof(st_buf)) == 0 &&
              strcmp(st_buf, "attempts=1\nlast=booting\n") == 0,
              "stock route must leave state.txt untouched");
        CHECK(g_mock.umount_count >= 5, "stock route unmounts all early mounts");
        int base = g_mock.umount_count - 5;
        CHECK(strcmp(g_mock.umounts[base + 0], "/mnt/usb1") == 0 &&
              strcmp(g_mock.umounts[base + 1], "/tmp") == 0 &&
              strcmp(g_mock.umounts[base + 2], "/sys") == 0 &&
              strcmp(g_mock.umounts[base + 3], "/proc") == 0 &&
              strcmp(g_mock.umounts[base + 4], "/data") == 0,
              "stock route preserves exact unmount order");
    }

    /* boot.mode=usb and unrecognized boot.mode both route to USB softboot */
    const char *usb_modes[] = {"usb\n", "garbage\n"};
    for (size_t i = 0; i < sizeof(usb_modes) / sizeof(usb_modes[0]); i++) {
        make_sandbox(root, sizeof(root));
        setup_stock_cmdline(root, STOCK_CMDLINE);
        setup_valid_stick(root, "30", 0, 0, NULL);
        snprintf(path, sizeof(path), "%s/mnt/usb1/tc002boot/boot.mode", root);
        write_text(path, usb_modes[i]);
        CHECK(stage1_main(1, argv) == STAGE1_RC_SOFTBOOT_OK, "usb/unrecognized mode softboots");
        CHECK(!g_mock.listener_count && g_mock.init_module_called == 1,
              "usb/unrecognized mode skips stock listener");
    }

    /* softboot=1 guard overrides boot.mode=stock and fails closed */
    make_sandbox(root, sizeof(root));
    char sb_cmd[4096];
    snprintf(sb_cmd, sizeof(sb_cmd), "%s softboot=1", STOCK_CMDLINE);
    setup_stock_cmdline(root, sb_cmd);
    setup_valid_stick(root, "30", 0, 0, NULL);
    snprintf(path, sizeof(path), "%s/mnt/usb1/tc002boot/boot.mode", root);
    write_text(path, "stock\n");
    CHECK(stage1_main(1, argv) == STAGE1_RC_FAIL_SAFE, "softboot=1 fails closed despite boot.mode=stock");
    CHECK(!g_mock.listener_count && !g_mock.execv_called && !g_mock.init_module_called,
          "softboot=1 must not launch listener or init");

    make_sandbox(root, sizeof(root));
    setup_stock_cmdline(root, STOCK_CMDLINE);
    CHECK(stage1_main(1, argv) == STAGE1_RC_FALLBACK_FACTORY, "absent drive");
    CHECK(!g_mock.listener_count && g_mock.execv_called == 1, "pure factory without listener");

    CHECK(switcher_has_mnt_opt("rw,relatime,fmask=0000,errors=remount-ro", "ro") == 0,
          "errors=remount-ro must not match ro");
    CHECK(switcher_has_mnt_opt("ro,relatime,errors=remount-ro", "ro") == 1, "leading ro matches");
    CHECK(switcher_has_mnt_opt("relatime,ro", "ro") == 1, "trailing ro matches");
    CHECK(switcher_has_mnt_opt("ro", "ro") == 1, "exact ro matches");
    CHECK(switcher_has_mnt_opt("rw,ro,relatime", "ro") == 1, "middle ro matches");
    CHECK(switcher_has_mnt_opt("rw,relatime,rodata", "ro") == 0, "rodata must not match ro");
    CHECK(switcher_has_mnt_opt("", "ro") == 0, "empty opts must not match");
    g_pass++;
}

static void test_static_fixtures(void) {
    /* Verify committed fixtures under tests/fixtures/ parse cleanly */
    char cmd[4096];
    if (cmdline_read_file("tests/fixtures/stock_cmdline.txt", cmd, sizeof(cmd)) == 0) {
        char mtd_ro[512];
        CHECK(cmdline_extract_mtdparts_ro(cmd, mtd_ro, sizeof(mtd_ro)) == 0,
              "fixture stock_cmdline.txt mtdparts extraction");
        CHECK(cmdline_has_token(cmd, "softboot=1") == 0,
              "fixture stock_cmdline.txt has no softboot=1");

        stage1_manifest_t mf;
        char err[128];
        CHECK(manifest_parse_file("tests/fixtures/manifest_valid.txt", &mf, err, sizeof(err)) == 0,
              "fixture manifest_valid.txt parses cleanly");
        CHECK(mf.format == 1 && mf.wdt == 45 && mf.max_attempts == 2, "fixture manifest fields");
        CHECK(manifest_check_loader_compat("tests/fixtures/loader.compat",
                                           "#1624 SMP PREEMPT Wed May 27 13:08:02 UTC 2026") == 1,
              "fixture loader.compat matches #1624");
    }
    g_pass++;
}

#ifdef TC002_HANDOFF_TEST
/* The child runs this same Linux executable from memfd. Test the real readiness
 * protocol without starting init, mounting a disk, or accessing a device. */
static void test_live_handoff(void) {
    stage1_set_sys_hooks(NULL);
    setenv("TC002_HANDOFF_TEST", "listener", 1);
    CHECK(switcher_launch() == 0, "memfd child acknowledged bind");

    int sock = socket(AF_INET, SOCK_STREAM, 0);
    CHECK(sock >= 0, "socket for port 8088 probe");
    struct sockaddr_in addr = {
        .sin_family = AF_INET,
        .sin_port = htons(8088),
        .sin_addr = {.s_addr = htonl(INADDR_LOOPBACK)}
    };
    CHECK(connect(sock, (struct sockaddr *)&addr, sizeof(addr)) == 0,
          "memfd listener accepts connection on 8088");
    const char req[] = "GET /api/status HTTP/1.1\r\nHost: 127.0.0.1:8088\r\nConnection: close\r\n\r\n";
    CHECK(send(sock, req, sizeof(req) - 1, 0) == (ssize_t)(sizeof(req) - 1), "send status probe");
    char resp[1024];
    ssize_t got = 0;
    ssize_t n;
    while ((size_t)got < sizeof(resp) - 1 &&
           (n = recv(sock, resp + got, sizeof(resp) - 1 - (size_t)got, 0)) > 0) {
        got += n;
    }
    resp[got] = '\0';
    close(sock);
    CHECK(strstr(resp, "HTTP/1.1 200 OK") != NULL, "memfd listener serves HTTP 200 on /api/status");

    CHECK(switcher_launch() < 0, "occupied port returns to factory path");
    int status;
    while (waitpid(-1, &status, 0) >= 0 || errno == EINTR) {}
    setenv("TC002_HANDOFF_TEST", "silent", 1);
    CHECK(switcher_launch() < 0, "silent child times out");
    CHECK(waitpid(-1, &status, WNOHANG) <= 0, "silent child already reaped by switcher_launch");
    while (waitpid(-1, &status, 0) >= 0 || errno == EINTR) {}
    unsetenv("TC002_HANDOFF_TEST");
    stage1_set_sys_hooks(&g_hooks);
    g_pass++;
}
#endif

/* ---- Boot switcher: USB app choice ---- */

static void make_boot_dir(char *dir_out, size_t sz) {
    snprintf(dir_out, sz, "/tmp/tc002_sw_test_XXXXXX");
    if (!mkdtemp(dir_out)) {
        perror("mkdtemp");
        exit(1);
    }
}

static void put_file(const char *dir, const char *name, const char *text) {
    char p[512];
    snprintf(p, sizeof(p), "%s/%s", dir, name);
    write_text(p, text);
}

static int file_is(const char *dir, const char *name, const char *want) {
    char p[512], buf[256];
    snprintf(p, sizeof(p), "%s/%s", dir, name);
    if (!want)
        return access(p, F_OK) != 0;
    return read_text(p, buf, sizeof(buf)) == 0 && strcmp(buf, want) == 0;
}

static int parse_apps_text(const char *text, struct switcher_apps *apps) {
    char buf[256];
    snprintf(buf, sizeof(buf), "%s", text);
    return switcher_parse_apps(buf, apps);
}

static void test_switcher_usb_apps_parse(void) {
    struct switcher_apps a;
    CHECK(parse_apps_text("schema=1\ncurrent=awtrix\navailable=awtrix,atomicstack,stock\n"
                          "reverted=atomicstack\n", &a) == 0, "valid usb.apps parses");
    CHECK(a.current == SWITCHER_APP_AWTRIX && a.reverted == SWITCHER_APP_ATOMICSTACK &&
          a.available == 7u, "valid usb.apps fields");
    CHECK(parse_apps_text("schema=1\ncurrent=stock\navailable=stock", &a) == 0 &&
          a.available == (1u << SWITCHER_APP_STOCK) && a.reverted == -1,
          "stock-only usb.apps without trailing newline parses");
    CHECK(parse_apps_text("schema=1\ncurrent=awtrix\navailable=awtrix,stock\nreverted=\n", &a) == 0 &&
          a.reverted == -1, "empty reverted is accepted as none");

    static const char *const bad[] = {
        "",
        "current=awtrix\nschema=1\navailable=awtrix,stock\n",          /* schema not first */
        "schema=2\ncurrent=awtrix\navailable=awtrix,stock\n",          /* unknown schema */
        "schema=1\ncurrent=awtrix\n",                                  /* missing available */
        "schema=1\navailable=awtrix,stock\n",                          /* missing current */
        "schema=1\ncurrent=awtrix\navailable=awtrix\n",                /* stock not listed */
        "schema=1\ncurrent=atomicstack\navailable=awtrix,stock\n",     /* current unavailable */
        "schema=1\ncurrent=awtrix\navailable=awtrix,nshbox,stock\n",   /* unknown app */
        "schema=1\ncurrent=awtrix\navailable=awtrix,awtrix,stock\n",   /* duplicate app */
        "schema=1\ncurrent=awtrix\navailable=awtrix,,stock\n",         /* empty item */
        "schema=1\ncurrent=awtrix\navailable=awtrix,stock\nreverted=x\n",
        "schema=1\ncurrent=awtrix\ncurrent=awtrix\navailable=awtrix,stock\n",
        "schema=1\r\ncurrent=awtrix\r\navailable=awtrix,stock\r\n",   /* CRLF */
        "schema=1\ncurrent=AWTRIX\navailable=AWTRIX,stock\n",          /* case */
        "schema=1\ncurrent=awtrix\navailable=awtrix,stock\n\n",        /* blank line */
        "schema=1\ncurrent=awtrix\navailable=awtrix,stock\nextra=1\n", /* unknown key */
        "schema=1\ncurrent=awtrix\navailable=awtrix,stock\njunk\n",
    };
    for (size_t i = 0; i < sizeof(bad) / sizeof(bad[0]); i++) {
        a.available = 99u;
        if (parse_apps_text(bad[i], &a) == 0 || a.available != 99u) {
            fprintf(stderr, "FAIL [%s]: malformed usb.apps #%zu accepted\n", __func__, i);
            g_fail++;
            return;
        }
    }

    char dir[256];
    make_boot_dir(dir, sizeof(dir));
    int fd = open(dir, O_RDONLY | O_DIRECTORY);
    CHECK(fd >= 0, "open boot dir");
    CHECK(switcher_read_apps(fd, &a) == 1, "missing usb.apps reports absent");
    CHECK(switcher_read_app(fd) == -1, "missing usb.app reports none");
    CHECK(switcher_app_allowed(fd, "atomicstack") && switcher_app_allowed(fd, "stock") &&
          !switcher_app_allowed(fd, "nshbox") && !switcher_app_allowed(fd, "") &&
          !switcher_app_allowed(fd, "awtrix "), "without usb.apps only the allowlist applies");

    put_file(dir, "usb.apps", "schema=1\ncurrent=awtrix\navailable=awtrix,stock\n");
    CHECK(switcher_read_apps(fd, &a) == 0 && a.current == SWITCHER_APP_AWTRIX, "read usb.apps");
    CHECK(switcher_app_allowed(fd, "awtrix") && switcher_app_allowed(fd, "stock") &&
          !switcher_app_allowed(fd, "atomicstack"), "usb.apps limits apps to available ones");

    char big[400];
    memset(big, 'a', sizeof(big) - 1);
    big[sizeof(big) - 1] = 0;
    memcpy(big, "schema=1\ncurrent=awtrix\navailable=awtrix,stock\nreverted=", 56);
    put_file(dir, "usb.apps", big);
    CHECK(switcher_read_apps(fd, &a) == -1, "oversized usb.apps rejected");
    CHECK(!switcher_app_allowed(fd, "awtrix"), "unreadable usb.apps allows nothing");

    char p[512];
    snprintf(p, sizeof(p), "%s/usb.apps", dir);
    int wfd = open(p, O_WRONLY | O_CREAT | O_TRUNC, 0644);
    CHECK(wfd >= 0 && write(wfd, "schema=1\ncurrent=awtrix\0\navailable=awtrix,stock\n", 48) == 48,
          "write usb.apps with NUL");
    close(wfd);
    CHECK(switcher_read_apps(fd, &a) == -1, "usb.apps with NUL rejected");
    unlink(p);
    CHECK(symlink("/etc/passwd", p) == 0, "symlink usb.apps");
    CHECK(switcher_read_apps(fd, &a) == -1, "symlinked usb.apps rejected");
    unlink(p);

    put_file(dir, "usb.app", "atomicstack\n");
    CHECK(switcher_read_app(fd) == SWITCHER_APP_ATOMICSTACK, "usb.app read");
    put_file(dir, "usb.app", "stock");
    CHECK(switcher_read_app(fd) == SWITCHER_APP_STOCK, "usb.app without newline read");
    put_file(dir, "usb.app", "nshbox\n");
    CHECK(switcher_read_app(fd) == -1, "unknown usb.app rejected");
    put_file(dir, "usb.app", "awtrix\n\n");
    CHECK(switcher_read_app(fd) == -1, "usb.app with extra line rejected");
    unlink(p);
    snprintf(p, sizeof(p), "%s/usb.app", dir);
    unlink(p);
    close(fd);
    rmdir(dir);
    g_pass++;
}

static void test_switcher_commit_app(void) {
    char dir[256], p[512];
    make_boot_dir(dir, sizeof(dir));
    int fd = open(dir, O_RDONLY | O_DIRECTORY);
    CHECK(fd >= 0, "open boot dir");

    put_file(dir, "softboot.fail", "1\n");
    CHECK(switcher_commit_mode(fd, "usb", "atomicstack") == 0, "usb with app commits");
    CHECK(file_is(dir, "usb.app", "atomicstack\n") && file_is(dir, "boot.mode", "usb\n") &&
          file_is(dir, "switcher.log", "usb atomicstack\n") && file_is(dir, "softboot.fail", NULL),
          "usb with app writes usb.app, boot.mode and log");

    CHECK(switcher_commit_mode(fd, "stock", NULL) == 0, "stock commits");
    CHECK(file_is(dir, "usb.app", "atomicstack\n") && file_is(dir, "boot.mode", "stock\n") &&
          file_is(dir, "switcher.log", "stock\n"), "stock leaves usb.app untouched");

    CHECK(switcher_commit_mode(fd, "usb", NULL) == 0, "usb without app commits");
    CHECK(file_is(dir, "usb.app", "atomicstack\n") && file_is(dir, "boot.mode", "usb\n") &&
          file_is(dir, "switcher.log", "usb\n"), "usb without app leaves usb.app untouched");

    CHECK(switcher_commit_mode(fd, "stock", "awtrix") < 0 &&
          switcher_commit_mode(fd, "usb", "nshbox") < 0 &&
          switcher_commit_mode(fd, "usb", "awtrix\n") < 0, "invalid app combinations refused");
    CHECK(file_is(dir, "usb.app", "atomicstack\n") && file_is(dir, "boot.mode", "usb\n") &&
          file_is(dir, "switcher.log", "usb\n"), "refused commits write nothing");

    /* Ordering: a boot.mode that cannot be replaced still leaves the new
     * usb.app behind, so usb.app is written first. */
    snprintf(p, sizeof(p), "%s/boot.mode", dir);
    unlink(p);
    mkdir(p, 0755);
    char inner[600];
    snprintf(inner, sizeof(inner), "%s/keep", p);
    write_text(inner, "x");
    CHECK(switcher_commit_mode(fd, "usb", "awtrix") < 0, "blocked boot.mode fails the commit");
    CHECK(file_is(dir, "usb.app", "awtrix\n"), "usb.app written before boot.mode");
    unlink(inner);
    rmdir(p);

    /* A usb.app that cannot be replaced stops the commit before boot.mode. */
    snprintf(p, sizeof(p), "%s/usb.app", dir);
    unlink(p);
    mkdir(p, 0755);
    snprintf(inner, sizeof(inner), "%s/keep", p);
    write_text(inner, "x");
    CHECK(switcher_commit_mode(fd, "usb", "awtrix") < 0, "blocked usb.app fails the commit");
    CHECK(file_is(dir, "boot.mode", NULL), "boot.mode not written when usb.app fails");
    unlink(inner);
    rmdir(p);

    const char *names[] = {"switcher.log", "usb.app", "boot.mode", "softboot.fail"};
    for (size_t i = 0; i < sizeof(names) / sizeof(names[0]); i++) {
        snprintf(p, sizeof(p), "%s/%s", dir, names[i]);
        unlink(p);
    }
    close(fd);
    CHECK(rmdir(dir) == 0, "no temporary files left behind");
    g_pass++;
}

#if defined(__linux__) && defined(TC002_SWITCHER_TEST)
/* Drive the real HTTP handler on loopback against a temporary tc002boot. */
static int http(int port, const char *req, char *resp, size_t cap) {
    int sock = socket(AF_INET, SOCK_STREAM, 0);
    struct sockaddr_in addr = {.sin_family = AF_INET, .sin_port = htons((unsigned short)port),
                               .sin_addr = {.s_addr = htonl(INADDR_LOOPBACK)}};
    if (sock < 0 || connect(sock, (struct sockaddr *)&addr, sizeof(addr))) {
        if (sock >= 0) close(sock);
        return -1;
    }
    size_t len = strlen(req), done = 0;
    while (done < len) {
        ssize_t n = send(sock, req + done, len - done, 0);
        if (n <= 0) { close(sock); return -1; }
        done += (size_t)n;
    }
    size_t got = 0;
    ssize_t n;
    while (got < cap - 1 && (n = recv(sock, resp + got, cap - 1 - got, 0)) > 0)
        got += (size_t)n;
    resp[got] = 0;
    close(sock);
    int code = 0;
    return sscanf(resp, "HTTP/1.1 %d", &code) == 1 ? code : -1;
}

static int connect_local(int port) {
    int sock = socket(AF_INET, SOCK_STREAM, 0);
    struct sockaddr_in addr = {.sin_family = AF_INET, .sin_port = htons((unsigned short)port),
                               .sin_addr = {.s_addr = htonl(INADDR_LOOPBACK)}};
    if (sock >= 0 && connect(sock, (struct sockaddr *)&addr, sizeof(addr))) {
        close(sock);
        return -1;
    }
    return sock;
}

static int post(int port, const char *path, const char *cookie, const char *body,
                char *resp, size_t cap) {
    char req[1024];
    snprintf(req, sizeof(req),
             "POST %s HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nOrigin: http://127.0.0.1:%d\r\n"
             "Content-Type: application/x-www-form-urlencoded\r\nContent-Length: %zu\r\n"
             "%s%s%s\r\n%s",
             path, port, port, strlen(body), cookie ? "Cookie: tc002=" : "", cookie ? cookie : "",
             cookie ? "\r\n" : "", body);
    return http(port, req, resp, cap);
}

static int get(int port, const char *path, const char *cookie, char *resp, size_t cap) {
    char req[512];
    snprintf(req, sizeof(req), "GET %s HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n%s%s%s\r\n", path, port,
             cookie ? "Cookie: tc002=" : "", cookie ? cookie : "", cookie ? "\r\n" : "");
    return http(port, req, resp, cap);
}

static int copy_after(const char *hay, const char *marker, char out[65]) {
    const char *p = strstr(hay, marker);
    if (!p || strspn(p + strlen(marker), "0123456789abcdef") < 64)
        return -1;
    memcpy(out, p + strlen(marker), 64);
    out[64] = 0;
    return 0;
}

static void test_switcher_web_apps(void) {
    char dir[256], resp[65536], body[256], cookie[65], token[65];
    make_boot_dir(dir, sizeof(dir));
    put_file(dir, "switcher.auth", "unclaimed\n");
    int dfd = open(dir, O_RDONLY | O_DIRECTORY);
    CHECK(dfd >= 0 && switcher_set(dfd, "test-password") == 0, "seed switcher password");
    close(dfd);

    int port = 18000 + (int)(getpid() % 2000);
    int ready[2];
    CHECK(pipe(ready) == 0, "ready pipe");
    pid_t child = fork();
    CHECK(child >= 0, "fork web switcher");
    if (child == 0) {
        close(ready[0]);
        setenv("TC002_WEB_TEST_ROOT", dir, 1);
        setenv("TC002_WEB_NO_REBOOT", "1", 1);
        setenv("TC002_WEB_TEST_USB", "1", 1);
        alarm(60);
        _exit(switcher_web(port, ready[1]));
    }
    close(ready[1]);
    char r = 0;
    ssize_t rn = read(ready[0], &r, 1);
    close(ready[0]);
    int ok = 0;
    do {
        if (rn != 1 || r != 'R') break;

        if (post(port, "/login", NULL, "password=test-password", resp, sizeof resp) != 303 ||
            copy_after(resp, "Set-Cookie: tc002=", cookie)) break;

        /* Without usb.apps the page keeps the single Boot USB button. */
        if (get(port, "/", cookie, resp, sizeof resp) != 200 || copy_after(resp, "name=\"token\" value=\"", token) ||
            !strstr(resp, ">Boot USB</button>") || strstr(resp, "Boot USB &middot;")) {
            fprintf(stderr, "FAIL: fallback page\n"); break;
        }
        if (get(port, "/api/status", NULL, resp, sizeof resp) != 200 || strstr(resp, "usb_app")) {
            fprintf(stderr, "FAIL: status without usb.apps\n"); break;
        }

        put_file(dir, "usb.apps", "schema=1\ncurrent=awtrix\navailable=awtrix,atomicstack,stock\n"
                                  "reverted=atomicstack\n");
        put_file(dir, "usb.app", "awtrix\n");
        if (get(port, "/", cookie, resp, sizeof resp) != 200 ||
            !strstr(resp, "value=\"stock\">Boot stock</button>") ||
            !strstr(resp, "value=\"awtrix\">Boot USB &middot; AWTRIX</button>") ||
            !strstr(resp, "value=\"atomicstack\">Boot USB &middot; Atomicstack</button>") ||
            strstr(resp, ">Boot USB</button>") || strstr(resp, "Ulanzi UI</button>") ||
            !strstr(resp, "Atomicstack did not start correctly last time; the clock went back to AWTRIX.") ||
            !strstr(resp, "class=\"on\" name=\"app\" value=\"awtrix\">") ||
            !strstr(resp, "Next USB app") || !strstr(resp, "</dt><dd>AWTRIX</dd><dt>Last USB boot") ||
            !strstr(resp, "</section><section><h2>Root filesystem</h2>") ||
            !strstr(resp, "<summary>Diagnostics</summary>") || !strstr(resp, "</main></div></html>")) {
            fprintf(stderr, "FAIL: per-app page\n%s\n", resp); break;
        }
        if (get(port, "/", NULL, resp, sizeof resp) != 200 || strstr(resp, "Boot USB")) {
            fprintf(stderr, "FAIL: signed-out page shows switch buttons\n"); break;
        }
        if (get(port, "/api/status", NULL, resp, sizeof resp) != 200 ||
            !strstr(resp, "\"usb_app\":\"awtrix\",\"usb_apps\":[\"awtrix\",\"atomicstack\",\"stock\"],"
                          "\"reverted\":\"atomicstack\"}") ||
            !strstr(resp, "\"boot_mode\":\"usb\"")) {
            fprintf(stderr, "FAIL: status fields\n%s\n", resp); break;
        }

        /* Only stock as a non-USB app: fall back to the single button. */
        put_file(dir, "usb.apps", "schema=1\ncurrent=stock\navailable=stock\n");
        if (get(port, "/", cookie, resp, sizeof resp) != 200 || !strstr(resp, ">Boot USB</button>") ||
            strstr(resp, "Boot USB &middot;")) {
            fprintf(stderr, "FAIL: stock-only fallback\n"); break;
        }
        /* Malformed usb.apps: fall back and omit the list from status. */
        put_file(dir, "usb.apps", "schema=1\ncurrent=awtrix\navailable=awtrix,<b>,stock\n");
        if (get(port, "/", cookie, resp, sizeof resp) != 200 || !strstr(resp, ">Boot USB</button>") ||
            strstr(resp, "<b>")) {
            fprintf(stderr, "FAIL: malformed fallback\n"); break;
        }
        if (get(port, "/api/status", NULL, resp, sizeof resp) != 200 || strstr(resp, "usb_apps") ||
            !strstr(resp, "\"usb_app\":\"awtrix\"")) {
            fprintf(stderr, "FAIL: malformed status\n"); break;
        }

        put_file(dir, "usb.apps", "schema=1\ncurrent=awtrix\navailable=awtrix,stock\n");
        /* Rejections write nothing. */
        static const char *const rejected[] = {"mode=usb&app=atomicstack", "mode=usb&app=nshbox",
                                               "mode=usb&app=", "mode=stock&app=awtrix",
                                               "mode=usb&app=awtrix&app=stock"};
        int bad = 0;
        for (size_t i = 0; i < sizeof(rejected) / sizeof(rejected[0]); i++) {
            snprintf(body, sizeof body, "%s&token=%s", rejected[i], token);
            if (post(port, "/switch", cookie, body, resp, sizeof resp) != 400 ||
                !file_is(dir, "usb.app", "awtrix\n") || !file_is(dir, "boot.mode", NULL) ||
                !file_is(dir, "switcher.log", NULL)) {
                fprintf(stderr, "FAIL: rejected body %s\n", rejected[i]);
                bad = 1;
                break;
            }
        }
        if (bad) break;

        snprintf(body, sizeof body, "mode=usb&app=stock&token=%s", token);
        if (post(port, "/switch", cookie, body, resp, sizeof resp) != 200 ||
            !file_is(dir, "usb.app", "stock\n") || !file_is(dir, "boot.mode", "usb\n") ||
            !file_is(dir, "switcher.log", "usb stock\n")) {
            fprintf(stderr, "FAIL: usb app=stock\n"); break;
        }
        snprintf(body, sizeof body, "token=%s&mode=usb&app=awtrix", token);
        if (post(port, "/switch", cookie, body, resp, sizeof resp) != 200 ||
            !file_is(dir, "usb.app", "awtrix\n") || !file_is(dir, "boot.mode", "usb\n") ||
            !file_is(dir, "switcher.log", "usb awtrix\n")) {
            fprintf(stderr, "FAIL: usb app=awtrix\n"); break;
        }
        snprintf(body, sizeof body, "mode=stock&token=%s", token);
        if (post(port, "/switch", cookie, body, resp, sizeof resp) != 200 ||
            !file_is(dir, "usb.app", "awtrix\n") || !file_is(dir, "boot.mode", "stock\n") ||
            !file_is(dir, "switcher.log", "stock\n")) {
            fprintf(stderr, "FAIL: stock leaves usb.app\n"); break;
        }
        /* Without usb.apps, any allowlisted app is accepted. */
        char p[512];
        snprintf(p, sizeof p, "%s/usb.apps", dir);
        unlink(p);
        snprintf(body, sizeof body, "mode=usb&app=atomicstack&token=%s", token);
        if (post(port, "/switch", cookie, body, resp, sizeof resp) != 200 ||
            !file_is(dir, "usb.app", "atomicstack\n") || !file_is(dir, "boot.mode", "usb\n")) {
            fprintf(stderr, "FAIL: allowlisted app without usb.apps\n"); break;
        }
        /* The CSRF token is still required with an app. */
        snprintf(body, sizeof body, "mode=usb&app=awtrix&token=%064d", 0);
        if (post(port, "/switch", cookie, body, resp, sizeof resp) != 403 ||
            !file_is(dir, "usb.app", "atomicstack\n")) {
            fprintf(stderr, "FAIL: token required\n"); break;
        }
        /* Experimental panel control: signed-in USB page only; nothing here
         * holds the SPI device, so "off" finds no app and changes nothing. */
        if (get(port, "/", cookie, resp, sizeof resp) != 200 ||
            !strstr(resp, "<h2>LED panel <span class=\"c wn\">Experimental</span></h2>") ||
            !strstr(resp, "value=\"off\">Turn panel off</button>")) {
            fprintf(stderr, "FAIL: panel section\n"); break;
        }
        if (get(port, "/", NULL, resp, sizeof resp) != 200 || strstr(resp, "LED panel")) {
            fprintf(stderr, "FAIL: signed-out page shows the panel control\n"); break;
        }
        snprintf(body, sizeof body, "action=off&token=%064d", 0);
        if (post(port, "/panel", cookie, body, resp, sizeof resp) != 403) {
            fprintf(stderr, "FAIL: panel token required\n"); break;
        }
        snprintf(body, sizeof body, "action=dim&token=%s", token);
        if (post(port, "/panel", cookie, body, resp, sizeof resp) != 400) {
            fprintf(stderr, "FAIL: unknown panel action\n"); break;
        }
        snprintf(body, sizeof body, "action=off&mode=usb&token=%s", token);
        if (post(port, "/panel", cookie, body, resp, sizeof resp) != 400) {
            fprintf(stderr, "FAIL: extra panel field\n"); break;
        }
        if (get(port, "/", cookie, resp, sizeof resp) != 200 ||
            !strstr(resp, "name=\"hours\" type=\"number\" min=\"0\" max=\"168\" value=\"12\"")) {
            fprintf(stderr, "FAIL: panel hours field\n"); break;
        }
        static const char *const bad_hours[] = {"action=off&hours=169", "action=off&hours=abc",
                                                "action=off&hours=", "action=off&hours=0012",
                                                "action=on&hours=1"};
        for (size_t i = 0; i < sizeof(bad_hours) / sizeof(bad_hours[0]) && !bad; i++) {
            snprintf(body, sizeof body, "%s&token=%s", bad_hours[i], token);
            if (post(port, "/panel", cookie, body, resp, sizeof resp) != 400) {
                fprintf(stderr, "FAIL: panel %s\n", bad_hours[i]);
                bad = 1;
            }
        }
        if (bad) break;
        snprintf(body, sizeof body, "action=off&hours=0&token=%s", token);
        if (post(port, "/panel", cookie, body, resp, sizeof resp) != 409) {
            fprintf(stderr, "FAIL: panel off for 0 hours without an owner\n"); break;
        }
        snprintf(body, sizeof body, "action=off&token=%s", token);
        if (post(port, "/panel", cookie, body, resp, sizeof resp) != 409 ||
            !strstr(resp, "No app is drawing on the panel.")) {
            fprintf(stderr, "FAIL: panel off without an owner\n%s\n", resp); break;
        }
        snprintf(body, sizeof body, "action=on&token=%s", token);
        if (post(port, "/panel", cookie, body, resp, sizeof resp) != 303) {
            fprintf(stderr, "FAIL: panel on\n"); break;
        }
        /* A browser's spare connection that stays silent must neither block
         * other requests nor get an error reply when it is used later. */
        int idle = connect_local(port), gone = connect_local(port);
        if (gone >= 0)
            close(gone);
        long long t0 = (long long)time(NULL);
        if (idle < 0 || get(port, "/api/status", NULL, resp, sizeof resp) != 200 || time(NULL) - t0 > 1) {
            fprintf(stderr, "FAIL: request behind an idle connection\n");
            if (idle >= 0) close(idle);
            break;
        }
        sleep(4);
        static const char late[] = "GET /api/status HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n";
        size_t got = 0;
        ssize_t n = send(idle, late, sizeof late - 1, 0);
        while (n > 0 && got < sizeof resp - 1 && (n = recv(idle, resp + got, sizeof resp - 1 - got, 0)) > 0)
            got += (size_t)n;
        resp[got] = 0;
        close(idle);
        if (strncmp(resp, "HTTP/1.1 200", 12)) {
            fprintf(stderr, "FAIL: late request on a spare connection\n%s\n", resp); break;
        }
        /* Large cookie headers fit; beyond the limit the reply says why. */
        static char big[9000];
        memset(big, 'a', sizeof big - 1);
        big[5000] = 0;
        char *req = malloc(10000);
        snprintf(req, 10000, "GET /api/status HTTP/1.1\r\nHost: 127.0.0.1\r\nCookie: x=%s\r\n\r\n", big);
        int big_ok = http(port, req, resp, sizeof resp) == 200;
        big[5000] = 'a';
        snprintf(req, 10000, "GET /api/status HTTP/1.1\r\nHost: 127.0.0.1\r\nCookie: x=%s\r\n\r\n", big);
        int big_rejected = http(port, req, resp, sizeof resp) == 400 && strstr(resp, "Request too large.");
        free(req);
        if (!big_ok || !big_rejected) {
            fprintf(stderr, "FAIL: request size limit (%d %d)\n", big_ok, big_rejected); break;
        }
        ok = 1;
    } while (0);
    kill(child, SIGTERM);
    int status;
    waitpid(child, &status, 0);
    const char *names[] = {"switcher.log", "usb.app", "usb.apps", "boot.mode", "switcher.auth"};
    for (size_t i = 0; i < sizeof(names) / sizeof(names[0]); i++) {
        char p[512];
        snprintf(p, sizeof p, "%s/%s", dir, names[i]);
        unlink(p);
    }
    rmdir(dir);
    CHECK(ok, "web switcher USB app flow");
    g_pass++;
}
#endif

int main(int argc, char **argv) {
#ifdef TC002_HANDOFF_TEST
    if (argc == 2 && !strcmp(argv[1], "--stock-web")) {
        const char *mode = getenv("TC002_HANDOFF_TEST");
        if (!mode) return 1;
        alarm(4);
        if (!strcmp(mode, "silent")) { for (;;) pause(); }
        return stage1_main(argc, argv);
    }
#else
    (void)argc;
    (void)argv;
#endif
    stage1_set_sys_hooks(&g_hooks);

    test_probe();
    test_softboot_guard_fail_closed();
    test_cmdline_mtdparts_ro_and_injection();
    test_stick_discovery_and_happy_path();
    test_superfloppy_fat_discovery();
    test_manifest_and_sha256_rejections();
    test_loader_compat_verbatim_hash();
    test_attempts_state_machine_and_boot_once_and_wdt_clamp();
    test_fallback_unmount_order_and_log_after_init_module_fail();
    test_static_fixtures();
    test_stock_routing();
    test_switcher_usb_apps_parse();
    test_switcher_commit_app();
#if defined(__linux__) && defined(TC002_SWITCHER_TEST)
    test_switcher_web_apps();
#endif
#ifdef TC002_HANDOFF_TEST
    test_live_handoff();
#endif

    printf("test_stage1 summary: %d passed, %d failed\n", g_pass, g_fail);
    return (g_fail == 0) ? 0 : 1;
}
