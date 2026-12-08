#define _GNU_SOURCE
#include "env.h"
#include "mtd.h"
#include "ramlog.h"
#include "sha256.h"

#include <ctype.h>
#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/mman.h>
#include <sys/utsname.h>
#include <sys/wait.h>
#include <unistd.h>

static void json_write_escaped(FILE *out, const char *s) {
    fputc('"', out);
    for (const unsigned char *p = (const unsigned char *)s; p && *p; p++) {
        switch (*p) {
            case '"':  fputs("\\\"", out); break;
            case '\\': fputs("\\\\", out); break;
            case '\b': fputs("\\b", out); break;
            case '\f': fputs("\\f", out); break;
            case '\n': fputs("\\n", out); break;
            case '\r': fputs("\\r", out); break;
            case '\t': fputs("\\t", out); break;
            default:
                if (*p < 0x20U) {
                    fprintf(out, "\\u%04x", (unsigned)*p);
                } else {
                    fputc((int)*p, out);
                }
                break;
        }
    }
    fputc('"', out);
}

static int join_root_path(const char *root_prefix, const char *rel_abs, char *out, size_t cap) {
    const char *pfx = (root_prefix && root_prefix[0] != '\0') ? root_prefix : "";
    int n = snprintf(out, cap, "%s%s", pfx, rel_abs);
    return (n < 0 || (size_t)n >= cap) ? -1 : 0;
}

/*
 * Check <root>/proc/cmdline for exact whitespace-tokenized "softboot=1".
 * Returns: 1 if present, 0 if absent, -1 if /proc/cmdline could not be read.
 */
static int check_proc_cmdline_softboot(const char *root_prefix) {
    char path[512];
    if (join_root_path(root_prefix, "/proc/cmdline", path, sizeof(path)) != 0) {
        return -1;
    }
    int fd = open(path, O_RDONLY);
    if (fd < 0) return -1;

    char buf[4096];
    ssize_t n = read(fd, buf, sizeof(buf) - 1);
    close(fd);
    if (n < 0) return -1;
    buf[n] = '\0';

    const char *p = buf;
    while (*p) {
        while (*p && (*p == ' ' || *p == '\t' || *p == '\n' || *p == '\r')) p++;
        if (!*p) break;
        const char *start = p;
        while (*p && *p != ' ' && *p != '\t' && *p != '\n' && *p != '\r') p++;
        size_t len = (size_t)(p - start);
        if (len == 10 && memcmp(start, "softboot=1", 10) == 0) {
            return 1;
        }
    }
    return 0;
}

static int refuse_if_softboot(const char *root_prefix, int fail_closed_on_unreadable) {
    int sb = check_proc_cmdline_softboot(root_prefix);
    if (sb == 1) {
        fprintf(stderr, "ERROR: refusing operation while running under softboot=1\n");
        return -1;
    }
    if (sb < 0 && fail_closed_on_unreadable) {
        fprintf(stderr, "ERROR: cannot read %s/proc/cmdline to verify softboot=1 guard (fail-closed)\n",
                (root_prefix && root_prefix[0]) ? root_prefix : "");
        return -1;
    }
    return 0;
}

static int read_small_text_file(const char *path, char *out, size_t cap) {
    int fd = open(path, O_RDONLY);
    if (fd < 0) return -1;
    ssize_t n = read(fd, out, cap - 1);
    close(fd);
    if (n <= 0) return -1;
    out[n] = '\0';
    return 0;
}

static int sanitize_device_id(const char *raw, char *out, size_t cap) {
    size_t j = 0;
    int all_zero = 1;
    for (size_t i = 0; raw[i] != '\0' && j + 1 < cap; i++) {
        unsigned char c = (unsigned char)raw[i];
        if (c == ':' || c == '\n' || c == '\r' || c == ' ' || c == '\t') continue;
        if (isalnum(c) || c == '-' || c == '_') {
            char lc = (char)tolower(c);
            if (lc != '0') all_zero = 0;
            out[j++] = lc;
        }
    }
    out[j] = '\0';
    return (j >= 4 && !all_zero) ? 0 : -1;
}

static void derive_device_id(const char *root_prefix, const char *ethaddr,
                             const char *uboot_sha256, char *out, size_t cap) {
    static const char *const candidates[] = {
        "/sys/class/net/wlan0/address",
        "/sys/class/net/eth0/address",
        "/etc/machine-id"
    };
    char path[512];
    char buf[128];

    for (size_t i = 0; i < sizeof(candidates) / sizeof(candidates[0]); i++) {
        if (join_root_path(root_prefix, candidates[i], path, sizeof(path)) == 0 &&
            read_small_text_file(path, buf, sizeof(buf)) == 0) {
            if (strcmp(candidates[i], "/etc/machine-id") == 0 && strlen(buf) > 16) {
                buf[16] = '\0';
            }
            if (sanitize_device_id(buf, out, cap) == 0) {
                return;
            }
        }
    }

    if (ethaddr && ethaddr[0] != '\0' && sanitize_device_id(ethaddr, out, cap) == 0) {
        return;
    }

    snprintf(out, cap, "tc002-%.12s", uboot_sha256);
}

static int resolve_mtd_arg(const char *mtd0_opt, const char *root_prefix,
                           char *out, size_t cap) {
    if (mtd0_opt && mtd0_opt[0] != '\0') {
        if (snprintf(out, cap, "%s", mtd0_opt) >= (int)cap) return -1;
        return 0;
    }
    return mtd_resolve_default_path(root_prefix, out, cap);
}

static void warn_redund_if_needed(const env_analysis_t *a) {
    if (a->redund.secondary_corrupt) {
        fprintf(stderr,
                "WARNING: secondary ENV copy is corrupt (active copy=%d, crc0_ok=%d, crc1_ok=%d)\n",
                a->redund.active_copy, a->redund.crc0_ok, a->redund.crc1_ok);
    }
}

