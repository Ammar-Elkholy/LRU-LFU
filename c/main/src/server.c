/* server.c - poll() loop, client connections, and command handling.
 *
 * Reading order: server_run() -> client_read() -> handle_line() -> reply_*().
 */
#include "server.h"

#include <errno.h>
#include <fcntl.h>
#include <poll.h>
#include <signal.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <unistd.h>

#include "backend.h"
#include "log.h"
#include "protocol.h"

#define MAX_CLIENTS   64
#define LINE_BUF_SIZE 2048           /* longest line we accept from a client */

typedef struct {
    int    fd;                       /* -1 means this slot is free */
    char   buf[LINE_BUF_SIZE];       /* bytes received but not yet a full line */
    size_t len;
    int    subscribed;               /* 1 = also receives "EVT ..." lines */
} Client;

struct Server {
    int                    listen_fd;
    char                   path[sizeof(((struct sockaddr_un *)0)->sun_path)];
    Cache                 *cache;
    Client                 clients[MAX_CLIENTS];
    volatile sig_atomic_t  stop;
    volatile sig_atomic_t  log_stats;
};

/* ------------------------------------------------------------------------
 * Sending data
 * ---------------------------------------------------------------------- */

/* Send all of data to the client. Sockets are non-blocking, so if the client
 * is not reading we wait a little, then give up. Returns 0 ok, -1 failed
 * (the caller then drops the client). */
static int send_all(int fd, const char *data, size_t len)
{
    size_t sent = 0;
    int tries = 0;
    while (sent < len) {
        ssize_t n = send(fd, data + sent, len - sent, 0);
        if (n > 0) {
            sent += (size_t)n;
            continue;
        }
        if (n < 0 && errno == EINTR)
            continue;
        if (n < 0 && errno == EAGAIN && tries++ < 5) {
            struct pollfd p = { .fd = fd, .events = POLLOUT };
            poll(&p, 1, 100);        /* wait up to 100 ms for room */
            continue;
        }
        return -1;
    }
    return 0;
}

static void client_close(Client *c)
{
    if (c->fd >= 0)
        close(c->fd);
    c->fd = -1;
    c->len = 0;
    c->subscribed = 0;
}

/* Send one line (a '\n' is added). Drops the client if it cannot be reached. */
static void reply(Client *c, const char *fmt, ...)
{
    char line[LINE_BUF_SIZE + 128];
    va_list args;
    va_start(args, fmt);
    int n = vsnprintf(line, sizeof line - 1, fmt, args);
    va_end(args);
    if (n < 0)
        return;
    if ((size_t)n > sizeof line - 2)
        n = (int)sizeof line - 2;
    line[n++] = '\n';

    if (send_all(c->fd, line, (size_t)n) != 0)
        client_close(c);
}

/* ------------------------------------------------------------------------
 * Cache events -> subscribers (this is what feeds the visualizer)
 * ---------------------------------------------------------------------- */

static void on_cache_event(EventType type, const char *key, void *ctx)
{
    static const char *names[] = { "hit", "miss", "insert", "update", "evict", "delete" };
    Server *s = ctx;
    for (int i = 0; i < MAX_CLIENTS; i++)
        if (s->clients[i].fd >= 0 && s->clients[i].subscribed)
            reply(&s->clients[i], "EVT %s %s", names[type], key);
}

/* ------------------------------------------------------------------------
 * Command handling
 * ---------------------------------------------------------------------- */

/* Collects the output of cache_dump into one growing string. */
typedef struct {
    char  *text;
    size_t len;
    size_t cap;
} DumpBuf;

static void dump_append(const char *key, unsigned freq, void *ctx)
{
    DumpBuf *d = ctx;
    char item[MAX_KEY_LEN + 16];
    int n = snprintf(item, sizeof item, "%s%s:%u", d->len ? " " : "", key, freq);
    if (d->len + (size_t)n + 1 > d->cap) {
        size_t new_cap = (d->len + (size_t)n + 1) * 2;
        char *bigger = realloc(d->text, new_cap);
        if (!bigger)
            return;                  /* out of memory: reply will just be shorter */
        d->text = bigger;
        d->cap = new_cap;
    }
    memcpy(d->text + d->len, item, (size_t)n + 1);
    d->len += (size_t)n;
}

