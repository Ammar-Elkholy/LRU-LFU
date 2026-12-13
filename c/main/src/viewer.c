/* viewer.c - live ncurses dashboard for one or two cache daemons.
 *
 *   viewer --socket PATH [--socket PATH2] [--pattern zipf] [--keys 60]
 *          [--rate 10] [--slow] [--stopped]          (press h inside for help)
 *
 * The viewer is a CLIENT of the daemons: it needs nothing from them that
 * cachectl does not also use. It does three jobs:
 *   1. SHOW   - draws the cache slots, counters and a story of each request.
 *   2. DRIVE  - generates traffic (workload.c) and sends the same GETs to every
 *               daemon, so two policies can be compared on identical requests.
 *   3. EXPLAIN- says WHY a key was evicted, what the next victim is, who is winning.
 *
 * Connections (two per daemon):
 *   - EVENT connection: sends SUBSCRIBE, then receives "EVT hit key5" lines.
 *   - CONTROL connection: sends GET / STATS / DUMP / DEL and reads the reply.
 *
 * Slow motion: events are not shown at once. They wait in a queue and are
 * shown one per step, and the slot boxes are only refreshed when the queue is
 * empty - so you see "evict" (box still there, flashing red) BEFORE "insert".
 *
 * Reading order: main() -> handle_events() / refresh_panel() -> apply_event()
 *                -> traffic_tick() / slow_motion_step() -> draw_panel().
 */
#include <errno.h>
#include <fcntl.h>
#include <ncurses.h>
#include <poll.h>
#include <signal.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>
#include <sys/socket.h>
#include <sys/time.h>
#include <sys/un.h>
#include <time.h>
#include <unistd.h>

#include "workload.h"

#define MAX_PANELS    2
#define MAX_SLOTS     128         /* most cache slots we can draw */
#define LOG_LINES     64          /* event log lines remembered per panel */
#define HISTORY       80          /* hit-rate samples remembered per panel */
#define NAME_MAX_LEN  64
#define FLOW_LINES    3           /* lines in the "last request" story */
#define QUEUE_LEN     64          /* events that can wait in slow motion */
#define REFRESH_MS    100         /* how often STATS/DUMP are polled and the screen redrawn */
#define BOTTOM_ROWS   4           /* banner, message, status, key help */
#define KEY_MAX_SHOWN 12          /* longest key name drawn in a slot box */
#define BACKEND_MS    50          /* matches BACKEND_LATENCY_MS in backend.h */
#define HELP_PAGES    2
#define COUNT(a)      ((int)(sizeof(a) / sizeof((a)[0])))

enum { C_HIT = 1, C_MISS, C_INSERT, C_EVICT, C_DELETE, C_UPDATE, C_DIM };

/* Values the + - [ ] keys step through. */
static const double RATES[]      = { 0.5, 1, 2, 5, 10, 20, 50, 100, 200 };   /* requests per second */
static const double SLOW_STEPS[] = { 200, 400, 800, 1200, 2000 };           /* ms per slow-motion step */
static const double KEY_COUNTS[] = { 10, 20, 30, 40, 60, 100, 200, 500 };   /* distinct keys in the traffic */

typedef struct { char key[NAME_MAX_LEN + 1]; unsigned freq; } Slot;
typedef struct { char text[160]; int color; } Line;
typedef struct { char type[16]; char key[NAME_MAX_LEN + 1]; } Event;
typedef struct { unsigned long hits, misses, evictions, saved_ms; } Counters;

typedef struct {
    const char *path;
    int         event_fd, ctl_fd;            /* -1 when not connected */
    time_t      last_connect_try;
    char        evbuf[4096];                 /* partial event line(s) */
    size_t      evlen;

    Counters    raw, base;                   /* from STATS; base = values at the last reset */
    size_t      size, capacity;
    char        policy[8];

    Slot        slots[MAX_SLOTS];            /* from DUMP: next victim first */
    int         nslots;
    int         key_w, count_digits;         /* widest key / count seen: keeps the boxes from jittering */

    Line        log[LOG_LINES];              /* event log, ring buffer */
    int         log_count;                   /* total lines ever added */
    Line        flow[FLOW_LINES];            /* story of the latest request */
    int         nflow;
    int         pending;                     /* 1 = a miss was seen, 2 = an evict was seen; insert not yet */

    Event       queue[QUEUE_LEN];            /* slow motion: events waiting to be shown */
    int         qlen;

    char        hl_key[NAME_MAX_LEN + 1];    /* key to flash in the slot grid */
    int         hl_color;
    long long   hl_at;

    double      history[HISTORY];            /* hit-rate trend */
    int         hist_len;
    unsigned long prev_hits, prev_misses;
} Panel;

typedef struct {
    Panel     panels[MAX_PANELS];
    int       npanels;

    Workload *workload;                      /* where the requests come from */
    Pattern   pattern;
    long      keys;
    double    rate;                          /* requests per second */
    double    credit;                        /* fraction of a request "owed" between ticks */
    unsigned long sent;

    int       running;                       /* traffic on/off */
    int       slow;                          /* slow motion on/off */
    double    slow_ms;
    long long slow_due;                      /* when slow motion may do its next thing */

    int       target;                        /* manual commands go to: 0 both, 1 left, 2 right */
    int       help_page;                     /* 0 = closed */
    int       typing;                        /* typing a command after ':' */
    char      input[128];
    int       input_len;
    int       discarding;                    /* ignore events (used while resetting) */
    Line      message;                       /* one-line feedback to the user */
} App;

static volatile sig_atomic_t g_quit;
static void on_signal(int sig) { (void)sig; g_quit = 1; }

static long long now_ms(void)
{
    struct timeval tv;
    gettimeofday(&tv, NULL);
    return (long long)tv.tv_sec * 1000 + tv.tv_usec / 1000;
}

static int is_lfu(const Panel *p) { return strcmp(p->policy, "lfu") == 0; }

static const char *policy_label(const Panel *p)
{
    if (strcmp(p->policy, "lru") == 0) return "LRU";
    if (is_lfu(p))                     return "LFU";
    return "cache";
}

