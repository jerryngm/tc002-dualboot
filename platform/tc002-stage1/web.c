#define _GNU_SOURCE
#include "switcher.h"
#ifdef __linux__
#include <arpa/inet.h>
#include <ctype.h>
#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <poll.h>
#include <signal.h>
#include <stdarg.h>
#include <stdbool.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>
#include <sys/mount.h>
#include <sys/reboot.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/statvfs.h>
#include <sys/time.h>
#include <sys/utsname.h>
#include <time.h>
#include <unistd.h>

/* Browsers send every cookie for the clock's address (other web UIs on the
 * same IP included), so leave room beyond a bare request. */
enum { REQUEST_LIMIT = 8192, SESSION_SECONDS = 3600 };
/* Browsers open spare connections and send on them later. Up to PENDING
 * connections wait for their first byte without blocking the others; one
 * that stays silent for IDLE_MS (longer than browsers keep an unused spare)
 * is closed without a reply, so a browser retries instead of showing it. */
enum { PENDING = 8, IDLE_MS = 30000 };
struct request {
    char bytes[REQUEST_LIMIT + 1];
    char *method, *path, *host, *origin, *cookie, *type, *accept, *length, *body;
};
struct session {
    char cookie[65], token[65], record[160];
    long long expires;
};
static volatile sig_atomic_t stopping;
static void stop(int sig) {
    (void)sig;
    stopping = 1;
}
static long long milliseconds(void) {
    struct timespec ts;
    if (clock_gettime(CLOCK_MONOTONIC, &ts))
        return -1;
    return (long long)ts.tv_sec * 1000 + ts.tv_nsec / 1000000;
}
static int receive(int fd, char *dst, size_t cap, long long deadline) {
    if (!cap)
        return -1;
    struct pollfd p = {.fd = fd, .events = POLLIN};
    for (;;) {
        long long remaining = deadline - milliseconds();
        if (remaining <= 0 || stopping)
            return -1;
        int pr = poll(&p, 1, (int)remaining);
        if (pr < 0) {
            if (errno == EINTR && !stopping)
                continue;
            return -1;
        }
        if (pr == 0)
            return -1;
        break;
    }
    for (;;) {
        if (stopping)
            return -1;
        ssize_t n = recv(fd, dst, cap, 0);
        if (n < 0 && errno == EINTR)
            continue;
        return n > 0 && !memchr(dst, 0, (size_t)n) ? (int)n : -1;
    }
}
static int parse_request(int fd, struct request *r) {
    size_t used = 0;
    long long deadline = milliseconds() + 3000;
    char *end;
    while (!(end = strstr(r->bytes, "\r\n\r\n"))) {
        int n = receive(fd, r->bytes + used, REQUEST_LIMIT - used, deadline);
        if (n < 0)
            return used == REQUEST_LIMIT ? -3 : used ? -1 : -2;
        used += (size_t)n;
        r->bytes[used] = 0;
    }
    r->body = end + 4;
    end[2] = 0;
    char *line = r->bytes, *next = strstr(line, "\r\n");
    if (!next)
        return -1;
    *next = 0;
    char *space = strchr(line, ' ');
    if (!space)
        return -1;
    *space++ = 0;
    r->method = line;
    r->path = space;
    space = strchr(space, ' ');
    if (!space)
        return -1;
    *space++ = 0;
    if (strcmp(space, "HTTP/1.1") && strcmp(space, "HTTP/1.0"))
        return -1;
    char *query = strchr(r->path, '?');
    if (query)
        *query = 0;
    for (line = next + 2; *line; line = next + 2) {
        next = strstr(line, "\r\n");
        if (!next)
            return -1;
        *next = 0;
        char *value = strchr(line, ':');
        if (!value || value == line)
            return -1;
        *value++ = 0;
        for (char *p = line; *p; p++)
            if (!isalnum((unsigned char)*p) && *p != '-')
                return -1;
        while (*value == ' ' || *value == '\t')
            value++;
        size_t vlen = strlen(value);
        while (vlen > 0 && (value[vlen - 1] == ' ' || value[vlen - 1] == '\t'))
            value[--vlen] = 0;
        for (char *p = value; *p; p++)
            if ((unsigned char)*p < 32 || (unsigned char)*p == 127)
                return -1;
        if (!strcasecmp(line, "Transfer-Encoding"))
            return -1;
        struct {
            const char *name;
            char **slot;
        } fields[] = {{"Content-Length", &r->length}, {"Host", &r->host},
                      {"Origin", &r->origin},         {"Cookie", &r->cookie},
                      {"Content-Type", &r->type},     {"Accept", &r->accept}};
        for (size_t i = 0; i < sizeof(fields) / sizeof(fields[0]); i++) {
            if (strcasecmp(line, fields[i].name))
                continue;
            if (*fields[i].slot)
                return -1;
            *fields[i].slot = value;
        }
    }
    size_t count = 0, offset = (size_t)(r->body - r->bytes);
    if (r->length) {
        if (!*r->length)
            return -1;
        for (const char *p = r->length; *p; p++) {
            if (*p < '0' || *p > '9')
                return -1;
            count = count * 10 + (unsigned)(*p - '0');
            if (count > REQUEST_LIMIT - offset)
                return -3;
        }
    }
    if (used > offset + count)
        return -1;
    while (used < offset + count) {
        int n = receive(fd, r->bytes + used, offset + count - used, deadline);
        if (n < 0)
            return -1;
        used += (size_t)n;
    }
    r->bytes[used] = 0;
    return 0;
}

static void send_all(int fd, const char *s) {
    size_t left = strlen(s);
    while (left) {
        ssize_t n = send(fd, s, left, MSG_NOSIGNAL);
        if (n < 0) {
            if (errno == EINTR && !stopping)
                continue;
            return;
        }
        if (n == 0)
            return;
        s += n;
        left -= (size_t)n;
    }
}
/* Sends the body in parts so large static text (the stylesheet) is never
 * copied into a buffer. */
static void reply_parts(int fd, int code, const char *type, const char *extra, const char *const *parts,
                        int n) {
    size_t length = 0;
    for (int i = 0; i < n; i++)
        length += strlen(parts[i]);
    const char *reason = code == 200   ? "OK"
                         : code == 204 ? "No Content"
                         : code == 303 ? "See Other"
                         : code == 400 ? "Bad Request"
                         : code == 403 ? "Forbidden"
                         : code == 404 ? "Not Found"
                         : code == 405 ? "Method Not Allowed"
                         : code == 409 ? "Conflict"
                                       : "Service Unavailable";
    char headers[700];
    snprintf(headers, sizeof headers,
             "HTTP/1.1 %d %s\r\nConnection: close\r\nCache-Control: no-store\r\n"
             "X-Content-Type-Options: nosniff\r\nContent-Security-Policy: default-src 'none'; "
             "style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'\r\n"
             "Content-Type: %s\r\nContent-Length: %zu\r\n%s\r\n",
             code, reason, type, length, extra);
    send_all(fd, headers);
    for (int i = 0; i < n; i++)
        send_all(fd, parts[i]);
}
static void reply(int fd, int code, const char *type, const char *extra, const char *body) {
    reply_parts(fd, code, type, extra, &body, 1);
}
/* Shared page head: the GUI tool's look (window, LED panel, amber accent) in
 * plain CSS. No fonts or script: the CSP allows inline style only. Tooltips
 * open on hover or on tap (focus) and show the aria-label text. */