static void cmd_get(Server *s, Client *c, const Command *cmd)
{
    const char *value = cache_get(s->cache, cmd->key);
    if (value) {
        reply(c, "HIT %s", value);
        return;
    }
    /* Miss: read-through. Fetch from the (pretend) backend and remember it. */
    char fetched[MAX_VALUE_LEN + 1];
    backend_fetch(cmd->key, fetched, sizeof fetched);
    cache_set(s->cache, cmd->key, fetched);
    reply(c, "MISS %s", fetched);
}

static void cmd_stats(Server *s, Client *c)
{
    CacheStats st = cache_stats(s->cache);
    reply(c, "hits=%lu misses=%lu evictions=%lu size=%zu/%zu policy=%s saved_ms=%lu",
          st.hits, st.misses, st.evictions,
          cache_size(s->cache), cache_capacity(s->cache),
          cache_policy_name(s->cache), st.hits * BACKEND_LATENCY_MS);
}

static void cmd_dump(Server *s, Client *c)
{
    DumpBuf d = { NULL, 0, 0 };
    cache_dump(s->cache, dump_append, &d);
    reply(c, "%s", d.text ? d.text : "");
    free(d.text);
}

static void handle_line(Server *s, Client *c, const char *line)
{
    Command cmd;
    protocol_parse(line, &cmd);

    switch (cmd.type) {
    case CMD_GET:       cmd_get(s, c, &cmd); break;
    case CMD_SET:
        if (cache_set(s->cache, cmd.key, cmd.value) == 0) reply(c, "OK");
        else                                               reply(c, "ERR out of memory");
        break;
    case CMD_DEL:       reply(c, cache_delete(s->cache, cmd.key) ? "OK" : "NOTFOUND"); break;
    case CMD_STATS:     cmd_stats(s, c); break;
    case CMD_DUMP:      cmd_dump(s, c); break;
    case CMD_SUBSCRIBE: c->subscribed = 1; reply(c, "OK"); break;
    case CMD_QUIT:      reply(c, "OK"); client_close(c); break;
    case CMD_BAD:       reply(c, "ERR %s", cmd.error); break;
    }
}

/* ------------------------------------------------------------------------
 * Reading from clients
 * ---------------------------------------------------------------------- */

/* Pull complete lines out of the client's buffer and handle each one. */
static void process_buffer(Server *s, Client *c)
{
    for (;;) {
        char *newline = memchr(c->buf, '\n', c->len);
        if (!newline)
            break;
        *newline = '\0';
        handle_line(s, c, c->buf);
        if (c->fd < 0)
            return;                  /* handler closed the client */

        size_t used = (size_t)(newline - c->buf) + 1;
        memmove(c->buf, c->buf + used, c->len - used);
        c->len -= used;
    }

    if (c->len == sizeof c->buf) {   /* buffer full and still no newline */
        reply(c, "ERR line too long");
        client_close(c);
    }
}

static void client_read(Server *s, Client *c)
{
    ssize_t n = recv(c->fd, c->buf + c->len, sizeof c->buf - c->len, 0);
    if (n == 0) {                    /* client hung up */
        client_close(c);
        return;
    }
    if (n < 0) {
        if (errno != EAGAIN && errno != EINTR)
            client_close(c);
        return;
    }
    c->len += (size_t)n;
    process_buffer(s, c);
}

static void accept_client(Server *s)
{
    int fd = accept(s->listen_fd, NULL, NULL);
    if (fd < 0)
        return;

    fcntl(fd, F_SETFL, fcntl(fd, F_GETFL) | O_NONBLOCK);

    for (int i = 0; i < MAX_CLIENTS; i++) {
        if (s->clients[i].fd < 0) {
            s->clients[i].fd = fd;
            s->clients[i].len = 0;
            s->clients[i].subscribed = 0;
            return;
        }
    }
    const char *msg = "ERR too many clients\n";   /* no free slot */
    send(fd, msg, strlen(msg), 0);
    close(fd);
}