static void msg(App *a, int color, const char *fmt, ...)
{
    va_list args;
    va_start(args, fmt);
    vsnprintf(a->message.text, sizeof a->message.text, fmt, args);
    va_end(args);
    a->message.color = color;
}

/* Move through a sorted table: dir > 0 = next bigger value, dir < 0 = next smaller. */
static double step_in(const double *table, int n, double cur, int dir)
{
    if (dir > 0) {
        for (int i = 0; i < n; i++)
            if (table[i] > cur) return table[i];
        return table[n - 1];
    }
    for (int i = n - 1; i >= 0; i--)
        if (table[i] < cur) return table[i];
    return table[0];
}

/* ------------------------------------------------------------------------
 * Connecting
 * ---------------------------------------------------------------------- */

static int connect_to(const char *path)
{
    struct sockaddr_un addr = { .sun_family = AF_UNIX };
    if (strlen(path) >= sizeof addr.sun_path)
        return -1;
    strcpy(addr.sun_path, path);
    int fd = socket(AF_UNIX, SOCK_STREAM, 0);
    if (fd < 0)
        return -1;
    if (connect(fd, (struct sockaddr *)&addr, sizeof addr) != 0) {
        close(fd);
        return -1;
    }
    return fd;
}

/* Read one reply line from a blocking-with-timeout socket. 0 = ok, -1 = failed. */
static int read_reply(int fd, char *buf, size_t size)
{
    size_t got = 0;
    while (got + 1 < size) {
        ssize_t n = read(fd, buf + got, size - 1 - got);
        if (n <= 0)
            return -1;
        got += (size_t)n;
        char *nl = memchr(buf, '\n', got);
        if (nl) {
            *nl = '\0';
            return 0;
        }
    }
    return -1;
}

static void panel_disconnect(Panel *p)
{
    if (p->event_fd >= 0) close(p->event_fd);
    if (p->ctl_fd >= 0)   close(p->ctl_fd);
    p->event_fd = p->ctl_fd = -1;
    p->evlen = 0;
}

static void panel_try_connect(Panel *p)
{
    time_t now = time(NULL);
    if (now == p->last_connect_try)
        return;                                   /* at most one attempt per second */
    p->last_connect_try = now;

    int ev = connect_to(p->path);
    int ctl = connect_to(p->path);
    char reply[64];
    if (ev < 0 || ctl < 0 || write(ev, "SUBSCRIBE\n", 10) != 10 || read_reply(ev, reply, sizeof reply) != 0) {
        if (ev >= 0)  close(ev);
        if (ctl >= 0) close(ctl);
        return;
    }
    struct timeval timeout = { 0, 300000 };       /* control replies must arrive within 300 ms */
    setsockopt(ctl, SOL_SOCKET, SO_RCVTIMEO, &timeout, sizeof timeout);
    fcntl(ev, F_SETFL, O_NONBLOCK);               /* event reads must never block the screen */
    p->event_fd = ev;
    p->ctl_fd = ctl;
}

/* Send one command line (ending in \n) on the control connection and read the reply. */
static int send_line(Panel *p, const char *cmd, char *reply, size_t size)
{
    if (p->ctl_fd < 0)
        return -1;
    if (write(p->ctl_fd, cmd, strlen(cmd)) < 0 || read_reply(p->ctl_fd, reply, size) != 0) {
        panel_disconnect(p);                      /* daemon went away */
        return -1;
    }
    return 0;
}

/* ------------------------------------------------------------------------
 * Telling the story: what each event means, and WHY it happened
 * ---------------------------------------------------------------------- */

static void log_add(Panel *p, int color, const char *fmt, ...)
{
    Line *l = &p->log[p->log_count % LOG_LINES];
    va_list args;
    va_start(args, fmt);
    vsnprintf(l->text, sizeof l->text, fmt, args);
    va_end(args);
    l->color = color;
    p->log_count++;
}

static void flow_add(Panel *p, int color, const char *fmt, ...)
{
    if (p->nflow >= FLOW_LINES)
        return;
    Line *l = &p->flow[p->nflow++];
    va_list args;
    va_start(args, fmt);
    vsnprintf(l->text, sizeof l->text, fmt, args);
    va_end(args);
    l->color = color;
}

/* A new request begins: forget the previous story. (Used as flow_add + a reset.) */
#define flow_start(p, color, ...) do { (p)->nflow = 0; (p)->pending = 0; flow_add((p), (color), __VA_ARGS__); } while (0)

static void highlight(Panel *p, const char *key, int color)
{
    snprintf(p->hl_key, sizeof p->hl_key, "%s", key);
    p->hl_color = color;
    p->hl_at = now_ms();
}

static const Slot *find_slot(const Panel *p, const char *key)
{
    for (int i = 0; i < p->nslots; i++)
        if (strcmp(p->slots[i].key, key) == 0)
            return &p->slots[i];
    return NULL;
}

/* Show one event. `p->slots` still describes the cache from just BEFORE the
 * event (in slow motion exactly, otherwise within ~100 ms), which is how we can
 * say "x3 -> x4" or "evicted because it had the fewest uses". */