static const char page_head[] =
    "<!doctype html><html lang=\"en\"><meta charset=\"utf-8\"><meta name=\"viewport\" "
    "content=\"width=device-width,initial-scale=1\"><title>TC002 boot switcher</title><style>"
    ":root{--d:#0b0e13;--w:#131820;--i:#0e1219;--r:#1a202b;--l:#273142;--f:#e9e6dd;--m:#8f99aa;"
    "--a:#ffb020;--t:#ffc24d;--s:#05070a;--ok:#45d98a;--wn:#ffd04a;"
    "--px:ui-monospace,\"SF Mono\",Menlo,Consolas,monospace;color-scheme:dark}"
    "@media(prefers-color-scheme:light){:root{--d:#d9dde3;--w:#f7f8fa;--i:#eceff3;--r:#fff;--l:#c7ced8;"
    "--f:#151a21;--m:#556070;--t:#8a5300;--s:#151a21;--ok:#13703d;--wn:#7d5a00;color-scheme:light}}"
    "*{box-sizing:border-box}body{margin:0;padding:20px 12px 40px;background:var(--d);color:var(--f);"
    "font:15px/1.55 system-ui,-apple-system,\"Segoe UI\",sans-serif}"
    ".w{max-width:46rem;margin:auto;background:var(--w);border:2px solid var(--l);box-shadow:6px 6px 0 var(--s)}"
    "header{display:flex;align-items:center;gap:12px;padding:8px 12px;border-bottom:2px solid var(--l);"
    "background:var(--i);font:600 12px var(--px);letter-spacing:.1em}"
    "header i{width:10px;height:10px;background:var(--l);box-shadow:15px 0 var(--l),30px 0 var(--l);"
    "margin-right:30px}header strong{flex:1}"
    ".c{font:11px var(--px);letter-spacing:.06em;padding:2px 8px;border:2px solid;display:inline-flex;"
    "align-items:center;gap:6px;text-transform:uppercase;white-space:nowrap}"
    ".c:before{content:\"\";width:6px;height:6px;background:currentColor}"
    ".ok{color:var(--ok)}.wn{color:var(--wn)}.mu{color:var(--m)}"
    ".p{display:flex;flex-wrap:wrap;align-items:center;gap:14px 22px;padding:18px 22px;"
    "border-bottom:2px solid var(--l)}"
    ".lcd{flex:0 1 300px;min-width:200px;padding:16px 10px;text-align:center;border:2px solid #000;"
    "box-shadow:inset 0 0 0 2px #1f242d;background:#07090c radial-gradient(#191d24 35%,#0000 45%) 0 0/4px 4px;"
    "color:#ffb020;font:700 min(28px,7vw)/1 var(--px);letter-spacing:.16em;text-transform:uppercase;"
    "text-shadow:0 0 10px #ffb02080}"
    ".p div{flex:1 1 200px}.p p{margin:2px 0;color:var(--m);font-size:14px}"
    "main{padding:22px;display:grid;grid-template-columns:minmax(0,1fr);gap:26px}section,details{position:relative}"
    "h1{margin:0;font-size:17px}h2,summary{margin:0 0 12px;font:12px var(--px);letter-spacing:.12em;"
    "text-transform:uppercase;color:var(--t)}h3{margin:16px 0 6px;font-size:14px}"
    "dl{display:grid;grid-template-columns:max-content 1fr;gap:6px 18px;margin:0}dt{color:var(--m)}"
    "dd{margin:0;overflow-wrap:anywhere}"
    ".k{display:flex;flex-wrap:wrap;gap:10px;align-items:center}.k form{display:contents}.g{display:inline-flex;align-items:center}"
    "button{font:600 14px system-ui,sans-serif;padding:10px 14px;background:var(--r);color:var(--f);"
    "border:2px solid var(--l);box-shadow:3px 3px 0 var(--s);cursor:pointer}"
    "button:hover{border-color:var(--a)}button:active{transform:translate(2px,2px);box-shadow:1px 1px 0 var(--s)}"
    ".on{background:var(--a);color:#1b1204;border-color:var(--a)}.q{background:none;box-shadow:none}"
    "input{font:inherit;padding:8px 10px;background:var(--i);color:var(--f);border:2px solid var(--l);"
    "margin-left:6px}:focus-visible{outline:2px solid var(--a);outline-offset:2px}"
    ".al{border:2px solid var(--wn);border-left-width:6px;padding:10px 14px;margin:0}"
    ".m{display:inline-block;width:120px;height:8px;margin-left:10px;border:1px solid var(--l);"
    "background:var(--i)}.m i{display:block;height:100%;background:var(--ok)}.m .hi{background:var(--wn)}"
    "pre{margin:0;padding:10px 12px;background:var(--i);border:2px solid var(--l);overflow:auto;"
    "font:12px/1.5 var(--px)}"
    "details{border-top:2px solid var(--l);padding-top:14px}summary{cursor:pointer;margin:0}"
    ".n{color:var(--m);font-size:13px;margin:10px 0 0}"
    ".h{display:inline-block;width:17px;height:17px;margin-left:6px;border:1px solid var(--m);"
    "border-radius:50%;font:600 11px/15px var(--px);text-align:center;color:var(--m);cursor:help;"
    "text-transform:none;letter-spacing:0;vertical-align:1px}.h:hover,.h:focus{color:var(--t);"
    "border-color:var(--a)}"
    ".h:hover:after,.h:focus:after{content:attr(aria-label);position:absolute;z-index:9;left:0;right:0;"
    "max-width:28rem;margin-top:24px;padding:8px 12px;background:var(--r);color:var(--f);"
    "border:2px solid var(--a);box-shadow:3px 3px 0 var(--s);font:400 13px/1.45 system-ui,sans-serif;"
    "text-align:left;white-space:normal}"
    "</style><div class=\"w\"><header><i></i><strong>TC002 BOOT SWITCHER</strong>";
/* Reply after a saved change: the clock restarts and the page reloads. */
static void restart_page(int fd, const struct request *r, const char *what) {
    if (r->accept && strstr(r->accept, "application/json")) {
        reply(fd, 200, "application/json", "", "{\"rebooting\":true}\n");
        return;
    }
    char body[400];
    snprintf(body, sizeof body,
             "<span class=\"c wn\">Restarting</span></header><meta http-equiv=\"refresh\" "
             "content=\"15;url=/\"><div class=\"p\"><div class=\"lcd\">Restart</div><div><h1>%s</h1>"
             "<p>This page reloads in 15 seconds. If it does not, open it again once the clock is "
             "back on the network.</p></div></div></div></html>",
             what);
    const char *const parts[] = {page_head, body};
    reply_parts(fd, 200, "text/html; charset=utf-8", "", parts, 2);
}
static void message(int fd, int code, const char *body) { reply(fd, code, "text/plain", "", body); }
static int nibble(char c) {
    if (c >= '0' && c <= '9')
        return c - '0';
    c = (char)tolower((unsigned char)c);
    return c >= 'a' && c <= 'f' ? c - 'a' + 10 : -1;
}
static int decode(char *s) {
    char *out = s;
    while (*s) {
        unsigned char c = (unsigned char)*s++;
        if (c == '%') {
            if (!s[0] || !s[1])
                return -1;
            int a = nibble(s[0]), b = nibble(s[1]);
            if (a < 0 || b < 0)
                return -1;
            c = (unsigned char)(16 * a + b);
            s += 2;
        } else if (c == '+')
            c = ' ';
        if (c < 32 || c == 127)
            return -1;
        *out++ = (char)c;
    }
    *out = 0;
    return 0;
}
struct form {
    char *password, *token, *mode, *app, *action, *confirm, *hours;
};
static int parse_form(char *body, struct form *f) {
    char *pair;
    while ((pair = strsep(&body, "&")) != NULL) {
        char *v = strchr(pair, '=');
        if (!v)
            return -1;
        *v++ = 0;
        if (decode(v))
            return -1;
        char **slot = !strcmp(pair, "password") ? &f->password
                      : !strcmp(pair, "token")  ? &f->token
                      : !strcmp(pair, "mode")   ? &f->mode
                      : !strcmp(pair, "app")    ? &f->app
                      : !strcmp(pair, "action") ? &f->action
                      : !strcmp(pair, "confirm") ? &f->confirm
                      : !strcmp(pair, "hours")   ? &f->hours
                                                : NULL;
        if (!slot || *slot)
            return -1;
        *slot = v;
    }
    return 0;
}
static int form_content_type_ok(const char *type) {
    static const char base[] = "application/x-www-form-urlencoded";
    size_t blen = sizeof(base) - 1;
    if (!type || strncasecmp(type, base, blen) != 0)
        return 0;
    const char *p = type + blen;
    while (*p == ' ' || *p == '\t')
        p++;
    if (!*p)
        return 1;
    if (*p != ';')
        return 0;
    p++;
    while (*p == ' ' || *p == '\t')
        p++;
    return !strcasecmp(p, "charset=utf-8") || !strcasecmp(p, "charset=\"utf-8\"");
}
static int has_cookie(const char *cookies, const char *value) {
    while (cookies && *cookies) {
        while (*cookies == ' ')
            cookies++;
        const char *end = strchr(cookies, ';');
        size_t n = end ? (size_t)(end - cookies) : strlen(cookies);
        if (n == 6 + 64 && !strncmp(cookies, "tc002=", 6) && switcher_ct_eq(cookies + 6, value, 64))
            return 1;
        cookies = end ? end + 1 : NULL;
    }
    return 0;
}
static int origin_ok(const struct request *r) {
    return r->origin && r->host && *r->host && !strncasecmp(r->origin, "http://", 7) &&
           !strcasecmp(r->origin + 7, r->host) && strpbrk(r->host, " /@?#\\") == NULL;
}
/* Bounded appender: once anything is truncated the buffer is marked failed
 * and the caller must not send it, so no partial markup ever leaves. */
