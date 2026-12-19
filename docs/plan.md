# LRU/LFU Caching Daemon Implementation Plan

> **For agentic workers:** execute task-by-task; steps use checkbox syntax. No git repo exists, so there are no commit steps; commit only when the user asks.

**Goal:** A readable C cache daemon (LRU/LFU) with a CLI client, a load generator and an ncurses live visualizer.

**Architecture:** A pure cache core (hash table + swappable eviction policy, no I/O) sits behind a single-process `poll()` Unix-socket server. The cache emits events through a callback; the server forwards them to subscribed connections; the viewer renders them.

**Tech Stack:** C11, POSIX, ncurses, `make`, ASan/UBSan (valgrind is not installed on this Mac).

**Spec:** `docs/design.md`

## Global Constraints

- C11, `-Wall -Wextra -Wpedantic -std=c11`, tests built with `-fsanitize=address,undefined`.
- Only external dependency: ncurses (viewer only). Daemon and core use libc/POSIX only.
- Max key length 64 bytes, max value length 1024 bytes, capacity counted in items.
- LRU and LFU both O(1); LFU ties broken by least recently used.
- **Study-friendly code:** one responsibility per file, short functions, a header comment at the top of each file saying what it does, plain names, comments explain *why*. No macros tricks, no clever pointer games.
- Cache core has zero I/O and zero knowledge of sockets or the viewer.

## Review Focus

1. Key or value over the length limit -> `ERR`, daemon stays up (test in Task 5).
2. Garbage / empty / unterminated line from a client -> `ERR`, no crash (Task 5).
3. Client disconnects mid-stream, including a subscriber -> no crash, no leak (Task 5/9).
4. Capacity 1 and capacity 0 -> capacity 1 works, 0 rejected at startup (Task 4/7).
5. `SET` of an existing key updates the value, does not evict (Task 4).

---

## File layout

```
Makefile
src/hashtable.[ch]    string key -> void* map, chaining, auto-grow
src/policy.h          the eviction-policy interface
src/policy_lru.c      LRU (doubly linked list)
src/policy_lfu.c      LFU (frequency buckets, O(1))
src/cache.[ch]        hash table + policy + stats + event callback
src/backend.[ch]      simulated slow data source
src/protocol.[ch]     parse one text line into a command; format replies
src/server.[ch]       poll() loop, clients, subscribers
src/daemonize.[ch]    fork + setsid
src/log.[ch]          timestamped log lines
src/cached.c          main() of the daemon
src/cachectl.c        CLI client
src/workload.[ch]     traffic patterns (shared by loadgen and viewer)
src/loadgen.c         traffic generator
src/viewer.c          ncurses dashboard, traffic control, slow motion
tests/test_*.c        one plain-assert test program per module
tests/integration.sh  starts the daemon, drives it with cachectl
```

## Task 1: Hash table

**Files:** Create `Makefile`, `src/hashtable.h`, `src/hashtable.c`, `tests/test_hashtable.c`

**Interfaces — Produces:**
```c
typedef struct HashTable HashTable;
HashTable *ht_create(void);
void       ht_destroy(HashTable *ht);                    // frees keys, NOT values
int        ht_put(HashTable *ht, const char *key, void *value); // copies key; replaces if exists; 0 ok, -1 oom
void      *ht_get(const HashTable *ht, const char *key); // NULL if absent
void      *ht_remove(HashTable *ht, const char *key);    // returns the value or NULL
size_t     ht_count(const HashTable *ht);
void       ht_foreach(const HashTable *ht, HtVisitFn fn, void *ctx); // visit every pair
```
`make test` builds and runs every `tests/test_*.c` with sanitizers; `make` builds all binaries.

- [ ] Step 1: Write `test_hashtable.c`: put/get, replace keeps count, remove returns value then get is NULL, 1000 inserts survive growth (starts at 16 buckets, doubles when count > 0.75 * buckets), missing key returns NULL.
- [ ] Step 2: Run `make test`; expected FAIL (no implementation).
- [ ] Step 3: Implement with separate chaining and a djb2 hash.
- [ ] Step 4: Run `make test`; expected PASS, no sanitizer output.

## Task 2: Policy interface + LRU