static void apply_event(Panel *p, const char *type, const char *key)
{
    const Slot *slot = find_slot(p, key);
    int lfu = is_lfu(p);

    if (strcmp(type, "hit") == 0) {
        log_add(p, C_HIT, "HIT     %s", key);
        flow_start(p, C_HIT, "GET %s: HIT - found in the cache, no backend trip", key);
        if (lfu && slot) flow_add(p, C_HIT, "its use count goes x%u -> x%u", slot->freq, slot->freq + 1);
        else if (!lfu)   flow_add(p, C_HIT, "it moves to the safe end (just used)");
        highlight(p, key, C_HIT);
    } else if (strcmp(type, "miss") == 0) {
        log_add(p, C_MISS, "MISS    %s", key);
        flow_start(p, C_MISS, "GET %s: MISS - not cached, asking the backend (+%d ms)", key, BACKEND_MS);
        p->pending = 1;
    } else if (strcmp(type, "evict") == 0) {
        log_add(p, C_EVICT, "EVICT   %s", key);
        if (!p->pending)
            flow_start(p, C_EVICT, "SET: the cache is full");
        if (lfu) flow_add(p, C_EVICT, "full -> evict %s: fewest uses (x%u)", key, slot ? slot->freq : 0);
        else     flow_add(p, C_EVICT, "full -> evict %s: least recently used", key);
        highlight(p, key, C_EVICT);
        p->pending = 2;
    } else if (strcmp(type, "insert") == 0) {
        log_add(p, C_INSERT, "INSERT  %s", key);
        if (!p->pending)
            flow_start(p, C_INSERT, "SET %s: a new key", key);
        flow_add(p, C_INSERT, "stored %s in the %s slot", key, p->pending == 2 ? "freed" : "empty");
        highlight(p, key, C_INSERT);
        p->pending = 0;
    } else if (strcmp(type, "update") == 0) {
        log_add(p, C_UPDATE, "UPDATE  %s", key);
        flow_start(p, C_UPDATE, "SET %s: the key exists, its value is replaced", key);
        if (lfu && slot) flow_add(p, C_UPDATE, "counts as a use: x%u -> x%u", slot->freq, slot->freq + 1);
        else if (!lfu)   flow_add(p, C_UPDATE, "it moves to the safe end (just used)");
        highlight(p, key, C_UPDATE);
    } else if (strcmp(type, "delete") == 0) {
        log_add(p, C_DELETE, "DELETE  %s", key);
        flow_start(p, C_DELETE, "DEL %s: removed on request, its slot is free", key);
    }
}

/* ------------------------------------------------------------------------
 * Events (live stream)
 * ---------------------------------------------------------------------- */

/* Normally show the event now. In slow motion, queue it to be shown later. */
static void deliver(App *a, Panel *p, const char *type, const char *key)
{
    if (a->discarding)
        return;
    if (!a->slow) {
        apply_event(p, type, key);
        return;
    }
    if (p->qlen == QUEUE_LEN) {                   /* far behind: drop the oldest */
        memmove(p->queue, p->queue + 1, (QUEUE_LEN - 1) * sizeof p->queue[0]);
        p->qlen--;
    }
    Event *e = &p->queue[p->qlen++];
    snprintf(e->type, sizeof e->type, "%s", type);
    snprintf(e->key, sizeof e->key, "%s", key);
}

/* Read whatever event lines have arrived (never blocks). */
static void handle_events(App *a, Panel *p)
{
    ssize_t n = read(p->event_fd, p->evbuf + p->evlen, sizeof p->evbuf - p->evlen);
    if (n == 0 || (n < 0 && errno != EAGAIN && errno != EINTR)) {
        panel_disconnect(p);
        return;
    }
    if (n < 0)
        return;
    p->evlen += (size_t)n;

    char *nl;
    while ((nl = memchr(p->evbuf, '\n', p->evlen)) != NULL) {
        *nl = '\0';
        char type[16], key[NAME_MAX_LEN + 1];
        if (sscanf(p->evbuf, "EVT %15s %64s", type, key) == 2)
            deliver(a, p, type, key);
        size_t used = (size_t)(nl - p->evbuf) + 1;
        memmove(p->evbuf, p->evbuf + used, p->evlen - used);
        p->evlen -= used;
    }
    if (p->evlen == sizeof p->evbuf)
        p->evlen = 0;                             /* garbage with no newline: start over */
}

static void collect_events(App *a)
{
    for (int i = 0; i < a->npanels; i++)
        if (a->panels[i].event_fd >= 0)
            handle_events(a, &a->panels[i]);
}

/* ------------------------------------------------------------------------
 * Polling STATS and DUMP
 * ---------------------------------------------------------------------- */

static void parse_dump(Panel *p, char *line)
{
    p->nslots = 0;
    for (char *tok = strtok(line, " "); tok && p->nslots < MAX_SLOTS; tok = strtok(NULL, " ")) {
        char *colon = strrchr(tok, ':');
        if (!colon)
            continue;
        *colon = '\0';
        Slot *s = &p->slots[p->nslots++];
        snprintf(s->key, sizeof s->key, "%s", tok);
        s->freq = (unsigned)atoi(colon + 1);

        int len = (int)strlen(s->key);
        if (len > KEY_MAX_SHOWN) len = KEY_MAX_SHOWN;
        if (len > p->key_w) p->key_w = len;
        int digits = 1;
        for (unsigned f = s->freq; f >= 10; f /= 10) digits++;
        if (digits > p->count_digits) p->count_digits = digits;
    }
}

/* Counters since the last reset (if the daemon restarted, show its raw numbers). */
static Counters shown(const Panel *p)
{
    Counters c = p->raw;
    if (c.hits >= p->base.hits && c.misses >= p->base.misses &&
        c.evictions >= p->base.evictions && c.saved_ms >= p->base.saved_ms) {
        c.hits -= p->base.hits;
        c.misses -= p->base.misses;
        c.evictions -= p->base.evictions;
        c.saved_ms -= p->base.saved_ms;
    }
    return c;
}

static void record_hit_rate(Panel *p)
{
    unsigned long dh = p->raw.hits - p->prev_hits, dm = p->raw.misses - p->prev_misses;
    if (p->raw.hits < p->prev_hits || p->raw.misses < p->prev_misses) {   /* daemon restarted */
        p->prev_hits = p->raw.hits;
        p->prev_misses = p->raw.misses;
        return;
    }
    if (dh + dm == 0)
        return;                                   /* no traffic: no new sample */
    p->prev_hits = p->raw.hits;
    p->prev_misses = p->raw.misses;

    if (p->hist_len == HISTORY) {
        memmove(p->history, p->history + 1, (HISTORY - 1) * sizeof p->history[0]);
        p->hist_len--;
    }
    p->history[p->hist_len++] = (double)dh / (double)(dh + dm);
}