static int cmd_status(const char *mtd0_opt, const char *root_prefix, int json_mode) {
    char mtd_path[512];
    if (resolve_mtd_arg(mtd0_opt, root_prefix, mtd_path, sizeof(mtd_path)) != 0) {
        fprintf(stderr, "ERROR: MTD path too long\n");
        return 1;
    }

    uint8_t *mtd0 = (uint8_t *)malloc(MTD0_SIZE);
    if (!mtd0) {
        fprintf(stderr, "ERROR: out of memory\n");
        return 1;
    }

    char err[256] = {0};
    if (mtd_read_device(mtd_path, mtd0, NULL, err, sizeof(err)) != 0) {
        fprintf(stderr, "ERROR: %s\n", err);
        free(mtd0);
        return 1;
    }

    env_analysis_t analysis;
    env_analyze_mtd0(mtd0, &analysis);
    warn_redund_if_needed(&analysis);

    char mtd0_sha[65], uboot_sha[65], stage1_sha[65];
    sha256_hex(mtd0, MTD0_SIZE, mtd0_sha);
    sha256_hex(mtd0, ENV0_OFFSET, uboot_sha);
    free(mtd0);

    stage1_sha[0] = '\0';
    char stage1_path[512];
    if (join_root_path(root_prefix, "/data/tc002/stage1", stage1_path, sizeof(stage1_path)) == 0) {
        if (sha256_file_hex(stage1_path, stage1_sha) != 0) {
            stage1_sha[0] = '\0';
        }
    }

    int sb = check_proc_cmdline_softboot(root_prefix);
    int softboot = (sb == 1) ? 1 : 0;

    struct utsname uts;
    const char *uname_v = "";
    if (uname(&uts) == 0) {
        uname_v = uts.version;
    }

    char device_id[64];
    derive_device_id(root_prefix, analysis.ethaddr, uboot_sha, device_id, sizeof(device_id));

    if (json_mode) {
        fputs("{\n", stdout);
        fputs("  \"state\": ", stdout); json_write_escaped(stdout, env_state_str(analysis.state)); fputs(",\n", stdout);
        fprintf(stdout, "  \"hook_version\": %d,\n", analysis.hook_version);
        fprintf(stdout, "  \"softboot\": %s,\n", softboot ? "true" : "false");
        fprintf(stdout, "  \"ram_unlocked\": %s,\n", analysis.ram_unlocked ? "true" : "false");
        fputs("  \"mtd0_sha256\": ", stdout); json_write_escaped(stdout, mtd0_sha); fputs(",\n", stdout);
        fputs("  \"uboot_sha256\": ", stdout); json_write_escaped(stdout, uboot_sha); fputs(",\n", stdout);
        fputs("  \"stage1_sha256\": ", stdout); json_write_escaped(stdout, stage1_sha); fputs(",\n", stdout);
        fputs("  \"uname_v\": ", stdout); json_write_escaped(stdout, uname_v); fputs(",\n", stdout);
        fputs("  \"device_id\": ", stdout); json_write_escaped(stdout, device_id); fputs("\n", stdout);
        fputs("}\n", stdout);
    } else {
        printf("state:         %s\n", env_state_str(analysis.state));
        printf("hook_version:  %d\n", analysis.hook_version);
        printf("softboot:      %s\n", softboot ? "true" : "false");
        printf("ram_unlocked:  %s\n", analysis.ram_unlocked ? "true" : "false");
        printf("mtd0_sha256:   %s\n", mtd0_sha);
        printf("uboot_sha256:  %s\n", uboot_sha);
        printf("stage1_sha256: %s\n", stage1_sha[0] ? stage1_sha : "(none)");
        printf("uname_v:       %s\n", uname_v);
        printf("device_id:     %s\n", device_id);
        if (analysis.reason[0]) {
            printf("detail:        %s\n", analysis.reason);
        }
    }
    return 0;
}

static int cmd_plan(const char *mtd0_opt, const char *root_prefix,
                    int json_mode, env_ram_mode_t ram_mode) {
    char mtd_path[512];
    if (resolve_mtd_arg(mtd0_opt, root_prefix, mtd_path, sizeof(mtd_path)) != 0) {
        fprintf(stderr, "ERROR: MTD path too long\n");
        return 1;
    }

    uint8_t *cur_mtd0 = (uint8_t *)malloc(MTD0_SIZE);
    if (!cur_mtd0) {
        fprintf(stderr, "ERROR: out of memory\n");
        return 1;
    }

    char err[256] = {0};
    if (mtd_read_device(mtd_path, cur_mtd0, NULL, err, sizeof(err)) != 0) {
        fprintf(stderr, "ERROR: %s\n", err);
        free(cur_mtd0);
        return 1;
    }

    env_analysis_t analysis;
    env_analyze_mtd0(cur_mtd0, &analysis);
    warn_redund_if_needed(&analysis);

    env_plan_t plan;
    if (env_build_patched_mtd0(cur_mtd0, ENV_OP_INSTALL, ram_mode, &plan, NULL,
                               err, sizeof(err)) != 0) {
        fprintf(stderr, "ERROR: %s\n", err);
        free(cur_mtd0);
        return 1;
    }
    free(cur_mtd0);

    if (json_mode) {
        fputs("{\n", stdout);
        fputs("  \"state\": ", stdout); json_write_escaped(stdout, env_state_str(plan.state)); fputs(",\n", stdout);
        fputs("  \"action\": ", stdout); json_write_escaped(stdout, plan.action); fputs(",\n", stdout);
        fprintf(stdout, "  \"ram_unlocked_current\": %s,\n", plan.ram_unlocked_current ? "true" : "false");
        fprintf(stdout, "  \"ram_unlocked_target\": %s,\n", plan.ram_unlocked_target ? "true" : "false");
        fputs("  \"bootargs_before\": ", stdout); json_write_escaped(stdout, plan.bootargs_before); fputs(",\n", stdout);
        fputs("  \"bootargs_after\": ", stdout); json_write_escaped(stdout, plan.bootargs_after); fputs(",\n", stdout);
        fputs("  \"current_mtd0_sha256\": ", stdout); json_write_escaped(stdout, plan.current_mtd0_sha256); fputs(",\n", stdout);
        fputs("  \"expected_mtd0_sha256\": ", stdout); json_write_escaped(stdout, plan.expected_mtd0_sha256); fputs(",\n", stdout);
        fprintf(stdout, "  \"uboot_tail_invariant\": %s\n", plan.uboot_tail_invariant ? "true" : "false");
        fputs("}\n", stdout);
    } else {
        printf("state:                %s\n", env_state_str(plan.state));
        printf("action:               %s\n", plan.action);
        printf("ram_unlocked_current: %s\n", plan.ram_unlocked_current ? "true" : "false");
        printf("ram_unlocked_target:  %s\n", plan.ram_unlocked_target ? "true" : "false");
        printf("bootargs_before:      %s\n", plan.bootargs_before);
        printf("bootargs_after:       %s\n", plan.bootargs_after);
        printf("current_mtd0_sha256:  %s\n", plan.current_mtd0_sha256);
        printf("expected_mtd0_sha256: %s\n", plan.expected_mtd0_sha256);
        printf("uboot_tail_invariant: %s\n", plan.uboot_tail_invariant ? "true" : "false");
    }
    return 0;
}

