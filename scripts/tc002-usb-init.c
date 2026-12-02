#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <stdarg.h>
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

    g_log_fd = open("/data/usb-init.log", O_WRONLY | O_CREAT | O_TRUNC, 0644);
    logf_line("tc002-usb-init start (pid=%d)\n", (int)getpid());

    mount_or_ignore_busy("proc", "/proc", "proc");
    mount_or_ignore_busy("sysfs", "/sys", "sysfs");
    mount_or_ignore_busy("tmpfs", "/tmp", "tmpfs");

    int hfd = open("/sys/bus/platform/devices/soc:usbotg/usb_host", O_RDONLY);
    if (hfd < 0) {
        logf_line("open usb_host failed: %s; fallback NOR\n", strerror(errno));
        fallback_nor();
    }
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

    logf_line("PIVOT_START dev=%u:%u\n", maj, min);
    if (g_log_fd >= 0) {
        fsync(g_log_fd);
        close(g_log_fd);
        g_log_fd = -1;
    }

    umount("/tmp");
    umount("/sys");
    umount("/proc");
    sync();
    umount("/data");

    if (chdir("/mnt/usb1") != 0) {
        umount("/mnt/usb1");
        fallback_nor();
    }

    if (syscall(SYS_pivot_root, ".", "mnt/usbotg") != 0) {
        if (chdir("/") != 0) {
            /* ignore */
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
