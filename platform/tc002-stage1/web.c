#define _GNU_SOURCE
#include "switcher.h"
#ifdef __linux__
#include <arpa/inet.h>
#include <ctype.h>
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
#include <sys/time.h>
#include <sys/utsname.h>
#include <time.h>
#include <unistd.h>

enum { REQUEST_LIMIT = 4096, SESSION_SECONDS = 3600 };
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
            return -1;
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
                return -1;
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
static void reply(int fd, int code, const char *type, const char *extra, const char *body) {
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
             code, reason, type, strlen(body), extra);
    send_all(fd, headers);
    send_all(fd, body);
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
    char *password, *token, *mode, *app;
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
    bool usb = !access("/etc/usb-booted", F_OK);
    const char *running = usb ? "usb" : "stock",
               *mode = dir >= 0 && switcher_mode(dir) ? "stock" : "usb";
    bool fail = dir >= 0 && !faccessat(dir, "softboot.fail", F_OK, 0);
    struct switcher_apps apps = {0, -1, -1};
    bool apps_known = dir >= 0 && switcher_read_apps(dir, &apps) == 0;
    int pick = dir >= 0 ? switcher_read_app(dir) : -1;
    bool choose = apps_known && (apps.available & ~(1u << SWITCHER_APP_STOCK));
    char page[6144];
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
        return;
    }
    char form[1600];
    struct buf fb = {form, sizeof form, 0, false};
    if (apps_known && apps.reverted >= 0)
        put(&fb, "<p><strong>%s did not start correctly last time; the clock went back to %s.</strong></p>",
            app_label(apps.reverted), app_label(apps.current));
    if (session && choose) {
        static const char head[] = "<form method=\"POST\" action=\"/switch\" style=\"display:inline\">"
                                   "<input type=\"hidden\" name=\"token\" value=\"%s\">";
        put(&fb, head, session->token);
        put(&fb, "<button name=\"mode\" value=\"stock\">Boot stock</button></form>");
        for (int i = 0; i < SWITCHER_APP_COUNT; i++) {
            if (i == SWITCHER_APP_STOCK || !(apps.available & (1u << i)))
                continue;
            put(&fb, " ");
            put(&fb, head, session->token);
            put(&fb,
                "<input type=\"hidden\" name=\"mode\" value=\"usb\"><button name=\"app\" "
                "value=\"%s\">Boot USB &middot; %s</button></form>",
                switcher_app_name(i), app_label(i));
        }
    } else if (session)
        put(&fb,
            "<form method=\"POST\" action=\"/switch\"><input type=\"hidden\" name=\"token\" "
            "value=\"%s\">"
            "<button name=\"mode\" value=\"usb\">Boot USB</button> <button name=\"mode\" "
            "value=\"stock\">Boot stock</button></form>",
            session->token);
    else if (auth < 0)
        put(&fb, "<p>Credential storage unavailable. Check TC002BOOT.</p>");
    else
        put(&fb,
            "<form method=\"POST\" action=\"/%s\"><label>%s <input name=\"password\" "
            "type=\"password\" "
            "required autocomplete=\"%s-password\"></label> <button>%s</button></form>",
            auth ? "login" : "claim", auth ? "Password" : "Create a password",
            auth ? "current" : "new", auth ? "Log in" : "Claim clock");
    char usb_app[96] = "";
    if (pick >= 0 || apps_known)
        snprintf(usb_app, sizeof usb_app, "<dt>USB app</dt><dd>%s%s%s%s</dd>",
                 pick >= 0 ? "Selected: " : "", pick >= 0 ? app_label(pick) : "",
                 pick >= 0 && apps_known ? "; last USB boot: " : apps_known ? "Last USB boot: " : "",
                 apps_known ? app_label(apps.current) : "");
    put(&b,
             "<!doctype html><html lang=\"en\"><meta charset=\"utf-8\"><meta name=\"viewport\" "
             "content=\"width=device-width,initial-scale=1\">"
             "<title>TC002 boot switcher</title><style>:root{color-scheme:dark}body{font:1rem/1.55 "
             "system-ui;background:#171b20;color:#e5edf0;"
             "max-width:38rem;margin:3rem auto;padding:0 1rem}dt{font-weight:bold}dd{margin:0 0 "
             ".6rem}input,button{font:inherit;padding:.45rem}</style>"
             "<h1>TC002 boot "
             "switcher</h1><dl><dt>Running</dt><dd>%s</dd><dt>Kernel</dt><dd>%s</dd><dt>Uptime</"
             "dt><dd>%ld seconds</dd>"
             "<dt>Memory</dt><dd>%ld kB available of %ld "
             "kB</dd><dt>TC002BOOT</dt><dd>%s</dd><dt>Boot mode</dt><dd>%s</dd>"
             "<dt>Softboot failure marker</dt><dd>%s</dd>%s</dl>%s</html>",
             usb ? "USB Custom 4.9.84 (AWTRIX NG)" : "Stock Ulanzi NOR (#1624)", kernel, uptime,
             avail, total, dir >= 0 ? "Ready" : "Unavailable", dir >= 0 ? mode : "Unavailable",
             fail ? "Present" : "Absent", usb_app, form);
    if (fb.bad || b.bad)
        message(fd, 503, "Page unavailable.\n");
    else
        reply(fd, 200, "text/html; charset=utf-8", "", page);
    switcher_wipe(form, sizeof form);
    switcher_wipe(page, sizeof page);
}
static bool handle(int fd, struct session *s) {
    struct request r = {0};
    char record[160] = {0};
    int dir = -1;
    bool reboot_after = false;

    if (parse_request(fd, &r)) {
        message(fd, 400, "Invalid HTTP request.\n");
        goto out;
    }
    bool claim = !strcmp(r.path, "/claim"), login = !strcmp(r.path, "/login"),
         change = !strcmp(r.path, "/switch");
    bool post = claim || login || change;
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
    dir = switcher_open(claim || change);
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
    else if (change) {
        if (!signed_in || !f.token || strlen(f.token) != 64 ||
            !switcher_ct_eq(f.token, s->token, 64))
            message(fd, 403, "Log in and submit the switch form.\n");
        else if (!f.mode || (strcmp(f.mode, "stock") && strcmp(f.mode, "usb")) ||
                 (f.app && !strcmp(f.mode, "stock")))
            message(fd, 400, "Unknown boot mode.\n");
        else if (f.app && !switcher_app_allowed(dir, f.app))
            message(fd, 400, "Unknown or unavailable USB app.\n");
        else if (switcher_commit_mode(dir, f.mode, f.app))
            message(fd, 503, "Could not save boot mode.\n");
        else {
            close(dir);
            dir = -1;
            if (r.accept && strstr(r.accept, "application/json"))
                reply(fd, 200, "application/json", "", "{\"rebooting\":true}\n");
            else
                reply(fd, 200, "text/html; charset=utf-8", "",
                      "<!doctype html><meta http-equiv=\"refresh\" content=\"15;url=/\"><p>Boot "
                      "mode saved. Restarting the clock.</p>");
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
    while (!stopping) {
        struct pollfd p = {.fd = server, .events = POLLIN};
        int available = poll(&p, 1, 250);
        if (available < 0 && errno != EINTR) {
            close(server);
            return 1;
        }
        if (available <= 0 || stopping)
            continue;
        int client = accept(server, NULL, NULL);
        if (client < 0)
            continue;
        struct timeval timeout = {.tv_sec = 3};
        setsockopt(client, SOL_SOCKET, SO_SNDTIMEO, &timeout, sizeof timeout);
        setsockopt(client, SOL_SOCKET, SO_RCVTIMEO, &timeout, sizeof timeout);
        bool reboot_after = handle(client, &session);
        close(client);
        if (reboot_after) {
#ifdef TC002_SWITCHER_TEST
            const char *disabled = getenv("TC002_WEB_NO_REBOOT");
            if (disabled && !strcmp(disabled, "1")) {
                fputs("TEST_REBOOT_SKIPPED\n", stderr);
                continue;
            }
#endif
            usleep(500000);
            (void)mount(NULL, "/mnt/usb1", NULL, MS_REMOUNT | MS_RDONLY, NULL);
            sync();
            if (reboot(RB_AUTOBOOT) != 0)
                execl("/bin/reboot", "reboot", (char *)NULL);
        }
    }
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