static int cmd_patch_mtd0(const char *mtd0_opt, const char *root_prefix,
                          env_op_t op, env_ram_mode_t ram_mode, int accepted_erase) {
    if (!accepted_erase) {
        fprintf(stderr, "ERROR: --i-accept-uboot-erase-window is required to modify mtd0 block 4\n");
        return 1;
    }
    if (refuse_if_softboot(root_prefix, 1) != 0) {
        return 1;
    }

    char mtd_path[512];
    if (resolve_mtd_arg(mtd0_opt, root_prefix, mtd_path, sizeof(mtd_path)) != 0) {
        fprintf(stderr, "ERROR: MTD path too long\n");
        return 1;
    }

    uint8_t *cur_mtd0 = (uint8_t *)malloc(MTD0_SIZE);
    uint8_t *new_mtd0 = (uint8_t *)malloc(MTD0_SIZE);
    if (!cur_mtd0 || !new_mtd0) {
        fprintf(stderr, "ERROR: out of memory\n");
        free(cur_mtd0);
        free(new_mtd0);
        return 1;
    }

    char err[256] = {0};
    if (mtd_read_device(mtd_path, cur_mtd0, NULL, err, sizeof(err)) != 0) {
        fprintf(stderr, "ERROR: %s\n", err);
        free(cur_mtd0);
        free(new_mtd0);
        return 1;
    }

    env_plan_t plan;
    if (env_build_patched_mtd0(cur_mtd0, op, ram_mode, &plan, new_mtd0,
                               err, sizeof(err)) != 0) {
        fprintf(stderr, "ERROR: %s\n", err);
        free(cur_mtd0);
        free(new_mtd0);
        return 1;
    }

    if (plan.is_noop) {
        printf("NOOP: already in target state (%s), mtd0_sha256=%s\n",
               env_state_str(plan.state), plan.current_mtd0_sha256);
        free(cur_mtd0);
        free(new_mtd0);
        return 0;
    }

    int rc = mtd_write_block4(mtd_path, cur_mtd0, new_mtd0, 1 /* allow_rollback */,
                              NULL, NULL, err, sizeof(err));
    free(cur_mtd0);
    free(new_mtd0);

    if (rc != MTD_OK) {
        fprintf(stderr, "ERROR: %s\n", err);
        return rc;
    }

    printf("WRITE_AND_VERIFY_PASS: action=%s mtd0_sha256=%s\n",
           plan.action, plan.expected_mtd0_sha256);
    return 0;
}

static int ensure_dir(const char *path, mode_t mode) {
    if (mkdir(path, mode) == 0) return 0;
    if (errno == EEXIST) {
        struct stat st;
        if (stat(path, &st) == 0 && S_ISDIR(st.st_mode)) return 0;
    }
    return -1;
}

static int fsync_dir(const char *dir_path) {
    int dfd = open(dir_path, O_RDONLY | O_DIRECTORY);
    if (dfd < 0) return -1;
    int rc = fsync(dfd);
    close(dfd);
    return rc;
}

static int copy_file_and_fsync(const char *src_path, const char *dst_path) {
    int sfd = open(src_path, O_RDONLY);
    if (sfd < 0) {
        fprintf(stderr, "ERROR: open(%s) failed: %s\n", src_path, strerror(errno));
        return -1;
    }
    struct stat st;
    if (fstat(sfd, &st) < 0 || !S_ISREG(st.st_mode) || st.st_size <= 0) {
        fprintf(stderr, "ERROR: %s must be a non-empty regular file\n", src_path);
        close(sfd);
        return -1;
    }

    int dfd = open(dst_path, O_WRONLY | O_CREAT | O_TRUNC, 0755);
    if (dfd < 0) {
        fprintf(stderr, "ERROR: open(%s) failed: %s\n", dst_path, strerror(errno));
        close(sfd);
        return -1;
    }

    uint8_t buf[8192];
    for (;;) {
        ssize_t r = read(sfd, buf, sizeof(buf));
        if (r < 0) {
            if (errno == EINTR) continue;
            fprintf(stderr, "ERROR: read(%s) failed: %s\n", src_path, strerror(errno));
            close(sfd);
            close(dfd);
            return -1;
        }
        if (r == 0) break;

        size_t off = 0;
        while (off < (size_t)r) {
            ssize_t w = write(dfd, buf + off, (size_t)r - off);
            if (w < 0) {
                if (errno == EINTR) continue;
                fprintf(stderr, "ERROR: write(%s) failed: %s\n", dst_path, strerror(errno));
                close(sfd);
                close(dfd);
                return -1;
            }
            off += (size_t)w;
        }
    }

    close(sfd);
    if (fsync(dfd) < 0) {
        fprintf(stderr, "ERROR: fsync(%s) failed: %s\n", dst_path, strerror(errno));
        close(dfd);
        return -1;
    }
    if (close(dfd) < 0) {
        fprintf(stderr, "ERROR: close(%s) failed: %s\n", dst_path, strerror(errno));
        return -1;
    }
    return 0;
}

