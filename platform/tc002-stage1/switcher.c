#define _GNU_SOURCE
#include "switcher.h"
#include "sha256.h"
#include "stick.h"

#include <ctype.h>
#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>
#include <sys/file.h>
#include <sys/stat.h>
#include <unistd.h>
#ifdef __linux__
#include <dirent.h>
#include <mntent.h>
#include <sys/mount.h>
#include <sys/sysmacros.h>
#include <sys/syscall.h>
#include <sys/random.h>
#endif

#define PREFIX "pbkdf2-sha256:600000:"
#define PREFIX_LEN (sizeof(PREFIX) - 1)
static const char digits[] = "0123456789abcdef";

void switcher_wipe(void *p, size_t n) {
    volatile unsigned char *v = (volatile unsigned char *)p;
    while (n--)
        *v++ = 0;
}

int switcher_ct_eq(const char *a, const char *b, size_t n) {
    volatile unsigned char diff = 0;
    for (size_t i = 0; i < n; i++)
        diff |= (unsigned char)a[i] ^ (unsigned char)b[i];
    return diff == 0;
}

int switcher_has_mnt_opt(const char *opts, const char *want) {
    if (!opts || !want || !*want)
        return 0;
    size_t wlen = strlen(want);
    const char *p = opts;
    while (*p) {
        const char *comma = strchr(p, ',');
        size_t len = comma ? (size_t)(comma - p) : strlen(p);
        if (len == wlen && !strncmp(p, want, wlen))
            return 1;
        if (!comma)
            break;
        p = comma + 1;
    }
    return 0;
}

static int read_all_fd(int fd, char *out, size_t want) {
    size_t got = 0;
    while (got < want) {
        ssize_t n = read(fd, out + got, want - got);
        if (n < 0) {
            if (errno == EINTR)
                continue;
            return -1;
        }
        if (n == 0)
            return -1;
        got += (size_t)n;
    }
    return 0;
}

static int write_all_fd(int fd, const char *buf, size_t len) {
    size_t done = 0;
    while (done < len) {
        ssize_t n = write(fd, buf + done, len - done);
        if (n < 0) {
            if (errno == EINTR)
                continue;
            return -1;
        }
        if (n == 0)
            return -1;
        done += (size_t)n;
    }
    return 0;
}

static int read_text(int dir, const char *name, char *out, size_t cap) {
    int fd = openat(dir, name, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC);
    if (fd < 0)
        return -1;
    struct stat st;
    int ok = 0;
    size_t sz = 0;
    if (!fstat(fd, &st) && S_ISREG(st.st_mode) && st.st_size >= 0 && (uintmax_t)st.st_size < cap) {
        sz = (size_t)st.st_size;
        if (!read_all_fd(fd, out, sz) && !memchr(out, 0, sz)) {
            char extra;
            ssize_t eof;
            do {
                eof = read(fd, &extra, 1);
            } while (eof < 0 && errno == EINTR);
            ok = (eof == 0);
        }
    }
    close(fd);
    if (!ok)
        return -1;
    out[sz] = 0;
    return 0;
}

int switcher_mode(int dir) {
    char mode[64];
    if (read_text(dir, "boot.mode", mode, sizeof mode))
        return 0;
    char *start = mode;
    while (isspace((unsigned char)*start))
        ++start;
    size_t n = strlen(start);
    while (n && isspace((unsigned char)start[n - 1]))
        start[--n] = 0;
    return !strcasecmp(start, "stock");
}

