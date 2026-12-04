#ifndef TC002_SWITCHER_H
#define TC002_SWITCHER_H
#include <stddef.h>
int switcher_open(int writable);
int switcher_auth(int dir, char record[160]);
int switcher_verify(const char *record, const char *password);
int switcher_set(int dir, const char *password);
int switcher_random_hex(char *hex, size_t bytes);
int switcher_mode(int dir);
int switcher_commit_mode(int dir, const char *mode);
int switcher_web(int port, int ready_fd);
int switcher_launch(void);
int switcher_password_stdin(void);
int switcher_ct_eq(const char *a, const char *b, size_t n);
void switcher_wipe(void *p, size_t n);
int switcher_has_mnt_opt(const char *opts, const char *want);
#endif