static int run_stage1_probe(const char *binary_path) {
    pid_t pid = fork();
    if (pid < 0) {
        fprintf(stderr, "ERROR: fork() failed for --probe: %s\n", strerror(errno));
        return -1;
    }
    if (pid == 0) {
        char *const args[] = { (char *)binary_path, "--probe", NULL };
        execv(binary_path, args);
        _exit(127);
    }

    int status = 0;
    while (waitpid(pid, &status, 0) < 0) {
        if (errno == EINTR) continue;
        fprintf(stderr, "ERROR: waitpid() failed for --probe: %s\n", strerror(errno));
        return -1;
    }
    if (WIFEXITED(status) && WEXITSTATUS(status) == 0) {
        return 0;
    }
    if (WIFEXITED(status)) {
        fprintf(stderr, "ERROR: %s --probe exited with status %d\n",
                binary_path, WEXITSTATUS(status));
    } else if (WIFSIGNALED(status)) {
        fprintf(stderr, "ERROR: %s --probe killed by signal %d\n",
                binary_path, WTERMSIG(status));
    } else {
        fprintf(stderr, "ERROR: %s --probe failed abnormally\n", binary_path);
    }
    return -1;
}

static int cmd_upgrade_stage1(const char *root_prefix, const char *src_path, const char *sha_opt) {
    if (!src_path || !sha_opt) {
        fprintf(stderr, "ERROR: upgrade-stage1 requires --src <path> and --sha256 <hex>\n");
        return 1;
    }
    char want_sha[65];
    if (!is_valid_sha256_hex(sha_opt, want_sha)) {
        fprintf(stderr, "ERROR: invalid --sha256 value\n");
        return 1;
    }
    if (refuse_if_softboot(root_prefix, 0) != 0) {
        return 1;
    }

    char data_dir[512], tc002_dir[512], new_path[512], dst_path[512];
    if (join_root_path(root_prefix, "/data", data_dir, sizeof(data_dir)) != 0 ||
        join_root_path(root_prefix, "/data/tc002", tc002_dir, sizeof(tc002_dir)) != 0 ||
        join_root_path(root_prefix, "/data/tc002/stage1.new", new_path, sizeof(new_path)) != 0 ||
        join_root_path(root_prefix, "/data/tc002/stage1", dst_path, sizeof(dst_path)) != 0) {
        fprintf(stderr, "ERROR: stage1 path too long\n");
        return 1;
    }

    if (ensure_dir(data_dir, 0755) != 0 || ensure_dir(tc002_dir, 0755) != 0) {
        fprintf(stderr, "ERROR: failed to create %s: %s\n", tc002_dir, strerror(errno));
        return 1;
    }

    if (copy_file_and_fsync(src_path, new_path) != 0) {
        unlink(new_path);
        return 1;
    }

    char got_sha[65];
    if (sha256_file_hex(new_path, got_sha) != 0) {
        fprintf(stderr, "ERROR: failed to hash %s: %s\n", new_path, strerror(errno));
        unlink(new_path);
        return 1;
    }
    if (strcmp(got_sha, want_sha) != 0) {
        fprintf(stderr, "ERROR: stage1.new SHA-256 mismatch!\n  actual:   %s\n  expected: %s\n",
                got_sha, want_sha);
        unlink(new_path);
        return 1;
    }

    if (chmod(new_path, 0755) != 0) {
        fprintf(stderr, "ERROR: chmod(%s, 0755) failed: %s\n", new_path, strerror(errno));
        unlink(new_path);
        return 1;
    }

    /* H2: Execute stage1.new --probe BEFORE rename() over /data/tc002/stage1 */
    if (run_stage1_probe(new_path) != 0) {
        unlink(new_path);
        return 1;
    }

    if (rename(new_path, dst_path) != 0) {
        fprintf(stderr, "ERROR: rename(%s -> %s) failed: %s\n", new_path, dst_path, strerror(errno));
        unlink(new_path);
        return 1;
    }

    if (fsync_dir(tc002_dir) != 0) {
        fprintf(stderr, "WARNING: fsync(%s) failed: %s\n", tc002_dir, strerror(errno));
    }

    printf("UPGRADE_STAGE1_PASS: path=%s sha256=%s\n", dst_path, got_sha);
    return 0;
}

/* Empties the directory open on dir_fd (and closes it). Entries are removed
 * relative to their parent fd and subdirectories are opened with O_NOFOLLOW,
 * so a symlink is unlinked and never followed out of /data/tc002. */