struct buf {
    char *p;
    size_t cap, len;
    bool bad;
};
static void put(struct buf *b, const char *fmt, ...) __attribute__((format(printf, 2, 3)));
static void put(struct buf *b, const char *fmt, ...) {
    if (b->bad)
        return;
    va_list ap;
    va_start(ap, fmt);
    int n = vsnprintf(b->p + b->len, b->cap - b->len, fmt, ap);
    va_end(ap);
    if (n < 0 || (size_t)n >= b->cap - b->len) {
        b->bad = true;
        b->p[b->len] = 0;
    } else
        b->len += (size_t)n;
}
/* Labels come from the fixed allowlist only; file content is never echoed. */
static const char *app_label(int i) {
    static const char *const labels[SWITCHER_APP_COUNT] = {"AWTRIX", "Atomicstack", "Ulanzi UI"};
    return i >= 0 && i < SWITCHER_APP_COUNT ? labels[i] : "Unknown";
}
static bool usb_booted(void) {
#ifdef TC002_SWITCHER_TEST
    const char *t = getenv("TC002_WEB_TEST_USB");
    if (t)
        return !strcmp(t, "1");
#endif
    return !access("/etc/usb-booted", F_OK);
}
/* fstatat, not faccessat: musl's faccessat rejects AT_SYMLINK_NOFOLLOW on
 * kernels without faccessat2, such as the clock's 4.9. */
static bool exists(int dir, const char *name) {
    struct stat st;
    return dir >= 0 && !fstatat(dir, name, &st, AT_SYMLINK_NOFOLLOW);
}
static int open_subdir(int dir, const char *name) {
    return dir < 0 ? -1 : openat(dir, name, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC);
}
/* The USB OS root filesystem state on ext4; read only, never written here. */
static int rootfs_dir(void) {
    const char *path = "/data/tc002/rootfs";
#ifdef TC002_SWITCHER_TEST
    const char *t = getenv("TC002_WEB_TEST_ROOTFS");
    if (t)
        path = t;
#endif
    return open(path, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC);
}
/* Reads up to cap-1 bytes of a regular file (the end of it with tail), cut at
 * a line boundary when only part fits. *more reports a cut. Rejects NUL. */
static int read_part(int dir, const char *name, char *out, size_t cap, bool tail, bool *more) {
    if (more)
        *more = false;
    if (dir < 0 || cap < 2)
        return -1;
    int fd = openat(dir, name, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC);
    if (fd < 0)
        return -1;
    struct stat st;
    ssize_t n = -1;
    off_t off = 0;
    if (!fstat(fd, &st) && S_ISREG(st.st_mode)) {
        if (tail && st.st_size >= (off_t)cap)
            off = st.st_size - (off_t)(cap - 1);
        n = pread(fd, out, cap - 1, off);
        if (n >= 0 && memchr(out, 0, (size_t)n))
            n = -1;
    }
    close(fd);
    if (n < 0)
        return -1;
    out[n] = 0;
    if (off > 0) {
        char *nl = strchr(out, '\n');
        size_t skip = nl ? (size_t)(nl + 1 - out) : (size_t)n;
        memmove(out, out + skip, (size_t)n - skip + 1);
        if (more)
            *more = true;
    } else if (st.st_size > (off_t)n) {
        char *nl = strrchr(out, '\n');
        if (nl)
            nl[1] = 0;
        else
            out[0] = 0;
        if (more)
            *more = true;
    }
    return 0;
}
/* Everything read from a file goes through here: markup characters become
 * entities and control or non-ASCII bytes become '?'. */
static void put_text(struct buf *b, const char *s) {
    for (; *s && !b->bad; s++) {
        unsigned char c = (unsigned char)*s;
        if (c == '&')
            put(b, "&amp;");
        else if (c == '<')
            put(b, "&lt;");
        else if (c == '>')
            put(b, "&gt;");
        else if (c == '"')
            put(b, "&quot;");
        else if (c == '\'')
            put(b, "&#39;");
        else
            put(b, "%c", c == '\n' || (c >= 32 && c < 127) ? (char)c : '?');
    }
}
/* A "?" marker whose text opens on hover or tap; only fixed strings here. */
static void tip(struct buf *b, const char *text) {
    put(b, "<span class=\"h\" tabindex=\"0\" role=\"note\" aria-label=\"%s\">?</span>", text);
}
static void put_pre(struct buf *b, const char *title, const char *help, const char *text, bool cut) {
    put(b, "<h3>%s", title);
    if (help)
        tip(b, help);
    put(b, "</h3>");
    if (!text) {
        put(b, "<p class=\"n\">No record.</p>");
        return;
    }
    put(b, "<pre>");
    if (cut)
        put(b, "(earlier lines omitted)\n");
    put_text(b, text);
    put(b, "</pre>");
}
/* key=value lines as a list. Only keys in the map (key, label pairs) show;
 * values are escaped. */
static void put_kv(struct buf *b, const char *title, const char *help, char *text,
                   const char *const *map) {
    put(b, "<h3>%s", title);
    tip(b, help);
    put(b, "</h3>");
    bool any = false;
    char *s = text, *line;
    while (text && (line = strsep(&s, "\n"))) {
        char *v = strchr(line, '=');
        if (!v)
            continue;
        *v++ = 0;
        for (int i = 0; map[i]; i += 2)
            if (!strcmp(line, map[i])) {
                put(b, "%s<dt>%s</dt><dd>", any ? "" : "<dl>", map[i + 1]);
                put_text(b, v);
                if (!strcmp(line, "last"))
                    put(b, "%s", !strcmp(v, "ok")        ? " &middot; the last USB boot was confirmed healthy"
                                 : !strcmp(v, "booting") ? " &middot; a USB boot started but has not confirmed yet"
                                 : !strcmp(v, "giveup")
                                     ? " &middot; USB boots kept failing, so the clock started stock"
                                     : "");
                put(b, "</dd>");
                any = true;
                break;
            }
    }
    put(b, any ? "</dl>" : "<p class=\"n\">No record.</p>");
}
static int latest_set(int rdir) {
    int fd = open_subdir(rdir, "shadowed");
    DIR *d = fd >= 0 ? fdopendir(fd) : NULL;
    if (!d) {
        if (fd >= 0)
            close(fd);
        return -1;
    }
    int best = -1;
    struct dirent *e;
    while ((e = readdir(d))) {
        size_t len = strlen(e->d_name);
        if (len && len <= 9 && strspn(e->d_name, "0123456789") == len && atoi(e->d_name) > best)
            best = atoi(e->d_name);
    }
    closedir(d);
    return best;
}
/* Root filesystem state and controls, then diagnostics (provisioning results,
 * Stage1 state, MCU report, boot log), for a signed-in session only. */
