#define _GNU_SOURCE
#include "stick.h"

#include "cmdline.h"
#include "state.h"

#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

#ifdef __linux__
#include <sys/sysmacros.h>
#endif

#ifdef TC002_STAGE1_TEST
static const stage1_sys_hooks_t *g_sys_hooks = NULL;

void stage1_set_sys_hooks(const stage1_sys_hooks_t *hooks) {
    g_sys_hooks = hooks;
}

const stage1_sys_hooks_t *stage1_get_sys_hooks(void) {
    return g_sys_hooks;
}
#endif

int stage1_mount(const char *src, const char *target, const char *fstype,
                 unsigned long flags, const void *data) {
#ifdef TC002_STAGE1_TEST
    if (g_sys_hooks && g_sys_hooks->mount_fn) {
        return g_sys_hooks->mount_fn(src, target, fstype, flags, data);
    }
#endif
#ifdef __linux__
    return mount(src, target, fstype, flags, data);
#else
    (void)src;
    (void)target;
    (void)fstype;
    (void)flags;
    (void)data;
    errno = ENOSYS;
    return -1;
#endif
}

int stage1_umount(const char *target) {
#ifdef TC002_STAGE1_TEST
    if (g_sys_hooks && g_sys_hooks->umount_fn) {
        return g_sys_hooks->umount_fn(target);
    }
#endif
#ifdef __linux__
    return umount(target);
#else
    (void)target;
    errno = ENOSYS;
    return -1;
#endif
}

void stage1_sync(void) {
#ifdef TC002_STAGE1_TEST
    if (g_sys_hooks && g_sys_hooks->sync_fn) {
        g_sys_hooks->sync_fn();
        return;
    }
#endif
    sync();
}

int stage1_mknod_blk(const char *path, unsigned int maj, unsigned int min) {
#ifdef TC002_STAGE1_TEST
    if (g_sys_hooks && g_sys_hooks->mknod_blk_fn) {
        return g_sys_hooks->mknod_blk_fn(path, maj, min);
    }
#endif
#ifdef __linux__
    unlink(path);
    return mknod(path, S_IFBLK | 0600, makedev(maj, min));
#else
    (void)path;
    (void)maj;
    (void)min;
    errno = ENOSYS;
    return -1;
#endif
}

static uint16_t le16(const uint8_t *p) {
    return (uint16_t)p[0] | ((uint16_t)p[1] << 8);
}

static uint32_t le32(const uint8_t *p) {
    return (uint32_t)p[0] |
           ((uint32_t)p[1] << 8) |
           ((uint32_t)p[2] << 16) |
           ((uint32_t)p[3] << 24);
}

static int is_pow2(unsigned int v) {
    return v != 0 && (v & (v - 1U)) == 0;
}