static void refresh_panel(Panel *p)
{
    char line[32768];

    if (send_line(p, "STATS\n", line, sizeof line) != 0)
        return;
    sscanf(line, "hits=%lu misses=%lu evictions=%lu size=%zu/%zu policy=%7s saved_ms=%lu",
           &p->raw.hits, &p->raw.misses, &p->raw.evictions, &p->size, &p->capacity, p->policy, &p->raw.saved_ms);

    if (send_line(p, "DUMP\n", line, sizeof line) != 0)
        return;
    parse_dump(p, line);
    record_hit_rate(p);
}

/* Refresh every panel that is not in the middle of a slow-motion replay. */
static void refresh_all(App *a)
{
    for (int i = 0; i < a->npanels; i++)
        if (a->panels[i].ctl_fd >= 0 && a->panels[i].qlen == 0)
            refresh_panel(&a->panels[i]);
}

/* ------------------------------------------------------------------------
 * Requests: traffic, slow motion, manual commands, reset
 * ---------------------------------------------------------------------- */

static void restart_workload(App *a)
{
    Workload *w = workload_create(a->pattern, a->keys, 42, 300);   /* shift: hot keys move every 300 requests */
    if (!w) {
        msg(a, C_EVICT, "out of memory: could not change the traffic");
        return;
    }
    workload_destroy(a->workload);
    a->workload = w;
    a->credit = 0;
}

/* Send ONE generated GET to every daemon: identical traffic for a fair comparison. */
static void send_request(App *a)
{
    char line[96], reply[2048];
    snprintf(line, sizeof line, "GET key%ld\n", workload_next(a->workload));
    for (int i = 0; i < a->npanels; i++)
        send_line(&a->panels[i], line, reply, sizeof reply);
    a->sent++;
    collect_events(a);        /* the events are already waiting in the sockets: pick them up now */
}

static int all_queues_empty(const App *a)
{
    for (int i = 0; i < a->npanels; i++)
        if (a->panels[i].qlen > 0)
            return 0;
    return 1;
}

/* Normal mode: send `rate` requests per second. */
static void traffic_tick(App *a, double dt)
{
    if (!a->running || a->slow)
        return;
    a->credit += a->rate * dt;
    for (int burst = 0; a->credit >= 1.0 && burst < 50; burst++) {
        send_request(a);
        a->credit -= 1.0;
    }
    if (a->credit > 5.0)
        a->credit = 5.0;
}

/* Slow motion: show ONE queued event per step; when nothing is queued, send the
 * next request. Slot boxes refresh only once the queue is empty. */
static void slow_motion_step(App *a)
{
    if (!a->slow || now_ms() < a->slow_due)
        return;

    int showed = 0;
    for (int i = 0; i < a->npanels; i++) {
        Panel *p = &a->panels[i];
        if (p->qlen == 0)
            continue;
        Event e = p->queue[0];
        memmove(p->queue, p->queue + 1, (size_t)(p->qlen - 1) * sizeof p->queue[0]);
        p->qlen--;
        apply_event(p, e.type, e.key);
        if (p->qlen == 0 && p->ctl_fd >= 0)
            refresh_panel(p);                     /* the request is finished: show the new slots */
        showed = 1;
    }
    if (showed)
        a->slow_due = now_ms() + (long long)a->slow_ms;
    else if (a->running)
        send_request(a);                          /* its first event is shown on the next pass */
}

/* One request on demand (the n key). */
static void step_once(App *a)
{
    if (a->slow && !all_queues_empty(a)) {        /* mid-story: n shows the next event now */
        a->slow_due = 0;
        return;
    }
    send_request(a);
    a->slow_due = 0;
    refresh_all(a);
}

/* ---- manual commands (the : prompt) ---- */

static void set_pattern(App *a, Pattern pattern)
{
    static const char *blurb[] = {
        "uniform: every key equally likely - no hot keys, so no policy has an edge",
        "zipf: a few HOT keys get most requests - LFU should win",
        "scan: key0, key1, key2 ... in order, then again - if keys > slots, both keep missing",
        "shift: like zipf, but the hot keys MOVE every 300 requests - LFU is slow to adapt",
    };
    a->pattern = pattern;
    restart_workload(a);
    msg(a, C_UPDATE, "%s", blurb[pattern]);
}

static void set_keys(App *a, long keys)
{
    a->keys = keys;
    restart_workload(a);
    msg(a, C_UPDATE, "traffic now uses %ld distinct keys (key0 .. key%ld)", keys, keys - 1);
}

/* Which panels do manual commands go to? */
static int in_target(const App *a, int i)
{
    return a->target == 0 || a->target == i + 1;
}

static void run_command(App *a, const char *line)
{
    char word[16] = "", arg[64] = "";
    sscanf(line, "%15s %63s", word, arg);

    if (strcasecmp(word, "pattern") == 0) {
        Pattern pat;
        if (pattern_from_name(arg, &pat) == 0) set_pattern(a, pat);
        else msg(a, C_EVICT, "pattern must be uniform, zipf, scan or shift");
    } else if (strcasecmp(word, "rate") == 0) {
        double r = atof(arg);
        if (r > 0 && r <= 1000) { a->rate = r; msg(a, C_UPDATE, "traffic: %.4g requests per second", r); }
        else msg(a, C_EVICT, "rate must be between 0 and 1000 requests per second");
    } else if (strcasecmp(word, "keys") == 0) {
        long k = atol(arg);
        if (k >= 1 && k <= 10000) set_keys(a, k);
        else msg(a, C_EVICT, "keys must be between 1 and 10000");
    } else if (strcasecmp(word, "get") == 0 || strcasecmp(word, "set") == 0 ||
               strcasecmp(word, "del") == 0 || strcasecmp(word, "stats") == 0) {
        char cmd[160], reply[2048], text[160] = "";
        snprintf(cmd, sizeof cmd, "%s\n", line);
        for (int i = 0; i < a->npanels; i++) {
            if (!in_target(a, i) || send_line(&a->panels[i], cmd, reply, sizeof reply) != 0)
                continue;
            size_t used = strlen(text);
            snprintf(text + used, sizeof text - used, "%s%s: %s", used ? "  |  " : "",
                     policy_label(&a->panels[i]), reply);
        }
        msg(a, C_HIT, "%s", text[0] ? text : "no daemon answered");
        collect_events(a);
        refresh_all(a);
    } else {
        msg(a, C_EVICT, "unknown command. Try: get K | set K V | del K | stats | pattern P | rate N | keys N");
    }
}