int switcher_random_hex(char *hex, size_t bytes) {
    unsigned char buf[64];
    if (bytes > sizeof buf)
        return -1;
    size_t got = 0;
#ifdef __linux__
    while (got < bytes) {
        ssize_t n = syscall(SYS_getrandom, buf + got, bytes - got, GRND_NONBLOCK);
        if (n < 0) {
            if (errno == EINTR)
                continue;
            if (errno == ENOSYS || errno == EAGAIN)
                break;
            switcher_wipe(buf, sizeof buf);
            return -1;
        }
        if (n == 0)
            break;
        got += (size_t)n;
    }
#endif
    if (got < bytes) {
        int fd = open("/dev/urandom", O_RDONLY | O_CLOEXEC);
        if (fd < 0) {
            switcher_wipe(buf, sizeof buf);
            return -1;
        }
        while (got < bytes) {
            ssize_t n = read(fd, buf + got, bytes - got);
            if (n < 0) {
                if (errno == EINTR)
                    continue;
                close(fd);
                switcher_wipe(buf, sizeof buf);
                return -1;
            }
            if (n == 0) {
                close(fd);
                switcher_wipe(buf, sizeof buf);
                return -1;
            }
            got += (size_t)n;
        }
        close(fd);
    }
    for (size_t i = 0; i < bytes; i++) {
        hex[i * 2] = digits[buf[i] >> 4];
        hex[i * 2 + 1] = digits[buf[i] & 15];
    }
    hex[2 * bytes] = 0;
    switcher_wipe(buf, sizeof buf);
    return 0;
}

static int replace_text(int dir, const char *name, const char *text) {
    char tmp[40] = ".switch-";
    if (switcher_random_hex(tmp + 8, 12))
        return -1;
    int fd = openat(dir, tmp, O_CREAT | O_EXCL | O_WRONLY | O_NOFOLLOW | O_CLOEXEC, 0600);
    if (fd < 0)
        return -1;
    size_t n = strlen(text);
    int ok = !write_all_fd(fd, text, n) && !fsync(fd);
    if (close(fd))
        ok = 0;
    if (ok && !renameat(dir, tmp, dir, name))
        return fsync(dir);
    unlinkat(dir, tmp, 0);
    return -1;
}

int switcher_replace_text(int dir, const char *name, const char *text) { return replace_text(dir, name, text); }

static const char *const app_names[SWITCHER_APP_COUNT] = {"awtrix", "atomicstack", "stock"};

const char *switcher_app_name(int index) {
    return index >= 0 && index < SWITCHER_APP_COUNT ? app_names[index] : NULL;
}

int switcher_app_index(const char *name, size_t len) {
    for (int i = 0; name && i < SWITCHER_APP_COUNT; i++)
        if (strlen(app_names[i]) == len && !strncmp(name, app_names[i], len))
            return i;
    return -1;
}

/* usb.apps is written by the USB OS: "schema=1" first, then current=,
 * available= and an optional reverted=, each at most once, LF lines. Anything
 * else rejects the whole file so the page falls back to the plain button. */
int switcher_parse_apps(char *text, struct switcher_apps *apps) {
    struct switcher_apps out = {0, -1, -1};
    unsigned seen = 0;
    int line_no = 0;
    char *line;
    size_t len = strlen(text);
    if (len && text[len - 1] == '\n')
        text[len - 1] = 0;
    while ((line = strsep(&text, "\n")) != NULL) {
        char *value = strchr(line, '=');
        if (!value)
            return -1;
        *value++ = 0;
        size_t vlen = strlen(value);
        unsigned key = !strcmp(line, "schema")      ? 1u
                       : !strcmp(line, "current")   ? 2u
                       : !strcmp(line, "available") ? 4u
                       : !strcmp(line, "reverted")  ? 8u
                                                    : 0u;
        if (!key || (seen & key) || ((key == 1u) != (line_no++ == 0)))
            return -1;
        seen |= key;
        if (key == 1u) {
            if (strcmp(value, "1"))
                return -1;
        } else if (key == 4u) {
            char *item;
            while ((item = strsep(&value, ",")) != NULL) {
                int i = switcher_app_index(item, strlen(item));
                if (i < 0 || (out.available & (1u << i)))
                    return -1;
                out.available |= 1u << i;
            }
        } else if (key == 8u && !vlen) {
            continue;
        } else {
            int i = switcher_app_index(value, vlen);
            if (i < 0)
                return -1;
            *(key == 2u ? &out.current : &out.reverted) = i;
        }
    }
    if ((seen & 7u) != 7u || !(out.available & (1u << SWITCHER_APP_STOCK)) ||
        !(out.available & (1u << out.current)))
        return -1;
    *apps = out;
    return 0;
}