static void rootfs_section(struct buf *b, int dir, bool usb, const char *token) {
    char text[2048];
    bool cut;
    put(b, "<section><h2>Root filesystem</h2>");
    if (!usb)
        put(b, "<p class=\"n\">Root filesystem status and controls are available when booted from USB.</p>");
    else {
        int r = rootfs_dir();
        bool persistent = !read_part(r, "mode", text, 64, false, NULL) && !strcmp(text, "persistent\n");
        bool held = exists(r, "held");
        put(b, "<dl><dt>Mode");
        tip(b, "Clean: every change to / is undone at each boot. Persistent: your changes to / are kept "
               "across reboots, and files this project provides always win.");
        put(b, "</dt><dd>%s</dd><dt>Last boot</dt><dd>",
            persistent ? "Persistent (root changes kept)" : "Clean (root changes reset every boot)");
        if (!read_part(r, "status", text, 256, false, NULL) && *text)
            put_text(b, text);
        else
            put(b, "No record");
        put(b, "</dd><dt>Hold");
        tip(b, "If a boot with your saved root changes does not confirm, the clock puts the changes on "
               "hold and boots clean until you resume them. None is normal.");
        put(b, "</dt><dd>%s</dd></dl>",
            held ? "<strong>Held: a persistent boot did not confirm, so root changes stay off until "
                   "you resume.</strong>"
                 : "None");
        int set = latest_set(r);
        if (set >= 0) {
            char name[32], title[64];
            snprintf(name, sizeof name, "%d", set);
            int sh = open_subdir(r, "shadowed"), sd = open_subdir(sh, name);
            if (sh >= 0)
                close(sh);
            snprintf(title, sizeof title, "Most recent restored project files (set %d)", set);
            put_pre(b, title,
                    "Your saved copies of these files were set aside because this project ships its own "
                    "version. They stay on the clock under /data/tc002/rootfs/shadowed.",
                    sd >= 0 && !read_part(sd, "list", text, 1024, false, &cut) ? text : NULL, false);
            if (sd >= 0 && cut)
                put(b, "<p class=\"n\">More entries are listed in shadowed/%d/list.</p>", set);
            if (sd >= 0)
                close(sd);
        }
        if (r >= 0)
            close(r);
        if (token) {
            static const char head[] = "<form method=\"POST\" action=\"/rootfs\">"
                                       "<input type=\"hidden\" name=\"token\" value=\"%s\">";
            put(b, "<h3>Actions</h3><div class=\"k\">");
            put(b, head, token);
            if (persistent) {
                put(b, "<span class=\"g\"><button name=\"action\" value=\"clean\">Use clean root</button>");
                tip(b, "Undo changes to / on every boot. Your saved changes stay on disk, unused, until you "
                       "discard them. Restarts the clock.");
                put(b, "</span>");
            } else {
                put(b, "<span class=\"g\"><button name=\"action\" value=\"persistent\">Keep root changes</button>");
                tip(b, "Keep changes you make to / across reboots. Files this project provides always win. "
                       "Restarts the clock.");
                put(b, "</span>");
            }
            if (held) {
                put(b, "<span class=\"g\"><button name=\"action\" value=\"resume\">Resume persistent root</button>");
                tip(b, "Use your saved changes again after a failed boot put them on hold. Fix the cause "
                       "first, or the next failed boot holds them again. Restarts the clock.");
                put(b, "</span>");
            }
            if (persistent) {
                put(b, "<span class=\"g\"><button name=\"action\" value=\"safe\">Safe boot once</button>");
                tip(b, "Restart once without your saved changes, to rule them out. They stay on disk and "
                       "return on the boot after that.");
                put(b, "</span>");
            }
            put(b, "</form></div><div class=\"k\" style=\"margin-top:12px\">");
            put(b, head, token);
            put(b, "<input type=\"hidden\" name=\"action\" value=\"reset\"><label>Type RESET<input "
                   "name=\"confirm\" size=\"7\" required autocomplete=\"off\"></label><span class=\"g\">"
                   "<button>Discard root changes</button>");
            tip(b, "Permanently delete every saved change to /, then restart the clock. The mode stays as "
                   "it is.");
            put(b, "</span></form></div>");
        }
    }
    put(b, "</section><details><summary>Diagnostics</summary>");
    static const char *const keys[] = {"last", "Last result", "attempts", "Unconfirmed attempts", NULL};
    put_kv(b, "Stage1 state", "Stage1 is the boot selector that runs first on every power-up. It counts USB boots that "
               "have not confirmed yet; after too many it gives up and starts stock.",
           !read_part(dir, "state.txt", text, 512, false, NULL) ? text : NULL, keys);
    put(b, "<h3>Last switcher action</h3>");
    if (!read_part(dir, "switcher.log", text, 128, false, NULL) && *text) {
        put(b, "<p>");
        put_text(b, text);
        put(b, "</p>");
    } else
        put(b, "<p class=\"n\">No record.</p>");
    int prov = open_subdir(dir, "provision");
    put_pre(b, "Recent results",
            "Outcome of recent provisioning requests (app installs and root filesystem changes), applied "
            "when the USB system boots.",
            !read_part(prov, "result.txt", text, sizeof text, true, &cut) ? text : NULL, cut);
    if (prov >= 0)
        close(prov);
    static const char *const mcu[] = {"read",    "Chip read",        "version",  "Chip firmware",
                                      "installed", "AWTRIX MCU build", "firmware", "Update status",
                                      "pcm",     "Microphone audio", "stream",   "Microphone stream",
                                      "consent", "Update consent",   NULL};
    put_kv(b, "Microphone MCU",
           "The small chip beside the main processor that runs the microphone. AWTRIX reports it after "
           "it starts; other apps leave the last report.",
           !read_part(dir, "mcu.status", text, 1024, false, NULL) ? text : NULL, mcu);
    int logs = open_subdir(dir, "logs");
    put_pre(b, "Boot selector log",
            "Stage1's log from the latest power-up: USB drive detection, checks, and whether it chose the "
            "USB system or stock.",
            !read_part(logs, "stage1.log", text, 1024, true, &cut) ? text : NULL, cut);
    if (logs >= 0)
        close(logs);
    put(b, "</details>");
    switcher_wipe(text, sizeof text);
}
/* Root filesystem actions only write the FAT files the host tool uses; the
 * USB OS applies them on the next boot. Returns an HTTP status (200 = saved). */