#define REMOVE_TREE_MAX_DEPTH 16
static int remove_tree_at(int dir_fd, int depth) {
    DIR *d = fdopendir(dir_fd);
    if (!d) {
        close(dir_fd);
        return -1;
    }
    int rc = 0;
    struct dirent *ent;
    while ((ent = readdir(d)) != NULL) {
        const char *name = ent->d_name;
        if (strcmp(name, ".") == 0 || strcmp(name, "..") == 0) continue;
        struct stat st;
        if (fstatat(dir_fd, name, &st, AT_SYMLINK_NOFOLLOW) != 0) {
            if (errno != ENOENT) rc = -1;
            continue;
        }
        if (S_ISDIR(st.st_mode)) {
            if (depth + 1 >= REMOVE_TREE_MAX_DEPTH) {
                errno = ELOOP;
                rc = -1;
                continue;
            }
            int child = openat(dir_fd, name, O_RDONLY | O_DIRECTORY | O_NOFOLLOW);
            if (child < 0 || remove_tree_at(child, depth + 1) != 0 ||
                (unlinkat(dir_fd, name, AT_REMOVEDIR) != 0 && errno != ENOENT)) {
                rc = -1;
            }
        } else if (unlinkat(dir_fd, name, 0) != 0 && errno != ENOENT) {
            rc = -1;
        }
    }
    int saved = errno;
    closedir(d);
    errno = saved;
    return rc;
}

static int remove_tc002_dir(const char *root_prefix) {
    char data_dir[512], tc002_dir[512];
    if (join_root_path(root_prefix, "/data", data_dir, sizeof(data_dir)) != 0 ||
        join_root_path(root_prefix, "/data/tc002", tc002_dir, sizeof(tc002_dir)) != 0) {
        return -1;
    }

    struct stat st;
    if (lstat(tc002_dir, &st) != 0) {
        return (errno == ENOENT) ? 0 : -1;
    }
    if (!S_ISDIR(st.st_mode)) {
        /* A symlink or file in place of the directory is removed itself, never followed. */
        if (unlink(tc002_dir) != 0 && errno != ENOENT) return -1;
        (void)fsync_dir(data_dir);
        return 0;
    }
    int fd = open(tc002_dir, O_RDONLY | O_DIRECTORY | O_NOFOLLOW);
    if (fd < 0) {
        return (errno == ENOENT) ? 0 : -1;
    }
    int rc = remove_tree_at(fd, 0);
    if (rc != 0) {
        return -1;
    }
    if (rmdir(tc002_dir) != 0 && errno != ENOENT) {
        return -1;
    }
    (void)fsync_dir(data_dir);
    return 0;
}

static int cmd_restore_block4(const char *mtd0_opt, const char *root_prefix,
                              const char *backup_path, int accepted_erase,
                              int is_uninstall) {
    if (!backup_path) {
        fprintf(stderr, "ERROR: %s requires --backup <path>\n",
                is_uninstall ? "uninstall" : "restore-block4");
        return 1;
    }
    if (!accepted_erase) {
        fprintf(stderr, "ERROR: --i-accept-uboot-erase-window is required to restore mtd0 block 4\n");
        return 1;
    }
    if (refuse_if_softboot(root_prefix, 1) != 0) {
        return 1;
    }

    char mtd_path[512];
    if (resolve_mtd_arg(mtd0_opt, root_prefix, mtd_path, sizeof(mtd_path)) != 0) {
        fprintf(stderr, "ERROR: MTD path too long\n");
        return 1;
    }

    uint8_t *live_mtd0 = (uint8_t *)malloc(MTD0_SIZE);
    uint8_t *bak_mtd0 = (uint8_t *)malloc(MTD0_SIZE);
    if (!live_mtd0 || !bak_mtd0) {
        fprintf(stderr, "ERROR: out of memory\n");
        free(live_mtd0);
        free(bak_mtd0);
        return 1;
    }

    char err[256] = {0};
    if (mtd_read_device(mtd_path, live_mtd0, NULL, err, sizeof(err)) != 0) {
        fprintf(stderr, "ERROR: %s\n", err);
        free(live_mtd0);
        free(bak_mtd0);
        return 1;
    }
    if (mtd_read_file_exact(backup_path, bak_mtd0, MTD0_SIZE, err, sizeof(err)) != 0) {
        fprintf(stderr, "ERROR: %s\n", err);
        free(live_mtd0);
        free(bak_mtd0);
        return 1;
    }

    /* H1 guard 1: blocks 0..3 [0x00000..0x3FFFF] MUST match backup byte-for-byte */
    if (memcmp(live_mtd0, bak_mtd0, BLOCK4_OFFSET) != 0) {
        fprintf(stderr, "ERROR: live mtd0[0x00000..0x3FFFF] differs from backup %s; refusing restore\n",
                backup_path);
        free(live_mtd0);
        free(bak_mtd0);
        return 1;
    }

    /* H1 guard 2: backup block 4 MUST have valid ENV CRC32, mtdparts=, and non-empty U-Boot tail */
    if (env_validate_backup_for_restore(bak_mtd0, err, sizeof(err)) != 0) {
        fprintf(stderr, "ERROR: invalid backup block 4: %s\n", err);
        free(live_mtd0);
        free(bak_mtd0);
        return 1;
    }

    char bak_sha[65];
    sha256_hex(bak_mtd0, MTD0_SIZE, bak_sha);

    if (memcmp(live_mtd0, bak_mtd0, MTD0_SIZE) != 0) {
        int rc = mtd_write_block4(mtd_path, live_mtd0, bak_mtd0, 0 /* allow_rollback=0 */,
                                  NULL, NULL, err, sizeof(err));
        if (rc != MTD_OK) {
            fprintf(stderr, "ERROR: %s\n", err);
            free(live_mtd0);
            free(bak_mtd0);
            return rc;
        }
    }

    free(live_mtd0);
    free(bak_mtd0);

    if (is_uninstall) {
        if (remove_tc002_dir(root_prefix) != 0) {
            fprintf(stderr, "WARNING: mtd0 restored cleanly (sha256=%s) but failed to remove /data/tc002: %s\n",
                    bak_sha, strerror(errno));
            return 1;
        }
        printf("UNINSTALL_PASS: mtd0_sha256=%s\n", bak_sha);
    } else {
        printf("RESTORE_BLOCK4_PASS: mtd0_sha256=%s\n", bak_sha);
    }
    return 0;
}