**Files:** Create `src/policy.h`, `src/policy_lru.c`, `tests/test_lru.c`

**Interfaces — Produces:** (`policy.h`)
```c
typedef struct Policy Policy;
typedef void (*DumpFn)(const char *key, unsigned freq, void *ctx);
struct Policy {
    const char *name;                                   // "lru" / "lfu"
    void *(*on_insert)(Policy *p, const char *key);     // returns a node handle the cache stores
    void  (*on_access)(Policy *p, void *node);
    void  (*on_remove)(Policy *p, void *node);          // frees the node
    const char *(*peek_victim)(Policy *p);              // key that would be evicted next, NULL if empty
    void  (*dump)(Policy *p, DumpFn fn, void *ctx);     // next victim first; freq is 0 for LRU
    void  (*destroy)(Policy *p);
    void *state;
};
Policy *policy_lru_create(void);
Policy *policy_lfu_create(void);
Policy *policy_create(const char *name);   // NULL if name unknown
```
Policy nodes own a private copy of the key; `peek_victim` returns a pointer into a node.

- [ ] Step 1: Write `test_lru.c`: insert a,b,c -> victim a; access a -> victim b; remove b -> victim c; dump order is victim-first; empty -> NULL.
- [ ] Step 2: `make test`; expected FAIL.
- [ ] Step 3: Implement LRU: doubly linked list with a sentinel; head = most recent, victim = tail.
- [ ] Step 4: `make test`; expected PASS.

## Task 3: LFU

**Files:** Create `src/policy_lfu.c`, `tests/test_lfu.c`, `policy_create` in `src/policy_lru.c` or a small `src/policy.c`

**Interfaces — Consumes:** `Policy` from Task 2.

- [ ] Step 1: Write `test_lfu.c`: insert a,b,c; access a twice, b once -> victim c; access c three times -> victim b; tie between two freq-1 keys -> the older one is victim; remove updates victim; dump shows `key` with its frequency, victim first.
- [ ] Step 2: `make test`; expected FAIL.
- [ ] Step 3: Implement the O(1) scheme: a sorted list of frequency buckets, each bucket a list of key nodes (newest at head, victim = tail of the lowest bucket); an access moves the node to bucket freq+1, creating or deleting buckets as needed.
- [ ] Step 4: `make test`; expected PASS.

## Task 4: Cache core

**Files:** Create `src/cache.h`, `src/cache.c`, `tests/test_cache.c`

**Interfaces — Consumes:** `HashTable`, `Policy`.
**Produces:**
```c
typedef enum { EV_HIT, EV_MISS, EV_INSERT, EV_UPDATE, EV_EVICT, EV_DELETE } EventType;
typedef void (*EventFn)(EventType type, const char *key, void *ctx);
typedef struct { unsigned long hits, misses, evictions, inserts; } CacheStats;
typedef struct Cache Cache;

Cache *cache_create(size_t capacity, const char *policy_name);  // NULL if capacity==0 or bad policy
void   cache_destroy(Cache *c);
void   cache_set_listener(Cache *c, EventFn fn, void *ctx);
const char *cache_get(Cache *c, const char *key);   // value or NULL; emits HIT/MISS, updates policy
int    cache_set(Cache *c, const char *key, const char *value); // 0 ok; evicts first if full
int    cache_delete(Cache *c, const char *key);     // 1 removed, 0 not found
size_t cache_size(const Cache *c);
size_t cache_capacity(const Cache *c);
CacheStats cache_stats(const Cache *c);
const char *cache_policy_name(const Cache *c);
void   cache_dump(Cache *c, DumpFn fn, void *ctx);
const char *cache_peek_victim(Cache *c);
```
Entries (`key`, `value`, policy node) live in the hash table; the cache owns and frees them.

- [ ] Step 1: Write `test_cache.c`: capacity 2 LRU: set a,b,c evicts a and fires EV_EVICT with "a"; get miss counts; set existing key replaces value and does NOT evict; delete returns 1 then 0; capacity 1 works; capacity 0 returns NULL; unknown policy returns NULL; events arrive in order (miss, insert) via a recording listener; same script on LFU evicts the expected key.
- [ ] Step 2: `make test`; expected FAIL.
- [ ] Step 3: Implement. `cache_get` on hit calls `on_access`; `cache_set` on a new key evicts `peek_victim` first when full.
- [ ] Step 4: `make test`; expected PASS.