/* ------------------------------------------------------------------------
 * Setup, main loop, teardown
 * ---------------------------------------------------------------------- */

/* Is a daemon already answering on this socket path? */
static int socket_in_use(const char *path)
{
    struct sockaddr_un addr = { .sun_family = AF_UNIX };
    strncpy(addr.sun_path, path, sizeof addr.sun_path - 1);
    int fd = socket(AF_UNIX, SOCK_STREAM, 0);
    if (fd < 0)
        return 0;
    int in_use = connect(fd, (struct sockaddr *)&addr, sizeof addr) == 0;
    close(fd);
    return in_use;
}

Server *server_create(const char *socket_path, Cache *cache)
{
    struct sockaddr_un addr = { .sun_family = AF_UNIX };
    if (strlen(socket_path) >= sizeof addr.sun_path) {
        fprintf(stderr, "socket path too long: %s\n", socket_path);
        return NULL;
    }
    strcpy(addr.sun_path, socket_path);

    if (socket_in_use(socket_path)) {
        fprintf(stderr, "another daemon is already listening on %s\n", socket_path);
        return NULL;
    }
    unlink(socket_path);             /* remove a stale file left by a crashed daemon */

    Server *s = calloc(1, sizeof *s);
    if (!s)
        return NULL;
    strcpy(s->path, socket_path);
    s->cache = cache;
    for (int i = 0; i < MAX_CLIENTS; i++)
        s->clients[i].fd = -1;

    s->listen_fd = socket(AF_UNIX, SOCK_STREAM, 0);
    if (s->listen_fd < 0 ||
        bind(s->listen_fd, (struct sockaddr *)&addr, sizeof addr) != 0 ||
        listen(s->listen_fd, 16) != 0) {
        perror("cannot listen");
        if (s->listen_fd >= 0)
            close(s->listen_fd);
        free(s);
        return NULL;
    }

    signal(SIGPIPE, SIG_IGN);        /* a client vanishing must not kill the daemon */
    cache_set_listener(cache, on_cache_event, s);
    return s;
}

int server_run(Server *s)
{
    while (!s->stop) {
        if (s->log_stats) {
            s->log_stats = 0;
            CacheStats st = cache_stats(s->cache);
            log_msg("stats hits=%lu misses=%lu evictions=%lu size=%zu/%zu policy=%s",
                    st.hits, st.misses, st.evictions, cache_size(s->cache),
                    cache_capacity(s->cache), cache_policy_name(s->cache));
        }

        /* Slot 0 is the listening socket; the rest are connected clients. */
        struct pollfd fds[MAX_CLIENTS + 1];
        int owner[MAX_CLIENTS + 1];               /* which client each pollfd belongs to */
        int nfds = 0;
        fds[nfds] = (struct pollfd){ .fd = s->listen_fd, .events = POLLIN };
        owner[nfds++] = -1;
        for (int i = 0; i < MAX_CLIENTS; i++) {
            if (s->clients[i].fd >= 0) {
                fds[nfds] = (struct pollfd){ .fd = s->clients[i].fd, .events = POLLIN };
                owner[nfds++] = i;
            }
        }

        /* Wake up at least twice a second so we notice server_stop(). */
        int ready = poll(fds, (nfds_t)nfds, 500);
        if (ready <= 0)
            continue;                              /* timeout or signal: loop and re-check flags */

        for (int k = 0; k < nfds; k++) {
            if (!fds[k].revents)
                continue;
            if (owner[k] < 0)
                accept_client(s);
            else if (s->clients[owner[k]].fd == fds[k].fd)   /* skip if closed meanwhile */
                client_read(s, &s->clients[owner[k]]);
        }
    }
    return 0;
}

void server_stop(Server *s)               { s->stop = 1; }
void server_request_stats_log(Server *s)  { s->log_stats = 1; }

void server_destroy(Server *s)
{
    if (!s)
        return;
    cache_set_listener(s->cache, NULL, NULL);
    for (int i = 0; i < MAX_CLIENTS; i++)
        client_close(&s->clients[i]);
    close(s->listen_fd);
    unlink(s->path);
    free(s);
}