/* Returns 0 when parsed, 1 when the file does not exist, -1 when unreadable
 * or malformed. */
int switcher_read_apps(int dir, struct switcher_apps *apps) {
    char text[256];
    struct stat st;
    if (fstatat(dir, "usb.apps", &st, AT_SYMLINK_NOFOLLOW))
        return errno == ENOENT ? 1 : -1;
    if (read_text(dir, "usb.apps", text, sizeof text))
        return -1;
    return switcher_parse_apps(text, apps);
}

/* Returns the app index from usb.app, or -1 when missing or invalid. */
int switcher_read_app(int dir) {
    char text[32];
    if (read_text(dir, "usb.app", text, sizeof text))
        return -1;
    size_t len = strlen(text);
    if (len && text[len - 1] == '\n')
        --len;
    return switcher_app_index(text, len);
}

/* A requested app must be on the allowlist and, when the USB OS has
 * published usb.apps, listed there as available. */
int switcher_app_allowed(int dir, const char *app) {
    int i = app ? switcher_app_index(app, strlen(app)) : -1;
    if (i < 0)
        return 0;
    struct switcher_apps apps;
    int rc = switcher_read_apps(dir, &apps);
    return rc == 1 || (rc == 0 && (apps.available & (1u << i)));
}

int switcher_commit_mode(int dir, const char *mode, const char *app) {
    const char *line;
    char log[24], pick[16];
    if (!strcmp(mode, "usb"))
        line = "usb\n";
    else if (!strcmp(mode, "stock") && !app)
        line = "stock\n";
    else
        return -1;
    if (app) {
        int i = switcher_app_index(app, strlen(app));
        if (i < 0)
            return -1;
        snprintf(log, sizeof log, "usb %s\n", app_names[i]);
        snprintf(pick, sizeof pick, "%s\n", app_names[i]);
    }
    /* Log the requested action before committing it. The app pick is saved
     * before the mode file, which is the final commit point used on next
     * boot. Never reset stage1 attempt limits. */
    if (replace_text(dir, "switcher.log", app ? log : line))
        return -1;
    if (app && replace_text(dir, "usb.app", pick))
        return -1;
    if (!strcmp(mode, "usb") && unlinkat(dir, "softboot.fail", 0) && errno != ENOENT)
        return -1;
    return replace_text(dir, "boot.mode", line);
}

static int valid_record(const char *record) {
    if (!record || strlen(record) != PREFIX_LEN + 32 + 1 + 64 + 1)
        return 0;
    if (strncmp(record, PREFIX, PREFIX_LEN))
        return 0;
    if (strspn(record + PREFIX_LEN, digits) != 32 || record[PREFIX_LEN + 32] != ':' ||
        strspn(record + PREFIX_LEN + 33, digits) != 64 || record[PREFIX_LEN + 97] != '\n')
        return 0;
    return 1;
}

int switcher_auth(int dir, char record[160]) {
    if (read_text(dir, "switcher.auth", record, 160))
        return -1;
    if (!strcmp(record, "unclaimed\n"))
        return 0;
    return valid_record(record) ? 1 : -1;
}

static int valid_password(const char *pw) {
    size_t len = strlen(pw);
    if (!len || len > 128)
        return 0;
    for (size_t i = 0; i < len; i++)
        if ((unsigned char)pw[i] < 32 || pw[i] == 127)
            return 0;
    return 1;
}