## Task 5: Protocol + server

**Files:** Create `src/protocol.[ch]`, `src/backend.[ch]`, `src/server.[ch]`, `tests/test_protocol.c`

**Interfaces — Produces:**
```c
typedef enum { CMD_GET, CMD_SET, CMD_DEL, CMD_STATS, CMD_DUMP, CMD_SUBSCRIBE, CMD_QUIT, CMD_BAD } CmdType;
typedef struct { CmdType type; char key[65]; char value[1025]; const char *error; } Command;
void protocol_parse(const char *line, Command *out);   // never crashes; CMD_BAD sets .error

// backend.h
const char *backend_fetch(const char *key, char *out, size_t out_size); // "value-of-<key>"
#define BACKEND_LATENCY_MS 50                                           // virtual, never sleeps

// server.h
typedef struct Server Server;
Server *server_create(const char *socket_path, Cache *cache);  // NULL on error
int     server_run(Server *s);                  // blocks until server_stop() is called
void    server_stop(Server *s);                 // async-signal-safe (sets a flag)
void    server_destroy(Server *s);              // closes fds, unlinks the socket file
```
Replies (one line each): `GET` -> `HIT <v>` or `MISS <v>` (on miss: fetch from backend, then `cache_set`); `SET` -> `OK`; `DEL` -> `OK` / `NOTFOUND`; `STATS` -> `hits=H misses=M evictions=E size=S/C policy=P saved_ms=N` (`saved_ms` = hits * 50); `DUMP` -> `key:freq key:freq ...` victim first (empty line if empty); `SUBSCRIBE` -> `OK` then lines `EVT <hit|miss|insert|evict|delete> <key>`; anything bad -> `ERR <reason>`.

