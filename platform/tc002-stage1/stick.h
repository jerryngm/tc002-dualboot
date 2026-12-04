#ifndef TC002_STAGE1_STICK_H
#define TC002_STAGE1_STICK_H

#include <stddef.h>
#include <stdint.h>

#ifdef __linux__
#include <sys/mount.h>
#define STAGE1_MS_RDONLY  MS_RDONLY
#define STAGE1_MS_REMOUNT MS_REMOUNT
#else
#define STAGE1_MS_RDONLY  1UL
#define STAGE1_MS_REMOUNT 32UL
#endif

#define TC002_BOOT_LABEL "TC002BOOT"

typedef struct {
    char dev_name[32];
    char dev_node[256];
    char mnt_path[256];
    unsigned int maj;
    unsigned int min;
    int mounted;
    int ro;
} stick_info_t;

#ifdef TC002_STAGE1_TEST
typedef struct {
    int (*mount_fn)(const char *src, const char *target, const char *fstype,
                    unsigned long flags, const void *data);
    int (*umount_fn)(const char *target);
    void (*sync_fn)(void);
    int (*mknod_blk_fn)(const char *path, unsigned int maj, unsigned int min);
    int (*uname_version_fn)(char *buf, size_t buf_sz);
    long (*init_module_fn)(const void *buf, unsigned long len, const char *args);
    int (*execv_init_fn)(const char *path, char *const argv[]);
    void (*wdt_reboot_1s)(void);
    int (*is_pid1_fn)(void);
    int (*launch_switcher_fn)(void);
} stage1_sys_hooks_t;

void stage1_set_sys_hooks(const stage1_sys_hooks_t *hooks);
const stage1_sys_hooks_t *stage1_get_sys_hooks(void);
#endif

/* Thin syscall wrappers (hookable under TC002_STAGE1_TEST) */
int stage1_mount(const char *src, const char *target, const char *fstype,
                 unsigned long flags, const void *data);
int stage1_umount(const char *target);
void stage1_sync(void);
int stage1_mknod_blk(const char *path, unsigned int maj, unsigned int min);

/* Read FAT32/FAT16/FAT12 volume label (checks root dir volume-ID entry + BPB). */
int stick_read_fat_label_fd(int fd, char label_out[12]);

/* Enable USB host via /sys/bus/platform/devices/soc:usbotg/usb_host if present. */
int stick_enable_usb_host(void);

/*
 * Scan /sys/block/sd* (partitions sd*1..4 and whole-disk sd*) for FAT volume
 * label TC002BOOT, mknod into /tmp/, and mount RW at /mnt/usb1.
 * Returns 0 if found and mounted, -1 otherwise.
 */
int stick_discover_and_mount(stick_info_t *out, int timeout_ms);

/*
 * Frozen Contract #2 sequence:
 *   umount("/mnt/usb1") -> sync() -> mount(dev_node, "/mnt/usb1", "vfat", MS_RDONLY, NULL)
 */
int stick_remount_ro_clean(stick_info_t *st);

/* Remount /mnt/usb1 RW briefly so fallback diagnostics can be flushed to FAT. */
int stick_remount_rw_for_log(stick_info_t *st);

#endif /* TC002_STAGE1_STICK_H */