/* PBKDF2-HMAC-SHA256, one 32-byte block. Precompute keyed SHA states. */
static void derive(const char *pw, const char *salt_hex, char hex[65]) {
    unsigned char key[64] = {0}, pad[64], salt_block[20] = {0}, u[32], out[32];
    size_t len = strlen(pw);
    sha256_ctx_t inner, outer, ctx;
    if (len > 64) {
        sha256_init(&ctx);
        sha256_update(&ctx, (const unsigned char *)pw, len);
        sha256_final(&ctx, key);
    } else
        memcpy(key, pw, len);
    sha256_init(&inner);
    sha256_init(&outer);
    for (int j = 0; j < 64; j++)
        pad[j] = key[j] ^ 0x36;
    sha256_update(&inner, pad, 64);
    for (int j = 0; j < 64; j++)
        pad[j] = key[j] ^ 0x5c;
    sha256_update(&outer, pad, 64);
    for (int j = 0; j < 16; j++) {
        salt_block[j] = (unsigned char)(((strchr(digits, salt_hex[2 * j]) - digits) << 4) |
                                        (strchr(digits, salt_hex[2 * j + 1]) - digits));
    }
    salt_block[19] = 1;
    memset(out, 0, sizeof out);
    for (unsigned i = 0; i < 600000; i++) {
        ctx = inner;
        sha256_update(&ctx, i ? u : salt_block, i ? sizeof u : sizeof salt_block);
        sha256_final(&ctx, u);
        ctx = outer;
        sha256_update(&ctx, u, sizeof u);
        sha256_final(&ctx, u);
        for (int j = 0; j < 32; j++)
            out[j] ^= u[j];
    }
    for (int j = 0; j < 32; j++) {
        hex[2 * j] = digits[out[j] >> 4];
        hex[2 * j + 1] = digits[out[j] & 15];
    }
    hex[64] = 0;
    switcher_wipe(key, sizeof key);
    switcher_wipe(pad, sizeof pad);
    switcher_wipe(salt_block, sizeof salt_block);
    switcher_wipe(u, sizeof u);
    switcher_wipe(out, sizeof out);
    switcher_wipe(&inner, sizeof inner);
    switcher_wipe(&outer, sizeof outer);
    switcher_wipe(&ctx, sizeof ctx);
}

int switcher_verify(const char *record, const char *password) {
    if (!valid_password(password) || !valid_record(record))
        return 0;
    char hex[65];
    derive(password, record + PREFIX_LEN, hex);
    int match = switcher_ct_eq(hex, record + PREFIX_LEN + 33, 64);
    switcher_wipe(hex, sizeof hex);
    return match;
}

int switcher_set(int dir, const char *password) {
    char record[160], salt[33], hex[65];
    if (!valid_password(password) || switcher_auth(dir, record) < 0 ||
        switcher_random_hex(salt, 16)) {
        switcher_wipe(record, sizeof record);
        switcher_wipe(salt, sizeof salt);
        return -1;
    }
    derive(password, salt, hex);
    snprintf(record, sizeof record, PREFIX "%s:%s\n", salt, hex);
    int rc = replace_text(dir, "switcher.auth", record);
    switcher_wipe(hex, sizeof hex);
    switcher_wipe(record, sizeof record);
    switcher_wipe(salt, sizeof salt);
    return rc;
}

int switcher_password_stdin(void) {
    char pw[131];
    int rc = 1;
    if (fgets(pw, sizeof pw, stdin)) {
        char *nl = strchr(pw, '\n');
        if (nl && getchar() == EOF) {
            *nl = 0;
            int fd = switcher_open(1);
            if (fd >= 0) {
                rc = switcher_set(fd, pw) ? 1 : 0;
                close(fd);
            }
        }
    }
    switcher_wipe(pw, sizeof pw);
    return rc;
}

#ifdef __linux__
/* Anchor writes to the open directory on the verified filesystem. A private
 * mount is detached before return and released by closing the directory. */
static int boot_directory(const char *mountpoint, dev_t device) {
    int root = open(mountpoint, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC);
    if (root < 0)
        return -1;
    struct stat st;
    int dir = -1;
    if (!fstat(root, &st) && st.st_dev == device)
        dir = openat(root, "tc002boot", O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC);
    close(root);
    if (dir >= 0 && (fstat(dir, &st) || st.st_dev != device)) {
        close(dir);
        return -1;
    }
    return dir;
}

static int existing_mount(dev_t device, int writable, int *found) {
    FILE *f = setmntent("/proc/mounts", "r");
    if (!f) {
        *found = 1;
        return -1;
    }
    struct mntent *ent;
    int dir = -1;
    while ((ent = getmntent(f))) {
        if (strcmp(ent->mnt_type, "vfat"))
            continue;
        struct stat st;
        if (stat(ent->mnt_dir, &st) || st.st_dev != device)
            continue;
        *found = 1;
        if (writable && switcher_has_mnt_opt(ent->mnt_opts, "ro"))
            continue;
        dir = boot_directory(ent->mnt_dir, device);
        if (dir >= 0)
            break;
    }
    endmntent(f);
    return dir;
}