static int parse_nonneg_ll(const char *s, long long *out) {
    if (!s || !*s || s[0] == '-') return -1;
    errno = 0;
    char *end = NULL;
    long long v = strtoll(s, &end, 10);
    if (errno != 0 || !end || *end != '\0' || v < 0) return -1;
    *out = v;
    return 0;
}

/* Replace the res partition with a verified SquashFS image. Stock boot only. */
static int cmd_write_res(const char *mtd_opt, const char *root_prefix, const char *src_path, const char *sha_opt) {
    if (!src_path || !sha_opt) {
        fprintf(stderr, "ERROR: write-res requires --src <path> and --sha256 <hex>\n");
        return 1;
    }
    char want_sha[65];
    if (!is_valid_sha256_hex(sha_opt, want_sha)) {
        fprintf(stderr, "ERROR: invalid --sha256 value\n");
        return 1;
    }
    if (refuse_if_softboot(root_prefix, 1) != 0) {
        return 1;
    }
    char mtd_path[512];
    if (mtd_opt && mtd_opt[0]) {
        if (snprintf(mtd_path, sizeof(mtd_path), "%s", mtd_opt) >= (int)sizeof(mtd_path)) return 1;
    } else if (mtd_resolve_res_path(root_prefix, mtd_path, sizeof(mtd_path)) != 0) {
        fprintf(stderr, "ERROR: MTD path too long\n");
        return 1;
    }
    /* The image is grown in place to the partition size with 0xFF (erased NOR) and
       mapped, so no 8 MiB heap copy is needed on the clock. */
    int fd = open(src_path, O_RDWR);
    struct stat st;
    if (fd < 0 || fstat(fd, &st) != 0 || !S_ISREG(st.st_mode) || st.st_size <= 0 ||
        (uint64_t)st.st_size > (uint64_t)RES_SIZE) {
        fprintf(stderr, "ERROR: %s must be a regular file of at most %u bytes\n", src_path, RES_SIZE);
        if (fd >= 0) close(fd);
        return 1;
    }
    size_t img_len = (size_t)st.st_size;
    uint8_t *img = mmap(NULL, RES_SIZE, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0);
    if (img_len < RES_SIZE) {
        if (img != MAP_FAILED) munmap(img, RES_SIZE);
        img = MAP_FAILED;
    }
    char got_sha[65];
    if (img == MAP_FAILED) {
        /* Hash the original bytes, then pad the file and map it. */
        if (sha256_file_hex(src_path, got_sha) != 0) {
            fprintf(stderr, "ERROR: failed to hash %s\n", src_path);
            close(fd);
            return 1;
        }
        if (strcmp(got_sha, want_sha) != 0) goto sha_mismatch;
        static uint8_t ff[4096];
        memset(ff, 0xFF, sizeof(ff));
        for (size_t at = img_len; at < RES_SIZE; ) {
            size_t n = RES_SIZE - at < sizeof(ff) ? RES_SIZE - at : sizeof(ff);
            if (pwrite(fd, ff, n, (off_t)at) != (ssize_t)n) {
                fprintf(stderr, "ERROR: pad %s: %s\n", src_path, strerror(errno));
                close(fd);
                return 1;
            }
            at += n;
        }
        img = mmap(NULL, RES_SIZE, PROT_READ, MAP_SHARED, fd, 0);
        if (img == MAP_FAILED) {
            fprintf(stderr, "ERROR: mmap %s: %s\n", src_path, strerror(errno));
            close(fd);
            return 1;
        }
    } else {
        sha256_hex(img, img_len, got_sha);
        if (strcmp(got_sha, want_sha) != 0) {
            munmap(img, RES_SIZE);
            goto sha_mismatch;
        }
    }
    close(fd);
    /* SquashFS 4 little-endian magic "hsqs". */
    if (memcmp(img, "hsqs", 4) != 0) {
        fprintf(stderr, "ERROR: image is not a SquashFS filesystem\n");
        munmap(img, RES_SIZE);
        return 1;
    }
    char err[512] = {0};
    int rc = mtd_write_res(mtd_path, img, err, sizeof(err));
    munmap(img, RES_SIZE);
    if (rc != MTD_OK) {
        fprintf(stderr, "ERROR: %s\n", err);
        return rc == MTD_ERR_FLASH_CORRUPT ? 2 : 1;
    }
    /* Final check: the whole partition, read back from flash. */
    char res_sha[65];
    if (mtd_res_sha256_hex(mtd_path, res_sha) != 0) {
        fprintf(stderr, "ERROR: readback hash of %s failed\n", mtd_path);
        return 2;
    }
    printf("RES_WRITE_OK image_sha256=%s res_sha256=%s\n", got_sha, res_sha);
    return 0;

sha_mismatch:
    if (fd >= 0) close(fd);
    fprintf(stderr, "ERROR: image SHA-256 mismatch\n  actual:   %s\n  expected: %s\n", got_sha, want_sha);
    return 1;
}