/* ---- reset ---- */

static void panel_clear_view(Panel *p)
{
    p->log_count = p->nflow = p->pending = p->qlen = p->hist_len = 0;
    p->hl_key[0] = '\0';
    p->key_w = 4;
    p->count_digits = 1;
}

/* Empty the cache by deleting every key, then count statistics from zero.
 * (The daemon has no "flush" command - and does not need one.) */
static void reset_all(App *a)
{
    char line[32768], cmd[NAME_MAX_LEN + 8], reply[64];

    a->discarding = 1;
    for (int i = 0; i < a->npanels; i++) {
        Panel *p = &a->panels[i];
        for (int round = 0; round < 8 && send_line(p, "DUMP\n", line, sizeof line) == 0; round++) {
            parse_dump(p, line);
            if (p->nslots == 0)
                break;
            for (int k = 0; k < p->nslots; k++) {
                snprintf(cmd, sizeof cmd, "DEL %s\n", p->slots[k].key);
                send_line(p, cmd, reply, sizeof reply);
            }
        }
    }
    collect_events(a);                            /* throw away the DELETE events we just caused */
    a->discarding = 0;

    for (int i = 0; i < a->npanels; i++) {
        Panel *p = &a->panels[i];
        refresh_panel(p);
        p->base = p->raw;
        p->prev_hits = p->raw.hits;
        p->prev_misses = p->raw.misses;
        panel_clear_view(p);
        p->nslots = 0;
    }
    a->sent = 0;
    restart_workload(a);
    msg(a, C_UPDATE, "reset: caches emptied, counters back to zero, traffic restarted");
}

/* ------------------------------------------------------------------------
 * Drawing
 * ---------------------------------------------------------------------- */

/* Print text at (y, x), cut off so it never runs past `width` columns. */
static void put(int y, int x, int width, int attr, const char *fmt, ...)
{
    char text[512];
    va_list args;
    va_start(args, fmt);
    vsnprintf(text, sizeof text, fmt, args);
    va_end(args);
    if (width <= 0)
        return;
    attron(attr);
    mvaddnstr(y, x, text, width);
    attroff(attr);
}

static int is_flashing(const App *a, const Panel *p, const char *key)
{
    if (!p->hl_key[0] || strcmp(p->hl_key, key) != 0)
        return 0;
    long long limit = (a->slow || !a->running) ? 3600000LL : 700;   /* keep it lit when stepping */
    return now_ms() - p->hl_at < limit;
}

static int cell_width(const Panel *p)
{
    return p->key_w + 2 + (is_lfu(p) ? 2 + p->count_digits : 0) + 1;   /* "[key xN]" + a gap */
}

static void draw_slots(const App *a, const Panel *p, int y, int x, int width, int max_rows)
{
    int cell = cell_width(p);
    int per_row = width / cell > 0 ? width / cell : 1;
    int total = (int)p->capacity < MAX_SLOTS ? (int)p->capacity : MAX_SLOTS;
    int full = (size_t)p->nslots >= p->capacity;

    for (int i = 0; i < total; i++) {
        int row = i / per_row;
        if (row >= max_rows)
            break;
        int cx = x + (i % per_row) * cell, cy = y + row;
        char box[96];

        if (i >= p->nslots) {                                    /* empty slot */
            int n = cell - 3 < (int)sizeof box - 3 ? cell - 3 : (int)sizeof box - 3;
            memset(box + 1, '.', (size_t)n);
            box[0] = '[';
            box[n + 1] = ']';
            box[n + 2] = '\0';
            put(cy, cx, cell, COLOR_PAIR(C_DIM) | A_DIM, "%s", box);
            continue;
        }
        const Slot *s = &p->slots[i];
        if (is_lfu(p)) snprintf(box, sizeof box, "[%-*.*s x%-*u]", p->key_w, p->key_w, s->key, p->count_digits, s->freq);
        else           snprintf(box, sizeof box, "[%-*.*s]", p->key_w, p->key_w, s->key);

        int attr = A_NORMAL;
        if (is_flashing(a, p, s->key))
            attr = COLOR_PAIR(p->hl_color) | A_BOLD | A_REVERSE;
        else if (i == 0 && full)
            attr = COLOR_PAIR(C_EVICT) | A_BOLD;                 /* next victim */
        put(cy, cx, cell, attr, "%s", box);
    }
}

/* "Who goes next, and why" - the answer to "what will happen if the cache is full?" */
static void draw_next_victim(const Panel *p, int y, int x, int width)
{
    if ((size_t)p->nslots < p->capacity) {
        put(y, x, width, COLOR_PAIR(C_DIM), " not full yet (%zu free): nothing is evicted", p->capacity - (size_t)p->nslots);
        return;
    }
    const Slot *v = &p->slots[0];
    if (!is_lfu(p)) {
        put(y, x, width, COLOR_PAIR(C_EVICT) | A_BOLD, " NEXT VICTIM %s: least recently used", v->key);
    } else if (p->nslots > 1 && p->slots[1].freq == v->freq) {
        put(y, x, width, COLOR_PAIR(C_EVICT) | A_BOLD,
            " NEXT VICTIM %s: fewest uses (x%u), tie -> oldest", v->key, v->freq);
    } else {
        put(y, x, width, COLOR_PAIR(C_EVICT) | A_BOLD, " NEXT VICTIM %s: fewest uses (x%u)", v->key, v->freq);
    }
}

