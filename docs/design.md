# LRU/LFU Caching Daemon — Design

Course: CSC4041 Systems Programming. Language: C. No assignment brief exists, so scope is ours to set.

## 1. What we are building

A **cache daemon** (a long-running background process that keeps key→value items in memory with a fixed capacity and evicts items using LRU or LFU), plus a **live terminal visualizer (ncurses)** that shows requests flowing through it, the cache slots, and evictions — like Packet Tracer, but for cache traffic.

The visualizer is the "addition" on top of the required daemon. The daemon must work and be tested without it.

## 2. Goals / non-goals

**Goals**
- Correct, O(1) LRU and LFU eviction, implemented by hand (no libraries for the data structures).
- A real daemon: Unix socket server, signal handling, optional background mode, log file.
- A TUI that makes the behaviour visible, including LRU vs LFU side by side on identical traffic.
- Memory-clean (no leaks or invalid access under ASan/valgrind).
- Easy to explain in a demo and in a report.

**Non-goals**
- Not Redis-compatible, no authentication, no TCP/network, no multithreading, no web UI, no clustering.

**Anti-goals** (would make it a failure even if it "works")
- Visualizer logic mixed into the cache core, so the cache can't be tested alone.
- Leaks, crashes on malformed input, or evicting the wrong item.

## 3. Architecture

```
 loadgen / viewer ──GET──►  cached (LRU)  ──events──►┐
        │                       │ miss                 ├─► viewer (ncurses, 2 panels)
        └──same stream──►  cached (LFU)  ──events──►┘
                           │ miss
                           ▼
                   simulated slow backend
 cachectl: manual get/set/del/stats against either daemon
```

Binaries (one `Makefile`, built with `-Wall -Wextra -std=c11`):

| Binary | Role |
|---|---|
| `cached` | The daemon. `--policy lru\|lfu --capacity N --socket PATH [--daemon] [--log FILE]` |
| `cachectl` | CLI client: `get`, `set`, `del`, `stats` |
| `loadgen` | Sends a seeded, reproducible request pattern to one or more daemons (patterns live in `workload.[ch]`, shared with the viewer) |
| `viewer` | ncurses dashboard; connects to one or two daemons, subscribes to events, can generate the traffic itself, and explains what happens |

## 4. Components

**Hash table** (`src/hashtable.c`): own implementation, separate chaining, grows when load factor passes ~0.75. Keys and values are heap-allocated strings; the table owns them.

**Eviction policies** (`src/policy_lru.c`, `src/policy_lfu.c`) behind one interface of function pointers: `on_insert`, `on_access`, `on_remove`, `pick_victim`. The cache core never knows which policy it holds.
- **LRU:** doubly linked list, most recent at head. Access moves a node to the head; victim is the tail. O(1).
- **LFU:** the O(1) frequency-bucket scheme: a list of frequency nodes, each holding a list of keys with that count. Ties are broken by least recently used within the lowest frequency. O(1).

**Cache core** (`src/cache.c`): ties hash table + policy + capacity together. Emits an event on every operation (hit, miss, insert, evict, delete) through a callback. Has no I/O.

**Simulated backend** (`src/backend.c`): on a miss the daemon "fetches" the value, generates it deterministically from the key, and records a *virtual* latency (e.g. 50 ms). It does not actually sleep, so the event loop never blocks; the stats report "time saved by hits".

**Server** (`src/server.c`): a single process, single thread, `poll()` event loop over a Unix domain socket. Many clients at once, no locking needed.

**Protocol:** one text line per command, one line reply.
- `GET k`, `SET k v`, `DEL k`, `STATS`, `DUMP` (current slots in policy order, with frequencies for LFU), `SUBSCRIBE` (turns the connection into an event stream).
- Events: `EVT hit k`, `EVT miss k`, `EVT insert k`, `EVT evict k`, `EVT del k`.
- Malformed input gets `ERR <reason>` and never crashes the daemon.