static int cmd_read_chunk(const char *src_path, const char *offset_opt,
                          const char *len_opt, const char *out_path) {
    if (!src_path || !out_path || !len_opt) {
        fprintf(stderr, "ERROR: read-chunk requires --src, --len, and --out\n");
        return 1;
    }
    if (strncmp(out_path, "/tmp/", 5) != 0 || strstr(out_path, "..") != NULL) {
        fprintf(stderr, "ERROR: read-chunk --out must reside under /tmp/: %s\n", out_path);
        return 1;
    }

    long long offset = 0;
    if (offset_opt && parse_nonneg_ll(offset_opt, &offset) != 0) {
        fprintf(stderr, "ERROR: invalid --offset: %s\n", offset_opt);
        return 1;
    }

    long long req_len = 0;
    if (parse_nonneg_ll(len_opt, &req_len) != 0 || req_len <= 0 || req_len > 4LL * 1024 * 1024) {
        fprintf(stderr, "ERROR: invalid --len (must be 1..4194304): %s\n", len_opt);
        return 1;
    }

    int in_fd = open(src_path, O_RDONLY);
    if (in_fd < 0) {
        fprintf(stderr, "ERROR: open %s failed: %s\n", src_path, strerror(errno));
        return 1;
    }
    if (offset > 0 && lseek(in_fd, (off_t)offset, SEEK_SET) == (off_t)-1) {
        fprintf(stderr, "ERROR: lseek %s to %lld failed: %s\n", src_path, offset, strerror(errno));
        close(in_fd);
        return 1;
    }

    int out_fd = open(out_path, O_WRONLY | O_CREAT | O_TRUNC, 0600);
    if (out_fd < 0) {
        fprintf(stderr, "ERROR: open %s failed: %s\n", out_path, strerror(errno));
        close(in_fd);
        return 1;
    }

    uint8_t buf[65536];
    size_t remaining = (size_t)req_len;
    while (remaining > 0) {
        size_t chunk = remaining < sizeof(buf) ? remaining : sizeof(buf);
        ssize_t n = read(in_fd, buf, chunk);
        if (n < 0) {
            if (errno == EINTR) continue;
            fprintf(stderr, "ERROR: read %s failed: %s\n", src_path, strerror(errno));
            close(out_fd);
            close(in_fd);
            return 1;
        }
        if (n == 0) {
            break; /* EOF */
        }
        size_t off = 0;
        while (off < (size_t)n) {
            ssize_t w = write(out_fd, buf + off, (size_t)n - off);
            if (w < 0) {
                if (errno == EINTR) continue;
                fprintf(stderr, "ERROR: write %s failed: %s\n", out_path, strerror(errno));
                close(out_fd);
                close(in_fd);
                return 1;
            }
            off += (size_t)w;
        }
        remaining -= (size_t)n;
    }

    if (close(out_fd) != 0) {
        fprintf(stderr, "ERROR: close %s failed: %s\n", out_path, strerror(errno));
        close(in_fd);
        return 1;
    }
    close(in_fd);
    return 0;
}

static void usage(const char *prog) {
    fprintf(stderr,
        "Usage:\n"
        "  %s status [--json]\n"
        "  %s plan [--json] [--unlock-ram | --keep-ram]\n"
        "  %s install [--unlock-ram] --i-accept-uboot-erase-window\n"
        "  %s upgrade-stage1 --src <path> --sha256 <hex>\n"
        "  %s write-res --src <path> --sha256 <hex>   (res, mtd3; --mtd0 overrides the target)\n"
        "  %s ram-unlock (--enable | --disable) --i-accept-uboot-erase-window\n"
        "  %s uninstall --backup <path> --i-accept-uboot-erase-window\n"
        "  %s restore-block4 --backup <path> --i-accept-uboot-erase-window\n"
        "  %s ramlog-dump\n"
        "  %s read-chunk --src <path> [--offset <bytes>] --len <bytes> --out </tmp/...>\n"
        "\nGlobal/test options (before or after subcommand):\n"
        "  --mtd0 <path>    Override MTD0 device/file (default: /dev/mtd/mtd0, fallback /dev/mtd0)\n"
        "  --root <prefix>  Prefix for /proc/cmdline, /data/tc002, /dev/mem, /dev/mtd*\n",
        prog, prog, prog, prog, prog, prog, prog, prog, prog, prog);
}