static int rootfs_action(int dir, const char *action, const char *confirm, const char **why) {
    char log[32], req[160], id[17];
    *why = "Unknown root filesystem action.\n";
    bool mode = !strcmp(action, "clean") || !strcmp(action, "persistent");
    if (!mode && strcmp(action, "resume") && strcmp(action, "safe") && strcmp(action, "reset"))
        return 400;
    if (!strcmp(action, "reset") && (!confirm || strcmp(confirm, "RESET"))) {
        *why = "Type RESET to discard root changes.\n";
        return 400;
    }
    if (confirm && strcmp(action, "reset"))
        return 400;
    if (!strcmp(action, "safe")) {
        /* The safe marker only changes a persistent boot; clean already ignores saved changes. */
        char m[16];
        int r = rootfs_dir();
        bool persistent = !read_part(r, "mode", m, sizeof m, false, NULL) && !strcmp(m, "persistent\n");
        if (r >= 0)
            close(r);
        if (!persistent) {
            *why = "Safe boot only applies in persistent mode; clean mode already ignores saved changes.\n";
            return 409;
        }
    }
    *why = "Could not save the request.\n";
    int prov = -1;
    if (mode) {
        prov = open_subdir(dir, "provision");
        if (prov < 0 && errno == ENOENT && !mkdirat(dir, "provision", 0700))
            prov = open_subdir(dir, "provision");
        if (prov < 0)
            return 503;
        if (exists(prov, "request.txt")) {
            close(prov);
            *why = "A provisioning request is already waiting for the next boot.\n";
            return 409;
        }
    }
    snprintf(log, sizeof log, "rootfs %s\n", action);
    int rc = switcher_replace_text(dir, "switcher.log", log);
    if (!rc && mode) {
        rc = switcher_random_hex(id, 8);
        snprintf(req, sizeof req,
                 "schema=tc002-provision/6\nid=%s\napps=\ndefault_app=keep\ntoolbox=keep\nrootfs=%s\n", id,
                 action);
        if (!rc)
            rc = switcher_replace_text(prov, "request.txt", req);
    } else if (!rc && !strcmp(action, "resume"))
        rc = switcher_replace_text(dir, "rootfs.resume", "resume\n");
    else if (!rc && !strcmp(action, "safe")) {
        /* boot.once grants one Stage1 trial even after last=giveup. */
        rc = switcher_replace_text(dir, "rootfs.safe", "safe\n");
        if (!rc)
            rc = switcher_replace_text(dir, "boot.once", "");
    } else if (!rc)
        rc = switcher_replace_text(dir, "rootfs.reset", "reset\n");
    if (prov >= 0)
        close(prov);
    return rc ? 503 : 200;
}
static void put_mb(struct buf *b, unsigned long long kb) {
    put(b, "%llu.%llu MB", kb / 1024, kb % 1024 * 10 / 1024);
}
static void put_uptime(struct buf *b, long s) {
    if (s >= 86400)
        put(b, "%ldd %ldh %ldm", s / 86400, s % 86400 / 3600, s % 3600 / 60);
    else if (s >= 3600)
        put(b, "%ldh %ldm", s / 3600, s % 3600 / 60);
    else if (s >= 60)
        put(b, "%ldm", s / 60);
    else
        put(b, "%lds", s);
}
/* SigmaStar SoC sensor ("Temp=52") and its throttle threshold; -1 when absent. */
static int soc_value(const char *name) {
    char path[96], text[32];
    snprintf(path, sizeof path, "/sys/devices/system/cpu/cpufreq/%s", name);
    FILE *f = fopen(path, "r");
    int v = -1;
    if (f) {
        if (fgets(text, sizeof text, f)) {
            const char *p = strchr(text, '=');
            p = p ? p + 1 : text;
            if (*p >= '0' && *p <= '9')
                v = atoi(p);
        }
        fclose(f);
    }
    return v >= 0 && v < 200 ? v : -1;
}
/* Experimental LED panel blanking (USB boot only). The panel shows whatever
 * the last frame was, and only one process can usefully drive it, so "off"
 * freezes every process holding the SPI device (SIGSTOP), then sends black
 * frames itself; "on" resumes them and the app repaints. A parent other than
 * init is frozen first: Atomicstack's supervisor replaces a stalled tc002d
 * within seconds. zkdaemon's recovery
 * watches a property and long key presses, not these processes. Frozen apps
 * are resumed after the hours the user chose (default PANEL_HOURS, 0 = only
 * on request), in case one needs to run to keep the network. */
enum { PANEL_MAX = 8, PANEL_HOURS = 12, PANEL_HOURS_MAX = 168 };
static struct {
    int pid[PANEL_MAX], count;
    unsigned long long start[PANEL_MAX];
    long long until;
} panel;
/* A numeric field of /proc/<pid>/stat (4 = parent, 22 = start time; the start
 * time keeps a reused PID from being signalled); 0 when unknown. */
