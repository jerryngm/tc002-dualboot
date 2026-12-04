#define _GNU_SOURCE
#include "switcher.h"
#include "state.h"
#include "stick.h"
#include <errno.h>
#include <fcntl.h>
#include <poll.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <time.h>
#include <unistd.h>
#include <sys/wait.h>
#ifdef __linux__
#include <dirent.h>
#include <sys/socket.h>
#include <sys/syscall.h>
#endif

#ifdef __linux__
#ifndef MFD_CLOEXEC
#define MFD_CLOEXEC 1U
#endif
static void child_exec(int ready) {
    if (setsid() < 0 || chdir("/") || dup2(ready, 3) < 0)
        _exit(1);
    DIR *fds = opendir("/proc/self/fd");
    if (!fds)
        _exit(1);
    struct dirent *entry;
    while ((entry = readdir(fds))) {
        char *end;
        long fd = strtol(entry->d_name, &end, 10);
        if (!*end && fd > 3 && fd != dirfd(fds))
            close((int)fd);
    }
    closedir(fds);
    /* An already-disconnected socket provides EOF for stdin and keeps
     * stdio descriptors reserved even before stock init creates /dev/null. */
    int peers[2];
    if (socketpair(AF_UNIX, SOCK_STREAM, 0, peers))
        _exit(1);
    close(peers[1]);
    for (int i = 0; i < 3; i++)
        if (dup2(peers[0], i) < 0)
            _exit(1);
    if (peers[0] > 3)
        close(peers[0]);
    int src = open("/proc/self/exe", O_RDONLY | O_CLOEXEC);
    int ram = (int)syscall(SYS_memfd_create, "tc002-switcher", MFD_CLOEXEC);
    if (src < 0 || ram < 0)
        _exit(1);
    char buf[4096], exe[64];
    for (;;) {
        ssize_t n = read(src, buf, sizeof buf);
        if (n < 0) {
            if (errno == EINTR)
                continue;
            _exit(1);
        }
        if (n == 0)
            break;
        ssize_t off = 0;
        while (off < n) {
            ssize_t w = write(ram, buf + off, (size_t)(n - off));
            if (w < 0) {
                if (errno == EINTR)
                    continue;
                _exit(1);
            }
            if (w == 0)
                _exit(1);
            off += w;
        }
    }
    close(src);
    snprintf(exe, sizeof exe, "/proc/self/fd/%d", ram);
    execl(exe, "tc002-stage1", "--stock-web", (char *)NULL);
    _exit(1);
}

static long long handoff_ms(void) {
    struct timespec ts;
    if (clock_gettime(CLOCK_MONOTONIC, &ts))
        return -1;
    return (long long)ts.tv_sec * 1000 + ts.tv_nsec / 1000000;
}
#endif

int switcher_launch(void) {
#ifdef TC002_STAGE1_TEST
    const stage1_sys_hooks_t *hooks = stage1_get_sys_hooks();
    if (hooks && hooks->launch_switcher_fn)
        return hooks->launch_switcher_fn();
#endif
#ifdef __linux__
    int p[2];
    if (pipe(p))
        return -1;
    pid_t child = fork();
    if (!child) {
        close(p[0]);
        child_exec(p[1]);
    }
    close(p[1]);
    if (child < 0) {
        close(p[0]);
        return -1;
    }
    struct pollfd ready = {.fd = p[0], .events = POLLIN};
    char result = 0;
    long long start = handoff_ms();
    long long deadline = start >= 0 ? start + 1500 : -1;
    int rc = 0;
    for (;;) {
        int wait_ms = 1500;
        if (deadline >= 0) {
            long long now = handoff_ms();
            long long rem = deadline - now;
            if (rem <= 0) {
                rc = 0;
                break;
            }
            wait_ms = (int)rem;
        }
        rc = poll(&ready, 1, wait_ms);
        if (rc < 0 && errno == EINTR)
            continue;
        break;
    }
    ssize_t rn = -1;
    if (rc > 0) {
        do {
            rn = read(p[0], &result, 1);
        } while (rn < 0 && errno == EINTR);
    }
    int ok = rc > 0 && rn == 1 && result == 'R';
    close(p[0]);
    if (!ok) {
        kill(child, SIGKILL);
        for (int i = 0; i < 50; i++) {
            pid_t wp;
            do {
                wp = waitpid(child, NULL, WNOHANG);
            } while (wp < 0 && errno == EINTR);
            if (wp == child || (wp < 0 && errno == ECHILD))
                break;
            usleep(5000);
        }
    }
    return ok ? 0 : -1;
#else
    return -1;
#endif
}