int main(int argc, char **argv) {
    const char *subcmd = NULL;
    const char *mtd0_opt = NULL;
    const char *root_prefix = NULL;
    const char *src_opt = NULL;
    const char *sha_opt = NULL;
    const char *backup_opt = NULL;
    const char *offset_opt = NULL;
    const char *len_opt = NULL;
    const char *out_opt = NULL;

    int json_mode = 0;
    int unlock_ram = 0;
    int keep_ram = 0;
    int enable_ram = 0;
    int disable_ram = 0;
    int accepted_erase = 0;

    for (int i = 1; i < argc; i++) {
        const char *arg = argv[i];
        if (strcmp(arg, "--mtd0") == 0) {
            if (i + 1 >= argc) { fprintf(stderr, "ERROR: --mtd0 requires a value\n"); return 1; }
            mtd0_opt = argv[++i];
        } else if (strcmp(arg, "--root") == 0) {
            if (i + 1 >= argc) { fprintf(stderr, "ERROR: --root requires a value\n"); return 1; }
            root_prefix = argv[++i];
        } else if (strcmp(arg, "--json") == 0) {
            json_mode = 1;
        } else if (strcmp(arg, "--unlock-ram") == 0) {
            unlock_ram = 1;
        } else if (strcmp(arg, "--keep-ram") == 0) {
            keep_ram = 1;
        } else if (strcmp(arg, "--enable") == 0) {
            enable_ram = 1;
        } else if (strcmp(arg, "--disable") == 0) {
            disable_ram = 1;
        } else if (strcmp(arg, "--i-accept-uboot-erase-window") == 0) {
            accepted_erase = 1;
        } else if (strcmp(arg, "--src") == 0) {
            if (i + 1 >= argc) { fprintf(stderr, "ERROR: --src requires a value\n"); return 1; }
            src_opt = argv[++i];
        } else if (strcmp(arg, "--sha256") == 0) {
            if (i + 1 >= argc) { fprintf(stderr, "ERROR: --sha256 requires a value\n"); return 1; }
            sha_opt = argv[++i];
        } else if (strcmp(arg, "--backup") == 0) {
            if (i + 1 >= argc) { fprintf(stderr, "ERROR: --backup requires a value\n"); return 1; }
            backup_opt = argv[++i];
        } else if (strcmp(arg, "--offset") == 0) {
            if (i + 1 >= argc) { fprintf(stderr, "ERROR: --offset requires a value\n"); return 1; }
            offset_opt = argv[++i];
        } else if (strcmp(arg, "--len") == 0) {
            if (i + 1 >= argc) { fprintf(stderr, "ERROR: --len requires a value\n"); return 1; }
            len_opt = argv[++i];
        } else if (strcmp(arg, "--out") == 0) {
            if (i + 1 >= argc) { fprintf(stderr, "ERROR: --out requires a value\n"); return 1; }
            out_opt = argv[++i];
        } else if (strcmp(arg, "-h") == 0 || strcmp(arg, "--help") == 0) {
            usage(argv[0]);
            return 0;
        } else if (arg[0] == '-') {
            fprintf(stderr, "ERROR: unknown option: %s\n", arg);
            return 1;
        } else if (!subcmd) {
            subcmd = arg;
        } else {
            fprintf(stderr, "ERROR: unexpected positional argument: %s\n", arg);
            return 1;
        }
    }

    if (!subcmd) {
        usage(argv[0]);
        return 1;
    }

    if (strcmp(subcmd, "status") == 0) {
        if (unlock_ram || keep_ram || enable_ram || disable_ram || accepted_erase ||
            src_opt || sha_opt || backup_opt || offset_opt || len_opt || out_opt) {
            fprintf(stderr, "ERROR: invalid flag for status\n");
            return 1;
        }
        return cmd_status(mtd0_opt, root_prefix, json_mode);
    }

    if (strcmp(subcmd, "plan") == 0) {
        if (enable_ram || disable_ram || accepted_erase || src_opt || sha_opt || backup_opt ||
            offset_opt || len_opt || out_opt || (unlock_ram && keep_ram)) {
            fprintf(stderr, "ERROR: invalid flag combination for plan\n");
            return 1;
        }
        env_ram_mode_t mode = unlock_ram ? ENV_RAM_UNLOCK : ENV_RAM_KEEP;
        return cmd_plan(mtd0_opt, root_prefix, json_mode, mode);
    }

    if (strcmp(subcmd, "install") == 0) {
        if (json_mode || keep_ram || enable_ram || disable_ram || src_opt || sha_opt ||
            backup_opt || offset_opt || len_opt || out_opt) {
            fprintf(stderr, "ERROR: invalid flag for install\n");
            return 1;
        }
        env_ram_mode_t mode = unlock_ram ? ENV_RAM_UNLOCK : ENV_RAM_KEEP;
        return cmd_patch_mtd0(mtd0_opt, root_prefix, ENV_OP_INSTALL, mode, accepted_erase);
    }

    if (strcmp(subcmd, "upgrade-stage1") == 0) {
        if (json_mode || unlock_ram || keep_ram || enable_ram || disable_ram ||
            accepted_erase || backup_opt || offset_opt || len_opt || out_opt) {
            fprintf(stderr, "ERROR: invalid flag for upgrade-stage1\n");
            return 1;
        }
        return cmd_upgrade_stage1(root_prefix, src_opt, sha_opt);
    }

    if (strcmp(subcmd, "write-res") == 0) {
        if (json_mode || unlock_ram || keep_ram || enable_ram || disable_ram ||
            accepted_erase || backup_opt || offset_opt || len_opt || out_opt) {
            fprintf(stderr, "ERROR: invalid flag for write-res\n");
            return 1;
        }
        return cmd_write_res(mtd0_opt, root_prefix, src_opt, sha_opt);
    }

    if (strcmp(subcmd, "ram-unlock") == 0) {
        if (json_mode || unlock_ram || keep_ram || src_opt || sha_opt || backup_opt ||
            offset_opt || len_opt || out_opt || (enable_ram == disable_ram)) {
            fprintf(stderr, "ERROR: ram-unlock requires exactly one of --enable or --disable\n");
            return 1;
        }
        env_ram_mode_t mode = enable_ram ? ENV_RAM_UNLOCK : ENV_RAM_LOCK;
        return cmd_patch_mtd0(mtd0_opt, root_prefix, ENV_OP_RAM_UNLOCK, mode, accepted_erase);
    }

    if (strcmp(subcmd, "uninstall") == 0) {
        if (json_mode || unlock_ram || keep_ram || enable_ram || disable_ram || src_opt ||
            sha_opt || offset_opt || len_opt || out_opt) {
            fprintf(stderr, "ERROR: invalid flag for uninstall\n");
            return 1;
        }
        return cmd_restore_block4(mtd0_opt, root_prefix, backup_opt, accepted_erase, 1);
    }

    if (strcmp(subcmd, "restore-block4") == 0) {
        if (json_mode || unlock_ram || keep_ram || enable_ram || disable_ram || src_opt ||
            sha_opt || offset_opt || len_opt || out_opt) {
            fprintf(stderr, "ERROR: invalid flag for restore-block4\n");
            return 1;
        }
        return cmd_restore_block4(mtd0_opt, root_prefix, backup_opt, accepted_erase, 0);
    }

    if (strcmp(subcmd, "ramlog-dump") == 0) {
        if (json_mode || unlock_ram || keep_ram || enable_ram || disable_ram ||
            accepted_erase || src_opt || sha_opt || backup_opt || mtd0_opt ||
            offset_opt || len_opt || out_opt) {
            fprintf(stderr, "ERROR: invalid flag for ramlog-dump\n");
            return 1;
        }
        return ramlog_dump(root_prefix);
    }

    if (strcmp(subcmd, "read-chunk") == 0) {
        if (json_mode || unlock_ram || keep_ram || enable_ram || disable_ram ||
            accepted_erase || sha_opt || backup_opt || mtd0_opt || root_prefix) {
            fprintf(stderr, "ERROR: invalid flag for read-chunk\n");
            return 1;
        }
        return cmd_read_chunk(src_opt, offset_opt, len_opt, out_opt);
    }

    fprintf(stderr, "ERROR: unknown subcommand: %s\n", subcmd);
    usage(argv[0]);
    return 1;
}
