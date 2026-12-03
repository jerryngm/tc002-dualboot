#ifndef TC002_STAGE1_STATE_H
#define TC002_STAGE1_STATE_H

#include <stddef.h>

typedef struct {
    int attempts;
    char last[32];
} stage1_state_t;

/* Reset in-memory diagnostic log buffer (used by test harness between runs). */
void stage1_log_reset(void);

/* Append formatted diagnostic line to memory buffer and /dev/kmsg. */
void stage1_logf(const char *fmt, ...) __attribute__((format(printf, 1, 2)));

/* Write formatted urgent line to /dev/kmsg ONLY (used by fail_safe_exit). */
void stage1_kmsg_only(const char *fmt, ...) __attribute__((format(printf, 1, 2)));

/* Flush in-memory diagnostic log to <tc002boot_dir>/logs/stage1.log with fsync. */
int state_flush_log(const char *tc002boot_dir);

/* Read <tc002boot_dir>/state.txt (missing file -> attempts=0, last=""). */
int state_read(const char *tc002boot_dir, stage1_state_t *out);

/* Atomically write <tc002boot_dir>/state.txt + fsync file + fsync parent dir. */
int state_write_durable(const char *tc002boot_dir, int attempts, const char *last);

/*
 * Check and atomically consume <tc002boot_dir>/boot.once.
 * If present: unlink() + fsync() parent dir, sets *was_present = 1, returns 0.
 * If absent: sets *was_present = 0, returns 0.
 * On I/O error: returns -1.
 */
int state_consume_boot_once(const char *tc002boot_dir, int *was_present);

#endif /* TC002_STAGE1_STATE_H */