static int private_mount(const char *node, dev_t device, int writable) {
    char path[] = "/tmp/tc002-web-mount-XXXXXX";
    if (!mkdtemp(path))
        return -1;
    int dir = -1;
    unsigned long flags = MS_NOSUID | MS_NODEV | MS_NOEXEC | (writable ? 0 : MS_RDONLY);
    int mounted = -1;
    for (int attempt = 0; attempt < 20; attempt++) {
        mounted = mount(node, path, "vfat", flags, NULL);
        if (!mounted || errno != EBUSY)
            break;
        usleep(100000);
    }
    if (!mounted) {
        dir = boot_directory(path, device);
        if (umount2(path, MNT_DETACH) && dir >= 0) {
            close(dir);
            dir = -1;
        }
    }
    rmdir(path);
    return dir;
}

static int mounted_dir(int writable) {
    DIR *devices = opendir("/sys/class/block");
    if (!devices)
        return -1;
    char tmp[] = "/tmp/tc002-web-dev-XXXXXX";
    if (!mkdtemp(tmp)) {
        closedir(devices);
        return -1;
    }
    char node[96];
    snprintf(node, sizeof node, "%s/device", tmp);
    int dir = -1;
    struct dirent *entry;
    while ((entry = readdir(devices))) {
        if (strncmp(entry->d_name, "sd", 2))
            continue;
        char sysdev[320];
        snprintf(sysdev, sizeof sysdev, "/sys/class/block/%s/dev", entry->d_name);
        FILE *f = fopen(sysdev, "r");
        if (!f)
            continue;
        unsigned int maj, min;
        int fields = fscanf(f, "%u:%u", &maj, &min);
        fclose(f);
        if (fields != 2)
            continue;
        dev_t device = makedev(maj, min);
        char devpath[320];
        snprintf(devpath, sizeof devpath, "/dev/block/vold/%u:%u", maj, min);
        int fd = open(devpath, O_RDONLY | O_NONBLOCK | O_CLOEXEC);
        if (fd < 0) {
            snprintf(devpath, sizeof devpath, "/dev/block/%s", entry->d_name);
            fd = open(devpath, O_RDONLY | O_NONBLOCK | O_CLOEXEC);
        }
        if (fd < 0) {
            snprintf(devpath, sizeof devpath, "/dev/%s", entry->d_name);
            fd = open(devpath, O_RDONLY | O_NONBLOCK | O_CLOEXEC);
        }
        if (fd < 0 && !mknod(node, S_IFBLK | 0600, device))
            fd = open(node, O_RDONLY | O_NONBLOCK | O_CLOEXEC);
        struct stat st;
        char label[12];
        int valid = fd >= 0 && !fstat(fd, &st) && S_ISBLK(st.st_mode) && st.st_rdev == device &&
                    !stick_read_fat_label_fd(fd, label) && !strcmp(label, TC002_BOOT_LABEL);
        if (valid) {
            int found = 0;
            dir = existing_mount(device, writable, &found);
            if (!found) {
                snprintf(devpath, sizeof devpath, "/proc/self/fd/%d", fd);
                dir = private_mount(devpath, device, writable);
            }
        }
        if (fd >= 0)
            close(fd);
        unlink(node);
        if (valid)
            break;
    }
    rmdir(tmp);
    closedir(devices);
    return dir;
}
#endif

int switcher_open(int writable) {
    int dir = -1;
#ifdef TC002_SWITCHER_TEST
    const char *test = getenv("TC002_WEB_TEST_ROOT");
    if (test) {
        dir = open(test, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC);
    } else
#endif
    {
#ifdef __linux__
        dir = mounted_dir(writable);
#else
        (void)writable;
#endif
    }
    if (dir >= 0 && flock(dir, writable ? LOCK_EX : LOCK_SH)) {
        close(dir);
        return -1;
    }
    return dir;
}