**Daemon behaviour:** foreground by default (best for demos); `--daemon` does `fork` + `setsid`, redirects stdio, writes a log. `SIGTERM`/`SIGINT` shut down cleanly (close socket, unlink socket file, free everything). `SIGUSR1` dumps stats to the log.

**Load generator** patterns: `uniform`, `zipf` (a few hot keys, long tail — where LFU shines), `scan` (sequential sweep — where LRU suffers), `shift` (hot set changes midway — where LFU lags). Seeded so runs repeat exactly.

**Viewer** (ncurses): per daemon, a panel with
- the slots as boxes in policy order (LRU: recency; LFU: frequency counts), the next victim highlighted;
- a scrolling event log (`HIT user7`, `MISS user9 → insert, evict user2`) with colours;
- counters: hits, misses, evictions, hit rate, a hit-rate sparkline over time, virtual time saved.
Two panels side by side when given two sockets, with a banner saying which policy leads.

The viewer is a pure client: everything beyond the daemon's protocol is done outside the cache core.
- **Explains:** policy title, a NEXT VICTIM line (and why), and a LAST REQUEST story (hit/miss, what was evicted and why, what was stored).
- **Drives traffic:** the viewer sends the same generated `GET` to every daemon. Keys: `space` run/stop, `n` one request, `+/-` speed, `1-4` pattern, `[ ]` key count, `r` reset, `:` manual commands, `t` command target, `h` help, `q` quit.
- **Slow motion (`s`):** events wait in a per-panel queue and are shown one per step; the slot boxes are refreshed only when the queue is empty, so "evict" is seen before "insert".
- **Reset** needs no daemon command: the viewer `DEL`s every key from `DUMP` and keeps a counter baseline.
- Limits: draws at most 128 slots; needs about 76x20 for two panels.

## 5. Approaches considered

1. **Single process + `poll()` event loop — chosen.** No locks, easiest to get right, fits the course (processes, signals, file descriptors), and is how Redis works.
2. Multithreaded (pthread per client + mutex): more concurrency to show off, but races/deadlocks eat time and the cache lock serialises the work anyway.
3. Library only, no daemon: simplest, but not a daemon.

Visualizer: ncurses TUI chosen over a GTK/SDL window (heavier, less portable) and a browser page (web code outside the course).

## 6. Build order (milestones)

1. **Core:** hash table + LRU + unit tests. *Done when* tests pass under ASan.
2. **LFU** + tests, including tie-breaking. *Done when* a scripted access sequence evicts exactly the expected keys for both policies.
3. **Server + `cachectl`:** socket, protocol, STATS/DUMP, clean shutdown.
4. **Daemon mode, signals, logging.**
5. **Backend + `loadgen`:** reproducible traffic, hit-rate numbers for each pattern.
6. **Event stream + `viewer`:** one panel, then the side-by-side mode.
7. **Stretch (only if time):** save cache to disk on shutdown and reload on start (ties to the file I/O lectures); a benchmark table for the report.

M1–M5 is the graded-safe core. M6 is the visualizer. M7 is optional.

## 7. Testing

- Unit tests (plain `assert`, `make test`) for hash table, LRU, LFU, cache core.
- Run everything under `-fsanitize=address,undefined`; valgrind where available (on macOS, ASan is the practical choice).
- A shell integration test: start `cached`, run `cachectl` commands, check replies and `STATS`.
- Fuzz-ish test: send garbage lines and oversized input, daemon must stay up.

## 8. Calls I made (please check)

- Plain C11, POSIX only, builds on macOS and Linux; ncurses as the only external dependency.
- Unix domain socket, not TCP.
- Simulated backend uses virtual latency, not real sleeping.
- LFU ties broken by least recently used.
- Max key length 64 bytes, max value 1024 bytes, capacity counted in items (not bytes).
- Two daemons plus one viewer for the side-by-side comparison, rather than one daemon running both policies.
- Assumed the course covers or allows sockets and signals; if the instructor limits this, M3–M4 would change.

## 9. Left to the builder

File/function naming inside `src/`, exact hash function, exact UI layout and colours, resize handling in ncurses, log format.