static ssize_t pread_exact(int fd, uint8_t *buf, size_t want, off_t off) {
    size_t got = 0;
    while (got < want) {
        ssize_t n = pread(fd, buf + got, want - got, off + (off_t)got);
        if (n < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        if (n == 0) {
            break;
        }
        got += (size_t)n;
    }
    return (ssize_t)got;
}

static void copy_fat_label11(const uint8_t raw[11], char out[12]) {
    memcpy(out, raw, 11);
    out[11] = '\0';
    size_t len = 11;
    while (len > 0 && (out[len - 1] == ' ' || out[len - 1] == '\0')) {
        out[--len] = '\0';
    }
}

static int scan_fat_root_label(int fd, uint64_t root_off, size_t max_bytes,
                               char label_out[12]) {
    uint8_t buf[4096];
    size_t to_read = max_bytes < sizeof(buf) ? max_bytes : sizeof(buf);
    if (to_read < 32) {
        return 0;
    }
    ssize_t got = pread_exact(fd, buf, to_read, (off_t)root_off);
    if (got < 32) {
        return 0;
    }

    size_t entries = (size_t)got / 32U;
    for (size_t i = 0; i < entries; i++) {
        const uint8_t *e = buf + i * 32U;
        if (e[0] == 0x00) {
            break;
        }
        if (e[0] == 0xE5) {
            continue;
        }
        uint8_t attr = e[11];
        /* Skip LFN entries */
        if ((attr & 0x3FU) == 0x0FU) {
            continue;
        }
        /* Volume label entry: ATTR_VOLUME_ID (0x08) without ATTR_DIRECTORY (0x10) */
        if ((attr & 0x08U) != 0 && (attr & 0x10U) == 0) {
            copy_fat_label11(e, label_out);
            if (label_out[0] != '\0') {
                return 1;
            }
        }
    }
    return 0;
}

int stick_read_fat_label_fd(int fd, char label_out[12]) {
    if (fd < 0 || !label_out) {
        return -1;
    }
    label_out[0] = '\0';

    uint8_t sec0[512];
    if (pread_exact(fd, sec0, sizeof(sec0), 0) != (ssize_t)sizeof(sec0)) {
        return -1;
    }

    /* Validate FAT VBR signature and jump instruction */
    if (sec0[510] != 0x55 || sec0[511] != 0xAA) {
        return -1;
    }
    if (sec0[0] != 0xEB && sec0[0] != 0xE9) {
        return -1;
    }

    uint16_t bytes_per_sec = le16(sec0 + 11);
    uint8_t sec_per_clus = sec0[13];
    uint16_t rsvd_sec_cnt = le16(sec0 + 14);
    uint8_t num_fats = sec0[16];
    uint16_t root_ent_cnt = le16(sec0 + 17);
    uint16_t fat_sz_16 = le16(sec0 + 22);
    uint32_t fat_sz_32 = le32(sec0 + 36);
    uint32_t root_clus = le32(sec0 + 44);

    if (bytes_per_sec < 512 || bytes_per_sec > 4096 || !is_pow2(bytes_per_sec)) {
        return -1;
    }
    if (sec_per_clus == 0 || sec_per_clus > 128 || !is_pow2(sec_per_clus)) {
        return -1;
    }
    if (rsvd_sec_cnt == 0 || num_fats == 0 || num_fats > 2) {
        return -1;
    }

    /* FAT32 check */
    if (fat_sz_16 == 0 && root_ent_cnt == 0 && fat_sz_32 > 0 && root_clus >= 2) {
        uint64_t data_start_sec = (uint64_t)rsvd_sec_cnt +
                                  (uint64_t)num_fats * (uint64_t)fat_sz_32;
        uint64_t root_sec = data_start_sec +
                            (uint64_t)(root_clus - 2U) * (uint64_t)sec_per_clus;
        uint64_t root_off = root_sec * (uint64_t)bytes_per_sec;
        size_t clus_bytes = (size_t)sec_per_clus * (size_t)bytes_per_sec;

        if (scan_fat_root_label(fd, root_off, clus_bytes, label_out)) {
            return 0;
        }
        if (sec0[66] == 0x29 || sec0[66] == 0x28 ||
            memcmp(sec0 + 82, "FAT32", 5) == 0) {
            copy_fat_label11(sec0 + 71, label_out);
            return (label_out[0] != '\0') ? 0 : -1;
        }
        return -1;
    }

    /* FAT12/FAT16 fallback */
    if (fat_sz_16 > 0 && root_ent_cnt > 0) {
        uint64_t root_off = ((uint64_t)rsvd_sec_cnt +
                             (uint64_t)num_fats * (uint64_t)fat_sz_16) *
                            (uint64_t)bytes_per_sec;
        size_t root_bytes = (size_t)root_ent_cnt * 32U;

        if (scan_fat_root_label(fd, root_off, root_bytes, label_out)) {
            return 0;
        }
        if (sec0[38] == 0x29 || sec0[38] == 0x28 ||
            memcmp(sec0 + 54, "FAT", 3) == 0) {
            copy_fat_label11(sec0 + 43, label_out);
            return (label_out[0] != '\0') ? 0 : -1;
        }
    }

    return -1;
}

static int parse_sys_dev(const char *sys_path, unsigned int *maj_out,
                         unsigned int *min_out) {
    int fd = open(sys_path, O_RDONLY);
    if (fd < 0) {
        return -1;
    }
    char buf[64];
    ssize_t n = read(fd, buf, sizeof(buf) - 1);
    close(fd);
    if (n <= 0) {
        return -1;
    }
    buf[n] = '\0';
    unsigned int maj = 0, min = 0;
    if (sscanf(buf, "%u:%u", &maj, &min) != 2) {
        return -1;
    }
    *maj_out = maj;
    *min_out = min;
    return 0;
}

int stick_enable_usb_host(void) {
    char path[256];
    if (stage1_path(path, sizeof(path),
                    "/sys/bus/platform/devices/soc:usbotg/usb_host") != 0) {
        return -1;
    }
    int fd = open(path, O_RDONLY);
    if (fd < 0) {
        if (errno == ENOENT) {
            return 0;
        }
        stage1_logf("usb_host open failed: %s\n", strerror(errno));
        return -1;
    }
    char buf[64];
    ssize_t n = read(fd, buf, sizeof(buf) - 1);
    close(fd);
    if (n > 0) {
        buf[n] = '\0';
        for (ssize_t i = 0; i < n; i++) {
            if (buf[i] == '\n' || buf[i] == '\r') {
                buf[i] = ' ';
            }
        }
        stage1_logf("usb_host: %s\n", buf);
    }
    return 0;
}

static int cmp_disk_names(const void *a, const void *b) {
    return strcmp((const char *)a, (const char *)b);
}

static int probe_candidate(const char *sys_dev_path, const char *cand_name,
                           stick_info_t *out) {
    unsigned int maj = 0, min = 0;
    if (parse_sys_dev(sys_dev_path, &maj, &min) != 0) {
        return 0;
    }

    char probe_node[256];
    if (stage1_path(probe_node, sizeof(probe_node), "/tmp/tc002_probe_dev") != 0) {
        return 0;
    }

    int fd = -1;
#ifdef TC002_STAGE1_TEST
    /* In test mode, open simulated block image at <TC002_ROOT>/dev/<cand_name> */
    char sim_rel[64];
    char sim_path[256];
    snprintf(sim_rel, sizeof(sim_rel), "/dev/%s", cand_name);
    if (stage1_path(sim_path, sizeof(sim_path), sim_rel) == 0) {
        fd = open(sim_path, O_RDONLY);
    }
#endif
    if (fd < 0) {
        if (stage1_mknod_blk(probe_node, maj, min) != 0) {
            return 0;
        }
        fd = open(probe_node, O_RDONLY);
    }
    if (fd < 0) {
        unlink(probe_node);
        return 0;
    }

    char label[12];
    int has_label = (stick_read_fat_label_fd(fd, label) == 0);
    close(fd);
    unlink(probe_node);

    if (!has_label || strcmp(label, TC002_BOOT_LABEL) != 0) {
        return 0;
    }

    /* Match found! Create persistent device node in /tmp/ */
    char boot_node[256];
    char node_rel[64];
    snprintf(node_rel, sizeof(node_rel), "/tmp/tc002_%s", cand_name);
    if (stage1_path(boot_node, sizeof(boot_node), node_rel) != 0) {
        return 0;
    }
    if (stage1_mknod_blk(boot_node, maj, min) != 0) {
        stage1_logf("mknod %s (%u:%u) failed: %s\n",
                    boot_node, maj, min, strerror(errno));
        return 0;
    }

    char mnt_parent[256];
    char mnt_path[256];
    if (stage1_path(mnt_parent, sizeof(mnt_parent), "/mnt") != 0 ||
        stage1_path(mnt_path, sizeof(mnt_path), "/mnt/usb1") != 0) {
        unlink(boot_node);
        return 0;
    }
    (void)mkdir(mnt_parent, 0755);
    (void)mkdir(mnt_path, 0755);

    if (stage1_mount(boot_node, mnt_path, "vfat", 0, NULL) != 0) {
        stage1_logf("mount %s on %s failed: %s\n",
                    boot_node, mnt_path, strerror(errno));
        unlink(boot_node);
        return 0;
    }

    memset(out, 0, sizeof(*out));
    snprintf(out->dev_name, sizeof(out->dev_name), "%s", cand_name);
    snprintf(out->dev_node, sizeof(out->dev_node), "%s", boot_node);
    snprintf(out->mnt_path, sizeof(out->mnt_path), "%s", mnt_path);
    out->maj = maj;
    out->min = min;
    out->mounted = 1;
    out->ro = 0;

    stage1_logf("STICK_FOUND dev=%s (%u:%u) label=%s\n",
                cand_name, maj, min, label);
    return 1;
}

static int scan_once(stick_info_t *out, int *saw_any_sd) {
    char sys_block[256];
    if (stage1_path(sys_block, sizeof(sys_block), "/sys/block") != 0) {
        return 0;
    }

    DIR *d = opendir(sys_block);
    if (!d) {
        return 0;
    }

    char disks[32][32];
    size_t ndisks = 0;
    struct dirent *de;
    while ((de = readdir(d)) != NULL) {
        if (strncmp(de->d_name, "sd", 2) == 0 && de->d_name[2] != '\0') {
            if (ndisks < 32 && strlen(de->d_name) < sizeof(disks[0])) {
                snprintf(disks[ndisks], sizeof(disks[0]), "%s", de->d_name);
                ndisks++;
            }
        }
    }
    closedir(d);

    if (ndisks == 0) {
        return 0;
    }
    *saw_any_sd = 1;

    qsort(disks, ndisks, sizeof(disks[0]), cmp_disk_names);

    for (size_t i = 0; i < ndisks; i++) {
        /* Check partitions sd*1..sd*4 first */
        for (int part = 1; part <= 4; part++) {
            char cand[40];
            char dev_path[320];
            snprintf(cand, sizeof(cand), "%s%d", disks[i], part);
            snprintf(dev_path, sizeof(dev_path), "%s/%s/%s/dev",
                     sys_block, disks[i], cand);
            if (probe_candidate(dev_path, cand, out)) {
                return 1;
            }
        }
        /* Check whole-disk superfloppy FAT */
        char dev_path[320];
        snprintf(dev_path, sizeof(dev_path), "%s/%s/dev", sys_block, disks[i]);
        if (probe_candidate(dev_path, disks[i], out)) {
            return 1;
        }
    }

    return 0;
}

int stick_discover_and_mount(stick_info_t *out, int timeout_ms) {
    if (!out) {
        return -1;
    }
    memset(out, 0, sizeof(*out));

    int elapsed = 0;
    int saw_usb = 0;
    char usb11_path[256];
    int has_usb11_path = (stage1_path(usb11_path, sizeof(usb11_path),
                                      "/sys/bus/usb/devices/1-1") == 0);

    for (;;) {
        int saw_sd = 0;
        if (scan_once(out, &saw_sd)) {
            return 0;
        }
        if (saw_sd || (has_usb11_path && access(usb11_path, F_OK) == 0)) {
            saw_usb = 1;
        }
        if (elapsed >= timeout_ms) {
            break;
        }
        /* Fast exit at 2.5s if no USB device appeared at all */
        if (!saw_usb && elapsed >= 2500) {
            break;
        }
        usleep(100000);
        elapsed += 100;
    }

    return -1;
}

int stick_remount_ro_clean(stick_info_t *st) {
    if (!st || !st->mounted) {
        return -1;
    }

    /* Frozen Contract #2: umount("/mnt/usb1"), sync(), immediately remount MS_RDONLY */
    if (stage1_umount(st->mnt_path) != 0) {
        stage1_logf("umount %s failed: %s\n", st->mnt_path, strerror(errno));
        return -1;
    }
    st->mounted = 0;

    stage1_sync();

    if (stage1_mount(st->dev_node, st->mnt_path, "vfat", STAGE1_MS_RDONLY, NULL) != 0) {
        stage1_logf("MS_RDONLY remount %s failed: %s\n", st->mnt_path, strerror(errno));
        return -1;
    }
    st->mounted = 1;
    st->ro = 1;
    return 0;
}

int stick_remount_rw_for_log(stick_info_t *st) {
    if (!st || !st->mounted) {
        return -1;
    }
    if (!st->ro) {
        return 0;
    }
    if (stage1_mount(st->dev_node, st->mnt_path, "vfat", STAGE1_MS_REMOUNT, NULL) == 0) {
        st->ro = 0;
        return 0;
    }
    if (stage1_umount(st->mnt_path) == 0 &&
        stage1_mount(st->dev_node, st->mnt_path, "vfat", 0, NULL) == 0) {
        st->ro = 0;
        return 0;
    }
    return -1;
}