static void draw_panel(const App *a, const Panel *p, int x0, int width, int height)
{
    int y = 0, inner = width - 2;       /* leave room for the separator */

    if (p->ctl_fd < 0) {
        put(y, x0, inner, A_REVERSE | COLOR_PAIR(C_EVICT), " %s - DISCONNECTED, retrying...", p->path);
        return;
    }
    const char *title = is_lfu(p) ? "LFU - Least Frequently Used" : "LRU - Least Recently Used";
    put(y++, x0, inner, A_REVERSE | A_BOLD, " %-*s", inner - 1, title);

    Counters c = shown(p);
    unsigned long total = c.hits + c.misses;
    double rate = total ? 100.0 * (double)c.hits / (double)total : 0.0;
    put(y++, x0, inner, A_NORMAL, " hits %lu   misses %lu   evicted %lu   saved %lu ms", c.hits, c.misses, c.evictions, c.saved_ms);

    int bar_w = inner - 18 > 5 ? inner - 18 : 5;
    int filled = (int)(rate / 100.0 * bar_w);
    char bar[256];
    int i;
    for (i = 0; i < bar_w && i < (int)sizeof bar - 1; i++)
        bar[i] = i < filled ? '#' : '-';
    bar[i] = '\0';
    put(y++, x0, inner, COLOR_PAIR(C_HIT), " hit rate %5.1f%% [%s]", rate, bar);

    static const char levels[] = "_.-=*#";                        /* recent hit rate, low ... high */
    char trend[HISTORY + 1];
    int show = p->hist_len < inner - 9 ? p->hist_len : inner - 9;
    for (i = 0; i < show && i < HISTORY; i++)
        trend[i] = levels[(int)(p->history[p->hist_len - show + i] * 5.0 + 0.5)];
    trend[i] = '\0';
    put(y++, x0, inner, COLOR_PAIR(C_UPDATE), " trend    %s", trend);

    put(y++, x0, inner, A_BOLD, " SLOTS  red = out first, end = safest");
    int cap = (int)p->capacity < MAX_SLOTS ? (int)p->capacity : MAX_SLOTS;
    int per_row = (inner - 1) / cell_width(p) > 0 ? (inner - 1) / cell_width(p) : 1;
    int rows = (cap + per_row - 1) / per_row;
    int room = height - y - 8;                    /* leave 8 rows: victim, request story, log */
    if (rows > room) rows = room > 1 ? room : 1;
    draw_slots(a, p, y, x0 + 1, inner - 1, rows);
    y += rows;

    draw_next_victim(p, y++, x0, inner);

    put(y++, x0, inner, A_BOLD, " LAST REQUEST");
    for (i = 0; i < FLOW_LINES; i++) {
        if (i < p->nflow)
            put(y, x0, inner, COLOR_PAIR(p->flow[i].color) | (i == 0 ? A_BOLD : 0), " %s", p->flow[i].text);
        else if (i == 0)
            put(y, x0, inner, COLOR_PAIR(C_DIM), " (waiting for traffic - press space, or n for one request)");
        y++;
    }

    put(y++, x0, inner, A_BOLD, " EVENT LOG");
    int avail = height - y;
    if (avail > LOG_LINES) avail = LOG_LINES;
    int count = p->log_count < avail ? p->log_count : avail;
    for (i = 0; i < count; i++) {
        const Line *l = &p->log[(p->log_count - count + i) % LOG_LINES];
        put(y + i, x0, inner, COLOR_PAIR(l->color), " %s", l->text);
    }
}

/* The one-line answer to "which policy is winning?" */
static void draw_banner(const App *a, int y, int cols)
{
    if (a->npanels < 2 || a->panels[0].ctl_fd < 0 || a->panels[1].ctl_fd < 0)
        return;
    Counters l = shown(&a->panels[0]), r = shown(&a->panels[1]);
    unsigned long tl = l.hits + l.misses, tr = r.hits + r.misses;
    if (tl < 10 || tr < 10) {
        put(y, 0, cols, COLOR_PAIR(C_DIM), " comparison appears after ~10 requests");
        return;
    }
    double rl = 100.0 * (double)l.hits / (double)tl, rr = 100.0 * (double)r.hits / (double)tr;
    double diff = rl - rr;
    const char *nl = policy_label(&a->panels[0]), *nr = policy_label(&a->panels[1]);
    if (diff > -0.05 && diff < 0.05)
        put(y, 0, cols, A_BOLD, " %s and %s are tied at %.1f%% hit rate", nl, nr, rl);
    else if (diff > 0)
        put(y, 0, cols, COLOR_PAIR(C_HIT) | A_BOLD, " %s leads %s by %.1f points of hit rate  (%.1f%% vs %.1f%%)", nl, nr, diff, rl, rr);
    else
        put(y, 0, cols, COLOR_PAIR(C_HIT) | A_BOLD, " %s leads %s by %.1f points of hit rate  (%.1f%% vs %.1f%%)", nr, nl, -diff, rr, rl);
}

static void draw_status(const App *a, int y, int cols)
{
    int queued = 0;
    for (int i = 0; i < a->npanels; i++)
        queued += a->panels[i].qlen;

    const char *state = a->running ? "RUNNING" : "STOPPED";
    put(y, 0, cols, A_BOLD | COLOR_PAIR(a->running ? C_HIT : C_MISS), " %-8s", state);

    char speed[48];
    if (a->slow) snprintf(speed, sizeof speed, "SLOW MOTION %.0f ms/step", a->slow_ms);
    else         snprintf(speed, sizeof speed, "%.4g req/s", a->rate);

    const char *target = a->target == 0 ? "both" : policy_label(&a->panels[a->target - 1]);
    put(y, 9, cols - 9, A_NORMAL, "%s, %ld keys, %s   sent %lu%s   commands -> %s",
        pattern_name(a->pattern), a->keys, speed, a->sent, queued ? "   (events queued)" : "", target);
}

static void draw_keys(int y, int cols)
{
    put(y, 0, cols, A_REVERSE, "%-*s", cols,
        " spc run  s slow  n step  +/- speed  1-4 pattern  r reset  : cmd  h help  q quit");
}