- [ ] Step 1: Write `test_protocol.c`: parses each command; empty line, unknown verb, missing key, key of 65 chars, value of 1025 chars, line of only spaces -> CMD_BAD with a message; `SET k hello world` keeps the whole value "hello world".
- [ ] Step 2: `make test`; expected FAIL.
- [ ] Step 3: Implement `protocol.c` and `backend.c`.
- [ ] Step 4: Implement `server.c`: `poll()` over listener + up to 64 clients, per-client line buffer (max 2048 bytes; overflow -> `ERR line too long` and close), subscribers flagged; the cache listener broadcasts `EVT` lines to subscribers; a closed or erroring client is dropped cleanly.
- [ ] Step 5: Run `make test`; expected PASS (server verified in Task 9's integration script).

## Task 6: cachectl + cached main

**Files:** Create `src/cachectl.c`, `src/cached.c`

**Interfaces — Consumes:** `cache_create`, `server_*`.
`cached --policy lru|lfu --capacity N --socket PATH [--daemon] [--log FILE]` (defaults: lru, 5, `/tmp/cached.sock`); capacity must be >= 1 else exit 1 with a message. `cachectl [--socket PATH] get|set|del|stats|dump|quit ...` sends one line, prints the reply, exit 0 (1 on `ERR`/connect failure).

- [ ] Step 1: Implement both; foreground by default; `cached` installs SIGINT/SIGTERM -> `server_stop`.
- [ ] Step 2: Verify: start `cached`, run `cachectl set a 1`, `cachectl get a` -> `HIT 1`, `cachectl stats`; Ctrl-C the daemon; the socket file is gone.

## Task 7: Daemon mode, logging, signals

**Files:** Create `src/daemonize.[ch]`, `src/log.[ch]`; modify `src/cached.c`

**Produces:** `int daemonize(void)` (fork, setsid, chdir `/`, stdio to /dev/null, 0 ok / -1 error); in `log.[ch]`: `int log_open(const char *path)` (send log lines to a file), `void log_msg(const char *fmt, ...)` timestamped, to stdout (foreground) or the log file; `SIGUSR1` logs the stats line; `SIGHUP` ignored; `SIGPIPE` ignored (a dead client must not kill the daemon).

- [ ] Step 1: Implement; `--daemon` requires `--log` (else exit 1 with a message).
- [ ] Step 2: Verify: `cached --daemon --log /tmp/cached.log ...` returns the prompt, `cachectl stats` works, `kill -USR1 <pid>` appends stats to the log, `kill -TERM <pid>` stops it and removes the socket.

## Task 8: Load generator

**Files:** Create `src/workload.[ch]`, `src/loadgen.c`, `tests/test_workload.c`

`workload.h`: `workload_create(Pattern, keys, seed, shift_every)`, `workload_next(w)` returns a key number, `pattern_from_name`. Own xorshift64 generator, so the same seed gives the same sequence everywhere.

`loadgen --socket PATH [--socket PATH2] --pattern uniform|zipf|scan|shift --keys N --requests N --delay-ms N --seed N`. Each request is sent as `GET key<i>` to **every** socket with the identical key sequence (so two daemons see the same traffic). Patterns: `uniform` random in [0,N); `zipf` weights 1/(i+1) so a few keys dominate; `scan` 0,1,2,... wrapping; `shift` zipf over the first half of the requests, then the hot set moves to a different block of keys. Same seed -> same sequence. Prints the final `STATS` of each socket.

- [ ] Step 1: Implement with `rand_r`-style own seeded generator (no global state), `--delay-ms` sleeps between requests so the viewer is watchable.
- [ ] Step 2: Verify: with capacity 20, `--keys 100 --pattern zipf` gives LFU hit rate > LRU's; `--pattern scan` with `--keys 30` gives LRU 0 hits.

## Task 9: Viewer + integration test

**Files:** Create `src/viewer.c`, `tests/integration.sh`

`viewer --socket PATH [--socket PATH2] [--pattern P] [--keys N] [--rate R] [--slow] [--stopped]`: for each socket, open one connection for `SUBSCRIBE` (events) and one for `DUMP`/`STATS` polling (~every 100 ms; in slow motion only when a panel's event queue is empty). Each panel shows: title (policy, capacity), slot boxes victim-first with the freq for LFU, the next victim highlighted red, a scrolling event log (hit green, miss yellow, insert cyan, evict red, delete magenta), counters, hit rate and a hit-rate bar/sparkline. Beyond display it generates traffic with `workload` (same GET to every daemon), explains each eviction (NEXT VICTIM, LAST REQUEST), has slow motion, a `:` command line, and a reset done by `DEL`-ing every key (the daemon is not changed). Keys are listed in design.md section 4 and in the in-app help (`h`). Handles terminal resize (`KEY_RESIZE`) and a daemon that disappears ("disconnected" in the panel header, no crash).

`tests/integration.sh`: starts `cached` on a temp socket (LRU, capacity 3), asserts via `cachectl`: set/get HIT, `get` of an unknown key -> MISS then HIT, fourth distinct key evicts the oldest (checked with `dump`), `del`, garbage line (`printf 'xx\n' | nc -U`) -> ERR and the daemon still answers, over-long key -> ERR, `--capacity 0` exits non-zero, SIGTERM removes the socket.

- [ ] Step 1: Write `integration.sh` first; run it; expected FAIL before the server tasks are wired.
- [ ] Step 2: Implement `viewer.c`.
- [ ] Step 3: Run `make test && sh tests/integration.sh`; expected all PASS.
- [ ] Step 4: Manual check in a terminal: two daemons (lru, lfu, capacity 8), the viewer on both, press `space`, then try `s` slow motion and `n` single steps; panels update live.

## Task 10: README

**Files:** Create `README.md` (project root of the daemon folder)

- [ ] Step 1: Write how to build, the architecture diagram, the protocol table, the demo commands, and a "where to read first" reading order for studying (hashtable -> policy_lru -> policy_lfu -> cache -> protocol -> server -> cached).

## Self-review

Spec coverage: hash table (T1), LRU/LFU (T2-3), cache + events (T4), protocol/server/backend (T5), cachectl/cached (T6), daemon/signals/log (T7), loadgen patterns (T8), viewer + two-panel mode + integration + sanitizers (T9). Stretch (disk snapshot, benchmark table) is intentionally not planned. Signatures are consistent across tasks. Persistence and benchmark can be added later as Task 11.