static unsigned long long proc_field(int pid, int want) {
    char path[32], text[512];
    snprintf(path, sizeof path, "/proc/%d/stat", pid);
    int fd = open(path, O_RDONLY | O_CLOEXEC);
    ssize_t n = fd >= 0 ? read(fd, text, sizeof text - 1) : -1;
    if (fd >= 0)
        close(fd);
    if (n <= 0)
        return 0;
    text[n] = 0;
    char *p = strrchr(text, ')');
    unsigned long long v = 0;
    for (int field = 2; p && field < want; field++)
        p = strchr(p + 1, ' ');
    for (p = p ? p + 1 : NULL; p && *p >= '0' && *p <= '9'; p++)
        v = v * 10 + (unsigned)(*p - '0');
    return v;
}
static bool panel_off(void) {
    if (!panel.count)
        return false;
    for (int i = 0; i < panel.count; i++)
        if (proc_field(panel.pid[i], 22) == panel.start[i])
            return true;
    panel.count = 0;
    return false;
}
/* Children first, so a resumed supervisor finds its app running. */
static void panel_resume(void) {
    for (int i = panel.count; i-- > 0;)
        if (proc_field(panel.pid[i], 22) == panel.start[i])
            kill(panel.pid[i], SIGCONT);
    panel.count = 0;
}
static void panel_freeze(int pid) {
    for (int i = 0; i < panel.count; i++)
        if (panel.pid[i] == pid)
            return;
    unsigned long long st = proc_field(pid, 22);
    if (panel.count < PANEL_MAX && st && !kill(pid, SIGSTOP)) {
        panel.pid[panel.count] = pid;
        panel.start[panel.count++] = st;
    }
}
static int gpio35(const char *v) {
    int fd = open("/sys/class/gpio/gpio35/value", O_WRONLY | O_CLOEXEC);
    int ok = fd >= 0 && write(fd, v, 1) == 1;
    if (fd >= 0)
        close(fd);
    return ok ? 0 : -1;
}
/* Two black frames: the panel shows each frame one step late. */
static int panel_blank(void) {
    static unsigned char black[3072]; /* .bss, not .rodata: no bytes in the binary */
    int fd = open("/dev/spidev0.0", O_RDWR | O_CLOEXEC), rc = fd < 0;
    for (int i = 0; i < 2 && !rc; i++) {
        rc = gpio35("0");
        usleep(1000);
        if (!rc)
            rc = write(fd, black, sizeof black) != (ssize_t)sizeof black;
        usleep(1000);
        rc |= gpio35("1");
    }
    if (fd >= 0)
        close(fd);
    return rc ? -1 : 0;
}
/* Returns an HTTP status; *why explains a failure. */
static int panel_action(const char *action, const char *hours, const char **why) {
    *why = "Unknown panel action.\n";
    if (!strcmp(action, "on")) {
        if (hours)
            return 400;
        panel_resume();
        return 200;
    }
    if (strcmp(action, "off"))
        return 400;
    int h = hours ? 0 : PANEL_HOURS;
    for (const char *p = hours; p && *p; p++)
        if (*p < '0' || *p > '9' || (h = h * 10 + (*p - '0')) > PANEL_HOURS_MAX || p - hours > 2) {
            *why = "Hours must be a whole number from 0 to 168.\n";
            return 400;
        }
    if (hours && !*hours) {
        *why = "Hours must be a whole number from 0 to 168.\n";
        return 400;
    }
    if (panel_off())
        return 200;
    DIR *d = opendir("/proc");
    struct dirent *e;
    int self = getpid();
    while (d && (e = readdir(d)) && panel.count < PANEL_MAX - 1) {
        int pid = atoi(e->d_name);
        char path[32], link[32];
        if (pid <= 1 || pid == self)
            continue;
        snprintf(path, sizeof path, "/proc/%d/fd", pid);
        int fdir = open(path, O_RDONLY | O_DIRECTORY | O_CLOEXEC);
        DIR *fds = fdir >= 0 ? fdopendir(fdir) : NULL;
        if (!fds && fdir >= 0)
            close(fdir);
        struct dirent *f;
        while (fds && (f = readdir(fds))) {
            ssize_t n = readlinkat(fdir, f->d_name, link, sizeof link - 1);
            if (n == 14 && !memcmp(link, "/dev/spidev0.0", 14)) {
                int parent = (int)proc_field(pid, 4);
                if (parent > 1 && parent != self)
                    panel_freeze(parent);
                panel_freeze(pid);
                break;
            }
        }
        if (fds)
            closedir(fds);
    }
    if (d)
        closedir(d);
    if (!panel.count) {
        *why = "No app is drawing on the panel.\n";
        return 409;
    }
    usleep(50000);
    if (panel_blank()) {
        panel_resume();
        *why = "Could not blank the panel; the app was resumed.\n";
        return 503;
    }
    panel.until = h ? milliseconds() + h * 3600000LL : 0;
    return 200;
}
static void status_page(int fd, int dir, int auth, const struct session *session, bool json) {
    struct utsname u;
    char kernel[256] = "unknown";
    if (!uname(&u)) {
        snprintf(kernel, sizeof kernel, "%s %s", u.release, u.version);
        for (char *p = kernel; *p; p++)
            if (!isalnum((unsigned char)*p) && !strchr(" .-#:+_()", *p))
                *p = ' ';
    }
    long uptime = 0, total = 0, avail = 0;
    FILE *f = fopen("/proc/uptime", "r");
    if (f) {
        if (fscanf(f, "%ld", &uptime) != 1)
            uptime = 0;
        fclose(f);
    }
    f = fopen("/proc/meminfo", "r");
    char line[1024];
    if (f) {
        while (fgets(line, sizeof line, f)) {
            (void)sscanf(line, "MemTotal: %ld", &total);
            (void)sscanf(line, "MemAvailable: %ld", &avail);
        }
        fclose(f);
    }
    char load[48] = "";
    f = fopen("/proc/loadavg", "r");
    if (f) {
        char a[12], b1[12], c[12];
        if (fscanf(f, "%11s %11s %11s", a, b1, c) == 3)
            snprintf(load, sizeof load, "%s %s %s", a, b1, c);
        fclose(f);
    }
    bool soft = false;
    f = fopen("/proc/cmdline", "r");
    if (f) {
        if (fgets(line, sizeof line, f)) {
            char *s = line, *t;
            while ((t = strsep(&s, " \t\n")))
                if (!strcmp(t, "softboot=1"))
                    soft = true;
        }
        fclose(f);
    }
    bool usb = usb_booted();
    const char *running = usb ? "usb" : "stock",
               *mode = dir >= 0 && switcher_mode(dir) ? "stock" : "usb";
    bool fail = dir >= 0 && !faccessat(dir, "softboot.fail", F_OK, 0);
    struct switcher_apps apps = {0, -1, -1};
    bool apps_known = dir >= 0 && switcher_read_apps(dir, &apps) == 0;
    int pick = dir >= 0 ? switcher_read_app(dir) : -1;
    bool choose = apps_known && (apps.available & ~(1u << SWITCHER_APP_STOCK));
    /* Static: the server handles one request at a time. Only the used part
     * is wiped, so untouched pages never become resident. */
    static char page[8192];
    struct buf b = {page, sizeof page, 0, false};
    if (json) {
        put(&b,
            "{\"running\":\"%s\",\"boot_mode\":\"%s\",\"softboot\":%s,"
            "\"usb_booted\":%s,\"sda1_ready\":%s,\"softboot_fail\":%s,\"kernel\":\"%s\","
            "\"uptime_sec\":%ld",
            running, mode, soft ? "true" : "false", usb ? "true" : "false",
            dir >= 0 ? "true" : "false", fail ? "true" : "false", kernel, uptime);
        if (pick >= 0)
            put(&b, ",\"usb_app\":\"%s\"", switcher_app_name(pick));
        if (apps_known) {
            put(&b, ",\"usb_apps\":[");
            const char *sep = "";
            for (int i = 0; i < SWITCHER_APP_COUNT; i++)
                if (apps.available & (1u << i)) {
                    put(&b, "%s\"%s\"", sep, switcher_app_name(i));
                    sep = ",";
                }
            put(&b, "]");
            if (apps.reverted >= 0)
                put(&b, ",\"reverted\":\"%s\"", switcher_app_name(apps.reverted));
        }
        put(&b, "}\n");
        if (b.bad)
            message(fd, 503, "Status unavailable.\n");
        else
            reply(fd, 200, "application/json", "", page);
        switcher_wipe(page, b.len + 1);
        return;
    }
    bool stock_next = dir >= 0 && !strcmp(mode, "stock");
    const char *next = dir < 0 ? "unknown" : stock_next ? "stock" : pick >= 0 ? app_label(pick) : "USB";
    put(&b, "<span class=\"c %s\">Running %s</span></header><div class=\"p\"><div class=\"lcd\">%s</div>"
            "<div><h1>%s</h1><p>Up ",
        usb ? "ok" : "wn", running, usb ? (apps_known ? app_label(apps.current) : "USB") : "Stock",
        usb ? "USB Custom 4.9.84 (AWTRIX NG)" : "Stock Ulanzi NOR (#1624)");
    put_uptime(&b, uptime);
    put(&b, " &middot; next boot: %s</p></div></div><main>", next);
    if (apps_known && apps.reverted >= 0)
        put(&b, "<p class=\"al\"><strong>%s did not start correctly last time; the clock went back to "
                "%s.</strong></p>",
            app_label(apps.reverted), app_label(apps.current));
    if (session) {
        static const char head[] = "<form method=\"POST\" action=\"/switch\">"
                                   "<input type=\"hidden\" name=\"token\" value=\"%s\">";
        put(&b, "<section><h2>Next boot</h2><div class=\"k\">");
        put(&b, head, session->token);
        put(&b, "<button%s name=\"mode\" value=\"stock\">Boot stock</button>", stock_next ? " class=\"on\"" : "");
        if (choose) {
            put(&b, "</form>");
            for (int i = 0; i < SWITCHER_APP_COUNT; i++) {
                if (i == SWITCHER_APP_STOCK || !(apps.available & (1u << i)))
                    continue;
                put(&b, head, session->token);
                put(&b,
                    "<input type=\"hidden\" name=\"mode\" value=\"usb\"><button%s name=\"app\" "
                    "value=\"%s\">Boot USB &middot; %s</button></form>",
                    !stock_next && pick == i ? " class=\"on\"" : "", switcher_app_name(i), app_label(i));
            }
        } else
            put(&b, "<button%s name=\"mode\" value=\"usb\">Boot USB</button></form>",
                dir >= 0 && !stock_next ? " class=\"on\"" : "");
        put(&b,
            "<form method=\"POST\" action=\"/rootfs\"><input type=\"hidden\" name=\"token\" value=\"%s\">"
            "<span class=\"g\"><button class=\"q\" name=\"action\" value=\"restart\">Restart clock</button>",
            session->token);
        tip(&b, "Restart the clock now in the same boot mode. Nothing else changes.");
        put(&b, "</span></form>");
        put(&b, "</div><p class=\"n\">Choosing a target saves it and restarts the clock. The highlighted "
                "button is the current choice.</p></section>");
    } else if (auth < 0)
        put(&b, "<section><h2>Next boot</h2><p class=\"al\">Credential storage unavailable. Check "
                "TC002BOOT.</p></section>");
    else
        put(&b,
            "<section><h2>%s</h2><form class=\"k\" method=\"POST\" action=\"/%s\"><label>%s<input "
            "name=\"password\" type=\"password\" required autocomplete=\"%s-password\"></label><button "
            "class=\"on\">%s</button></form><p class=\"n\">%s</p></section>",
            auth ? "Sign in" : "Claim this clock", auth ? "login" : "claim",
            auth ? "Password" : "Create a password", auth ? "current" : "new", auth ? "Log in" : "Claim clock",
            auth ? "Sign in to choose what the clock starts next."
                 : "Set the password that protects this switcher. Until then anyone on your network can "
                   "claim it.");
    if (session && usb) {
        bool off = panel_off();
        put(&b,
            "<section><h2>LED panel <span class=\"c wn\">Experimental</span></h2><div class=\"k\">"
            "<form method=\"POST\" action=\"/panel\"><input type=\"hidden\" name=\"token\" value=\"%s\">"
            "%s<span class=\"g\"><button%s name=\"action\" value=\"%s\">%s</button>",
            session->token,
            off ? "" : "<label>Back on after<input name=\"hours\" type=\"number\" min=\"0\" max=\"168\" "
                       "value=\"12\" required style=\"width:5em\"> hours</label>",
            off ? " class=\"on\"" : "", off ? "on" : "off", off ? "Turn panel on" : "Turn panel off");
        tip(&b, "Pauses the app that draws on the LED panel, then blanks it. The app, its web page and the "
                "clock's buttons stop responding until you turn the panel back on. It comes back on by itself "
                "after the hours you set (0 keeps it off until you turn it on) or at a restart.");
        put(&b, "</span></form></div><p class=\"n\">");
        if (!off)
            put(&b, "Panel is on. 0 hours keeps it off until you turn it on.");
        else if (!panel.until)
            put(&b, "Panel is off and the app is paused until you turn it on.");
        else {
            put(&b, "Panel is off and the app is paused. It comes back on in ");
            put_uptime(&b, (long)((panel.until - milliseconds()) / 1000));
            put(&b, ".");
        }
        put(&b, "</p></section>");
    }
    put(&b, "<section><h2>Status</h2><dl><dt>Kernel</dt><dd>%s</dd><dt>Uptime</dt><dd>", kernel);
    put_uptime(&b, uptime);
    put(&b, "</dd>");
    if (total > 0) {
        int used = (int)((total - avail) * 100 / total);
        put(&b, "<dt>Memory</dt><dd>");
        put_mb(&b, (unsigned long long)avail);
        put(&b, " free of ");
        put_mb(&b, (unsigned long long)total);
        put(&b, "<span class=\"m\"><i%s style=\"width:%d%%\"></i></span></dd>", used > 85 ? " class=\"hi\"" : "",
            used < 0 ? 0 : used > 100 ? 100 : used);
    }
    if (*load) {
        put(&b, "<dt>Load</dt><dd>");
        put_text(&b, load);
        put(&b, "</dd>");
    }
    int temp = soc_value("temp_out"), hot = soc_value("temp_adjust_threshold_hi");
    if (temp >= 0) {
        put(&b, "<dt>SoC temperature");
        tip(&b, "Main processor temperature. Above the throttle point the clock slows the processor to cool "
                "down.");
        put(&b, "</dt><dd>%d &deg;C", temp);
        if (hot > 0)
            put(&b, " <span class=\"c %s\">%s %d &deg;C</span>", temp >= hot ? "wn" : "mu",
                temp >= hot ? "throttling at" : "throttles at", hot);
        put(&b, "</dd>");
    }
    put(&b, "<dt>TC002BOOT");
    tip(&b, "The boot partition on the USB drive. It holds the boot files, these switcher settings and the "
            "logs. Ready means the switcher can read and save to it.");
    put(&b, "</dt><dd><span class=\"c %s\">%s</span>", dir >= 0 ? "ok" : "wn", dir >= 0 ? "Ready" : "Unavailable");
    struct statvfs sv;
    if (dir >= 0 && !fstatvfs(dir, &sv)) {
        put(&b, " ");
        put_mb(&b, (unsigned long long)sv.f_bavail * sv.f_frsize / 1024);
        put(&b, " free");
    }
    put(&b, "</dd><dt>Boot mode");
    tip(&b, "What the clock starts at the next power-up. usb: an app from the USB drive. stock: Ulanzi's "
            "built-in software.");
    put(&b, "</dt><dd>%s</dd>", dir >= 0 ? mode : "Unavailable");
    if (pick >= 0) {
        put(&b, "<dt>Next USB app");
        tip(&b, "The app the clock starts the next time it boots from USB.");
        put(&b, "</dt><dd>%s</dd>", app_label(pick));
    }
    if (apps_known) {
        put(&b, "<dt>Last USB boot");
        tip(&b, "The app that actually ran on the last USB boot. It differs from the selection when an app "
                "failed to start and the clock went back.");
        put(&b, "</dt><dd>%s</dd>", app_label(apps.current));
    }
    put(&b, "<dt>Softboot failure");
    tip(&b, "A marker left when a USB boot failed its health check. Absent is normal; choosing a USB boot "
            "clears it.");
    put(&b, "</dt><dd><span class=\"c %s\">%s</span></dd></dl></section>", fail ? "wn" : "mu",
        fail ? "Present" : "Absent");
    static char portal[40960];
    struct buf pb = {portal, sizeof portal, 0, false};
    if (session)
        rootfs_section(&pb, dir, usb, usb ? session->token : NULL);
    put(&pb, "</main></div></html>");
    if (pb.bad || b.bad)
        message(fd, 503, "Page unavailable.\n");
    else {
        const char *const parts[] = {page_head, page, portal};
        reply_parts(fd, 200, "text/html; charset=utf-8", "", parts, 3);
    }
    switcher_wipe(page, b.len + 1);
    switcher_wipe(portal, pb.len + 1);
}
static bool handle(int fd, struct session *s) {
    struct request r = {0};
    char record[160] = {0};
    int dir = -1;
    bool reboot_after = false;

    int parsed = parse_request(fd, &r);
    if (parsed == -2) /* closed or silent before sending anything: no reply */
        goto out;
    if (parsed) {
        message(fd, 400, parsed == -3 ? "Request too large.\n" : "Invalid HTTP request.\n");
        goto out;
    }
    bool claim = !strcmp(r.path, "/claim"), login = !strcmp(r.path, "/login"),
         change = !strcmp(r.path, "/switch"), rootfs = !strcmp(r.path, "/rootfs"),
         lights = !strcmp(r.path, "/panel");
    bool post = claim || login || change || rootfs || lights;
    bool status = !strcmp(r.path, "/api/status");
    if (!post && !status && strcmp(r.path, "/") && strcmp(r.path, "/favicon.ico")) {
        message(fd, 404, "Unknown route.\n");
        goto out;
    }
    if (strcmp(r.method, post ? "POST" : "GET")) {
        reply(fd, 405, "text/plain", post ? "Allow: POST\r\n" : "Allow: GET\r\n",
              "Method not allowed.\n");
        goto out;
    }
    if (!strcmp(r.path, "/favicon.ico")) {
        reply(fd, 204, "text/plain", "", "");
        goto out;
    }
    struct form f = {0};
    if (post) {
        if (!origin_ok(&r)) {
            message(fd, 403, "Same-origin submission required.\n");
            goto out;
        }
        if (!form_content_type_ok(r.type) || parse_form(r.body, &f)) {
            message(fd, 400, "Invalid form.\n");
            goto out;
        }
    }
    dir = switcher_open(claim || change || rootfs);
    int auth = dir < 0 ? -1 : switcher_auth(dir, record);
    if (login && dir >= 0) {
        close(dir);
        dir = -1;
    }
    bool signed_in = auth == 1 && s->cookie[0] && s->expires > milliseconds() &&
                     !strcmp(s->record, record) && has_cookie(r.cookie, s->cookie);
    if (!post)
        status_page(fd, dir, auth, signed_in ? s : NULL, status);
    else if (auth < 0)
        message(fd, 503, "Credential storage unavailable.\n");
    else if (lights) {
        const char *why;
        int code;
        if (!signed_in || !f.token || strlen(f.token) != 64 || !switcher_ct_eq(f.token, s->token, 64))
            message(fd, 403, "Log in and submit the panel form.\n");
        else if (!usb_booted())
            message(fd, 409, "The panel control is available when booted from USB.\n");
        else if (!f.action || f.mode || f.app || f.password || f.confirm)
            message(fd, 400, "Unknown panel action.\n");
        else if ((code = panel_action(f.action, f.hours, &why)) != 200)
            message(fd, code, why);
        else
            reply(fd, 303, "text/plain", "Location: /\r\n", "Saved.\n");
    } else if (rootfs) {
        const char *why;
        int code;
        bool restart = f.action && !strcmp(f.action, "restart");
        if (!signed_in || !f.token || strlen(f.token) != 64 || !switcher_ct_eq(f.token, s->token, 64))
            message(fd, 403, "Log in and submit the root filesystem form.\n");
        else if (restart && (f.mode || f.app || f.password || f.confirm || f.hours))
            message(fd, 400, "Unknown root filesystem action.\n");
        else if (restart && switcher_replace_text(dir, "switcher.log", "restart\n"))
            message(fd, 503, "Could not save the request.\n");
        else if (restart) {
            close(dir);
            dir = -1;
            restart_page(fd, &r, "Restarting the clock.");
            reboot_after = true;
        } else if (!usb_booted())
            message(fd, 409, "Root filesystem controls are available when booted from USB.\n");
        else if (!f.action || f.mode || f.app || f.password || f.hours)
            message(fd, 400, "Unknown root filesystem action.\n");
        else if ((code = rootfs_action(dir, f.action, f.confirm, &why)) != 200)
            message(fd, code, why);
        else {
            close(dir);
            dir = -1;
            restart_page(fd, &r, "Saved. Restarting the clock to apply it.");
            reboot_after = true;
        }
    } else if (change) {
        if (!signed_in || !f.token || strlen(f.token) != 64 ||
            !switcher_ct_eq(f.token, s->token, 64))
            message(fd, 403, "Log in and submit the switch form.\n");
        else if (f.action || f.confirm || f.hours || !f.mode || (strcmp(f.mode, "stock") && strcmp(f.mode, "usb")) ||
                 (f.app && !strcmp(f.mode, "stock")))
            message(fd, 400, "Unknown boot mode.\n");
        else if (f.app && !switcher_app_allowed(dir, f.app))
            message(fd, 400, "Unknown or unavailable USB app.\n");
        else if (switcher_commit_mode(dir, f.mode, f.app))
            message(fd, 503, "Could not save boot mode.\n");
        else {
            close(dir);
            dir = -1;
            restart_page(fd, &r, "Boot mode saved. Restarting the clock.");
            reboot_after = true;
        }
    } else if (!f.password || !*f.password || strlen(f.password) > 128)
        message(fd, 400, "Invalid password length.\n");
    else if (claim && auth != 0)
        message(fd, 409, "Clock already claimed.\n");
    else if (claim && switcher_set(dir, f.password))
        message(fd, 503, "Could not save credential.\n");
    else if (claim)
        reply(fd, 303, "text/plain", "Location: /\r\n", "Password saved.\n");
    else if (auth != 1 || !switcher_verify(record, f.password))
        message(fd, 403, "Login failed.\n");
    else {
        struct session next = {0};
        if (switcher_random_hex(next.cookie, 32) || switcher_random_hex(next.token, 32)) {
            switcher_wipe(&next, sizeof next);
            message(fd, 503, "Session unavailable.\n");
        } else {
            strcpy(next.record, record);
            next.expires = milliseconds() + SESSION_SECONDS * 1000;
            *s = next;
            switcher_wipe(&next, sizeof next);
            char extra[180];
            snprintf(extra, sizeof extra,
                     "Set-Cookie: tc002=%s; HttpOnly; SameSite=Strict; Path=/\r\nLocation: /\r\n",
                     s->cookie);
            reply(fd, 303, "text/plain", extra, "Logged in.\n");
            switcher_wipe(extra, sizeof extra);
        }
    }
out:
    if (dir >= 0)
        close(dir);
    switcher_wipe(r.bytes, sizeof r.bytes);
    switcher_wipe(record, sizeof record);
    return reboot_after;
}
int switcher_web(int port, int ready_fd) {
    stopping = 0;
    struct sigaction sa = {.sa_handler = stop};
    sigemptyset(&sa.sa_mask);
    sigaction(SIGTERM, &sa, NULL);
    sigaction(SIGINT, &sa, NULL);
    signal(SIGPIPE, SIG_IGN);
    int server = socket(AF_INET, SOCK_STREAM | SOCK_CLOEXEC, 0);
    if (server < 0)
        return 1;
    int yes = 1;
    setsockopt(server, SOL_SOCKET, SO_REUSEADDR, &yes, sizeof yes);
    struct sockaddr_in addr = {.sin_family = AF_INET,
                               .sin_port = htons((unsigned short)port),
                               .sin_addr = {.s_addr = htonl(INADDR_ANY)}};
    while (bind(server, (struct sockaddr *)&addr, sizeof addr)) {
        int e = errno;
        if (e == EADDRINUSE) {
            close(server);
            return 0;
        }
        if ((e != EADDRNOTAVAIL && e != ENETDOWN) || stopping) {
            close(server);
            return 1;
        }
        sleep(1);
    }
    if (listen(server, 8)) {
        close(server);
        return 1;
    }
    if (ready_fd >= 0) {
        int ok = write(ready_fd, "R", 1) == 1;
        close(ready_fd);
        if (!ok) {
            close(server);
            return 1;
        }
    }
    struct session session = {0};
    int pending[PENDING], waiting = 0;
    long long since[PENDING];
    while (!stopping) {
        if (panel.count && panel.until && milliseconds() > panel.until)
            panel_resume();
        struct pollfd p[1 + PENDING] = {{.fd = server, .events = POLLIN}};
        for (int i = 0; i < waiting; i++)
            p[1 + i] = (struct pollfd){.fd = pending[i], .events = POLLIN};
        int polled = waiting, available = poll(p, 1 + (nfds_t)polled, 250);
        if (available < 0 && errno != EINTR) {
            for (int i = 0; i < waiting; i++)
                close(pending[i]);
            panel_resume();
            close(server);
            return 1;
        }
        if (stopping)
            break;
        long long now = milliseconds();
        if (available > 0 && (p[0].revents & POLLIN)) {
            int client = accept(server, NULL, NULL);
            if (client >= 0) {
                if (waiting == PENDING) { /* full: drop the oldest silent one */
                    close(pending[0]);
                    memmove(pending, pending + 1, sizeof pending[0] * (PENDING - 1));
                    memmove(since, since + 1, sizeof since[0] * (PENDING - 1));
                    waiting--, polled--;
                }
                pending[waiting] = client;
                since[waiting++] = now;
            }
        }
        /* Highest index first, so removing one never moves an unvisited entry. */
        for (int i = polled - 1; i >= 0; i--) {
            bool ready = available > 0 && p[1 + i].revents;
            if (!ready && now - since[i] < IDLE_MS)
                continue;
            int client = pending[i];
            memmove(pending + i, pending + i + 1, sizeof pending[0] * (size_t)(waiting - i - 1));
            memmove(since + i, since + i + 1, sizeof since[0] * (size_t)(waiting - i - 1));
            waiting--;
            if (!ready) {
                close(client);
                continue;
            }
            struct timeval timeout = {.tv_sec = 3};
            setsockopt(client, SOL_SOCKET, SO_SNDTIMEO, &timeout, sizeof timeout);
            setsockopt(client, SOL_SOCKET, SO_RCVTIMEO, &timeout, sizeof timeout);
            bool reboot_after = handle(client, &session);
            close(client);
#ifdef TC002_SWITCHER_TEST
            const char *disabled = getenv("TC002_WEB_NO_REBOOT");
            if (reboot_after && disabled && !strcmp(disabled, "1")) {
                fputs("TEST_REBOOT_SKIPPED\n", stderr);
                fflush(stderr);
                continue;
            }
#endif
            if (reboot_after) {
                usleep(500000);
                (void)mount(NULL, "/mnt/usb1", NULL, MS_REMOUNT | MS_RDONLY, NULL);
                sync();
                if (reboot(RB_AUTOBOOT) != 0)
                    execl("/bin/reboot", "reboot", (char *)NULL);
            }
        }
    }
    for (int i = 0; i < waiting; i++)
        close(pending[i]);
    panel_resume();
    close(server);
    return 0;
}
#else
int switcher_web(int port, int ready_fd) {
    (void)port;
    (void)ready_fd;
    return 1;
}
#endif