static const char *HELP[HELP_PAGES][24] = {
    { " WHAT YOU ARE LOOKING AT",
      "",
      " Each panel is one cache daemon. The viewer sends both the SAME requests,",
      " so any difference between them comes from the eviction policy alone.",
      "",
      " A cache holds only a few items. When it is FULL and a new item arrives it",
      " must EVICT (throw out) one old item. The policy decides which one:",
      "   LRU  least recently used  - the key nobody touched for the longest time",
      "   LFU  least frequently used - the key with the fewest uses (shown as xN);",
      "                                on a tie, the one used longest ago goes",
      "",
      " HOW TO READ A PANEL",
      "   SLOTS         one box per slot. RED = evicted next. Left to right runs",
      "                 from 'out first' to 'safest'. Flash: green hit, cyan insert.",
      "   NEXT VICTIM   which key goes next, and why",
      "   LAST REQUEST  the newest request step by step: hit or miss, what was",
      "                 evicted and why, what was stored",
      "   EVENT LOG     everything the daemon reports, newest at the bottom",
      "   hit rate      hits / (hits + misses). trend: _ low  ...  # high",
      "   saved         every hit skips a (pretend) 50 ms backend trip",
      NULL },
    { " CONTROLS",
      "",
      " TRAFFIC  (the viewer makes the requests)",
      "   space / p   start or stop traffic",
      "   n           send ONE request (best used while stopped)",
      "   s           SLOW MOTION: one request at a time; each event (miss, evict,",
      "               insert) gets its own step, so you can follow it. + / - change",
      "               the step time while it is on",
      "   + / -       faster / slower: 0.5 to 200 requests per second",
      "   1 2 3 4     pattern: uniform, zipf, scan, shift",
      "   [  ]        fewer / more distinct keys (10 to 500)",
      "   r           reset: empty the caches, zero the counters, restart traffic",
      "",
      " BY HAND",
      "   :           type a command   get K | set K V | del K | stats",
      "                                pattern P | rate N | keys N",
      "   t           who gets your commands: both / left / right",
      "",
      "   h  this help        q  quit",
      "",
      " Tip: stop traffic, press s, then n again and again to watch single requests.",
      NULL },
};

static void draw_help(int page, int rows, int cols)
{
    const char **text = HELP[page - 1];
    for (int i = 0; text[i] && i < rows - 1; i++)
        put(i, 0, cols, i == 0 ? A_BOLD : A_NORMAL, "%s", text[i]);
    put(rows - 1, 0, cols, A_REVERSE, "%-*s", cols, page < HELP_PAGES ? " any key: next page (1/2)" : " any key: close (2/2)");
}

static void draw_all(const App *a)
{
    int rows, cols;
    getmaxyx(stdscr, rows, cols);
    erase();

    if (a->help_page) {
        draw_help(a->help_page, rows, cols);
    } else if (cols < 38 * a->npanels || rows < 20) {
        mvprintw(0, 0, "terminal too small (need %dx20)", 38 * a->npanels);
    } else {
        int height = rows - BOTTOM_ROWS, width = cols / a->npanels;
        for (int i = 0; i < a->npanels; i++) {
            draw_panel(a, &a->panels[i], i * width, width, height);
            if (i < a->npanels - 1)
                for (int r = 0; r < height; r++)
                    mvaddch(r, (i + 1) * width - 1, ACS_VLINE);
        }
        draw_banner(a, rows - 4, cols);
        if (a->typing)
            put(rows - 3, 0, cols, A_BOLD, ":%s_", a->input);
        else
            put(rows - 3, 0, cols, COLOR_PAIR(a->message.color) | A_BOLD, " %s", a->message.text);
        draw_status(a, rows - 2, cols);
        draw_keys(rows - 1, cols);
    }
    refresh();
}

/* ------------------------------------------------------------------------
 * Keyboard
 * ---------------------------------------------------------------------- */

static void toggle_slow(App *a)
{
    a->slow = !a->slow;
    if (a->slow) {
        a->slow_due = 0;
        msg(a, C_UPDATE, "slow motion ON: one event per step. + / - set the step time, n = one request");
        return;
    }
    for (int i = 0; i < a->npanels; i++) {        /* leaving slow motion: show everything that is waiting */
        Panel *p = &a->panels[i];
        for (int k = 0; k < p->qlen; k++)
            apply_event(p, p->queue[k].type, p->queue[k].key);
        p->qlen = 0;
    }
    refresh_all(a);
    msg(a, C_UPDATE, "slow motion OFF");
}

static void type_key(App *a, int ch)
{
    if (ch == '\n' || ch == '\r' || ch == KEY_ENTER) {
        a->typing = 0;
        if (a->input[0])
            run_command(a, a->input);
    } else if (ch == 27) {                                        /* Esc */
        a->typing = 0;
    } else if (ch == KEY_BACKSPACE || ch == 127 || ch == 8) {
        if (a->input_len > 0)
            a->input[--a->input_len] = '\0';
    } else if (ch >= 32 && ch < 127 && a->input_len < (int)sizeof a->input - 1) {
        a->input[a->input_len++] = (char)ch;
        a->input[a->input_len] = '\0';
    }
}

