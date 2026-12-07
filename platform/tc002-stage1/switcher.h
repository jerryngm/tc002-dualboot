#ifndef TC002_SWITCHER_H
#define TC002_SWITCHER_H
#include <stddef.h>
int switcher_open(int writable);
int switcher_auth(int dir, char record[160]);
int switcher_verify(const char *record, const char *password);
int switcher_set(int dir, const char *password);
int switcher_random_hex(char *hex, size_t bytes);
int switcher_mode(int dir);
int switcher_commit_mode(int dir, const char *mode, const char *app);
/* Atomic tmp + fsync + rename inside dir. */
int switcher_replace_text(int dir, const char *name, const char *text);
/* USB apps: index into the fixed allowlist awtrix, atomicstack, stock. */
enum { SWITCHER_APP_AWTRIX, SWITCHER_APP_ATOMICSTACK, SWITCHER_APP_STOCK, SWITCHER_APP_COUNT };
struct switcher_apps {
    unsigned available; /* bit (1u << index) per installed app */
    int current, reverted; /* index, or -1 */
};
int switcher_app_index(const char *name, size_t len);
const char *switcher_app_name(int index);
int switcher_parse_apps(char *text, struct switcher_apps *apps);
int switcher_read_apps(int dir, struct switcher_apps *apps);
int switcher_read_app(int dir);
int switcher_app_allowed(int dir, const char *app);
int switcher_web(int port, int ready_fd);
int switcher_launch(void);
int switcher_password_stdin(void);
int switcher_ct_eq(const char *a, const char *b, size_t n);
void switcher_wipe(void *p, size_t n);
int switcher_has_mnt_opt(const char *opts, const char *want);
#endif