static void handle_key(App *a, int ch)
{
    if (ch == KEY_RESIZE)
        return;
    if (a->help_page) {                                           /* any key: next page, then close */
        a->help_page = a->help_page < HELP_PAGES ? a->help_page + 1 : 0;
        return;
    }
    if (a->typing) {
        type_key(a, ch);
        return;
    }
    switch (ch) {
    case 'q': case 'Q': g_quit = 1; break;
    case 'h': case 'H': case '?': a->help_page = 1; break;
    case ' ': case 'p': case 'P':
        a->running = !a->running;
        msg(a, C_UPDATE, a->running ? "traffic started" : "traffic stopped - press n to send one request");
        break;
    case 'n': case 'N': step_once(a); break;
    case 's': case 'S': toggle_slow(a); break;
    case '+': case '=':
        if (a->slow) { a->slow_ms = step_in(SLOW_STEPS, COUNT(SLOW_STEPS), a->slow_ms, -1); msg(a, C_UPDATE, "slow motion step: %.0f ms", a->slow_ms); }
        else         { a->rate = step_in(RATES, COUNT(RATES), a->rate, +1); msg(a, C_UPDATE, "traffic: %.4g requests per second", a->rate); }
        break;
    case '-': case '_':
        if (a->slow) { a->slow_ms = step_in(SLOW_STEPS, COUNT(SLOW_STEPS), a->slow_ms, +1); msg(a, C_UPDATE, "slow motion step: %.0f ms", a->slow_ms); }
        else         { a->rate = step_in(RATES, COUNT(RATES), a->rate, -1); msg(a, C_UPDATE, "traffic: %.4g requests per second", a->rate); }
        break;
    case '1': set_pattern(a, PAT_UNIFORM); break;
    case '2': set_pattern(a, PAT_ZIPF); break;
    case '3': set_pattern(a, PAT_SCAN); break;
    case '4': set_pattern(a, PAT_SHIFT); break;
    case '[': set_keys(a, (long)step_in(KEY_COUNTS, COUNT(KEY_COUNTS), (double)a->keys, -1)); break;
    case ']': set_keys(a, (long)step_in(KEY_COUNTS, COUNT(KEY_COUNTS), (double)a->keys, +1)); break;
    case 'r': case 'R': reset_all(a); break;
    case 't': case 'T':
        if (a->npanels < 2) break;
        a->target = (a->target + 1) % 3;
        msg(a, C_UPDATE, "your commands now go to: %s",
            a->target == 0 ? "both" : policy_label(&a->panels[a->target - 1]));
        break;
    case ':': case '/':
        a->typing = 1;
        a->input[0] = '\0';
        a->input_len = 0;
        break;
    }
}

/* ------------------------------------------------------------------------
 * main
 * ---------------------------------------------------------------------- */

static void usage(void)
{
    fprintf(stderr, "usage: viewer --socket PATH [--socket PATH2] [--pattern uniform|zipf|scan|shift]\n"
                    "              [--keys N] [--rate REQ_PER_SEC] [--slow] [--stopped]\n");
}

int main(int argc, char **argv)
{
    static App app;                               /* static: zero-filled, and too big for the stack */
    App *a = &app;
    a->pattern = PAT_ZIPF;
    a->keys = 60;
    a->rate = 10;
    a->slow_ms = 800;
    a->running = 1;

    for (int i = 1; i < argc; i++) {
        int has_value = i + 1 < argc;
        if (strcmp(argv[i], "--socket") == 0 && has_value && a->npanels < MAX_PANELS) {
            Panel *p = &a->panels[a->npanels++];
            p->path = argv[++i];
            p->event_fd = p->ctl_fd = -1;
            panel_clear_view(p);
        } else if (strcmp(argv[i], "--pattern") == 0 && has_value && pattern_from_name(argv[i + 1], &a->pattern) == 0) {
            i++;
        } else if (strcmp(argv[i], "--keys") == 0 && has_value && atol(argv[i + 1]) >= 1) {
            a->keys = atol(argv[++i]);
        } else if (strcmp(argv[i], "--rate") == 0 && has_value && atof(argv[i + 1]) > 0) {
            a->rate = atof(argv[++i]);
        } else if (strcmp(argv[i], "--slow") == 0) {
            a->slow = 1;
        } else if (strcmp(argv[i], "--stopped") == 0) {
            a->running = 0;
        } else {
            usage();
            return 1;
        }
    }
    if (a->npanels == 0) {
        usage();
        return 1;
    }
    a->workload = workload_create(a->pattern, a->keys, 42, 300);
    if (!a->workload)
        return 1;
    msg(a, C_UPDATE, "press h for help");

    signal(SIGINT, on_signal);
    signal(SIGTERM, on_signal);
    signal(SIGPIPE, SIG_IGN);

    initscr();
    cbreak();
    noecho();
    curs_set(0);
    keypad(stdscr, TRUE);
    set_escdelay(25);
    nodelay(stdscr, TRUE);
    start_color();
    use_default_colors();
    init_pair(C_HIT,    COLOR_GREEN,   -1);
    init_pair(C_MISS,   COLOR_YELLOW,  -1);
    init_pair(C_INSERT, COLOR_CYAN,    -1);
    init_pair(C_EVICT,  COLOR_RED,     -1);
    init_pair(C_DELETE, COLOR_MAGENTA, -1);
    init_pair(C_UPDATE, COLOR_BLUE,    -1);
    init_pair(C_DIM,    COLOR_WHITE,   -1);

    long long last_tick = now_ms(), last_draw = 0;

    while (!g_quit) {
        /* 1. wait up to 50 ms for events from any daemon */
        struct pollfd pf[MAX_PANELS];
        int owner[MAX_PANELS], n = 0;
        for (int i = 0; i < a->npanels; i++) {
            if (a->panels[i].event_fd < 0) {
                panel_try_connect(&a->panels[i]);
                continue;
            }
            pf[n] = (struct pollfd){ .fd = a->panels[i].event_fd, .events = POLLIN };
            owner[n++] = i;
        }
        if (n > 0) poll(pf, (nfds_t)n, 50);
        else       usleep(50000);

        /* 2. read the events */
        for (int k = 0; k < n; k++)
            if (pf[k].revents && a->panels[owner[k]].event_fd >= 0)
                handle_events(a, &a->panels[owner[k]]);

        /* 3. keyboard */
        int ch, key_pressed = 0;
        while ((ch = getch()) != ERR) {
            handle_key(a, ch);
            key_pressed = 1;
        }

        /* 4. make traffic / play slow motion */
        long long now = now_ms();
        double dt = (double)(now - last_tick) / 1000.0;
        last_tick = now;
        traffic_tick(a, dt > 0.2 ? 0.2 : dt);
        slow_motion_step(a);

        /* 5. poll STATS/DUMP and redraw about 10 times a second (at once after a key) */
        if (now - last_draw >= REFRESH_MS) {
            refresh_all(a);
            last_draw = now;
            draw_all(a);
        } else if (key_pressed) {
            draw_all(a);
        }
    }

    endwin();
    for (int i = 0; i < a->npanels; i++)
        panel_disconnect(&a->panels[i]);
    workload_destroy(a->workload);
    return 0;
}
