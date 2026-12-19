# Study Guide (English, super simple)

One file: `go/main/study/onefile/main.go` (~1670 lines, Go standard library only), split among **9 roles** (balanced, ~130-260 lines each).
Every person owns real code and presents it. Nobody is "GUI only".

```sh
cd go/main/study/onefile
go run . selftest             # must print PASS
go run . bench                # hit-rate table for all algorithms
go run . web 127.0.0.1:8081   # the website + API
```

## The idea in 30 seconds
- A **cache** is a small shelf next to you that avoids the slow trip to the warehouse (the backend, 50 ms).
- The shelf is small (`capacity`). When it is full and something new arrives, we must throw something out. **Choosing what is the whole job of the algorithm.**
- `Cache` stores the values; the policy remembers only keys and names the victim.
- **Hit** = found on the shelf. **Miss** = fetch from the backend and store it (read-through).

## Role 1 — Cache core (lines 1–163)
`Cache` = `values` map + a policy + `Stats`; methods `Get/Set/Delete/Dump`.
The `policy` interface has 4 methods: `hit` (was used), `admit` (new key, returns the victim if full), `forget` (removed), `dump` (show order).
*Say:* "The cache never knows which algorithm it runs; that is why we swap five of them without touching anything else." Events: `hit miss insert update evict delete`.

## Role 2 — LRU + LFU (164–299)
### LRU (164–206)
One linked list. Used key moves to the front; the victim is the back. O(1) via a map to list nodes. Weakness: a big scan flushes everything useful.

### LFU (207–299)
Counts uses. One list per count plus `lowest`. Victim = oldest in the `lowest` list. Strong on zipf (1397 hits), weak on shift (old favourites stay forever).

## Role 3 — LRFU + 2Q (300–487) *(bonus)*
### LRFU (300–382)
Score per key: each use adds 1, old score fades: `score = 1 + score × 0.5^(λ·Δt)`, λ = 0.1. Evict the lowest. λ = 0 behaves like LFU, big λ like LRU. Time is a logical clock (counts operations).

### 2Q (383–487)
`in` (FIFO waiting room, a quarter of capacity), `main` (LRU for proven keys), and a **ghost list** (names only of keys evicted from `in`). One-timers die in `in`; a key seen again while a ghost goes straight to `main`. So scans never pollute `main`.

## Role 4 — ARC (488–620) *(bonus)*
`T1` (seen once), `T2` (seen 2+ times), ghosts `B1`, `B2`, and an adaptive `target`. A ghost hit in B1 grows T1 (workload is new); in B2 grows T2 (workload repeats). It tunes itself.

## Role 5 — Protocol and daemon (621–884)
Unix-socket daemon, line protocol: `GET`, `SET`, `DEL`, `STATS`, `DUMP`, `SUBSCRIBE`, `QUIT`; errors reply `ERR ...`. `parse` reads a line, `execute` runs it (shared with the web bridge). GET miss = read-through. A mutex guards the cache; each client gets a goroutine and an output channel. `SUBSCRIBE` pushes `EVT hit key` live. Clean shutdown on SIGINT; refuses to steal a live socket.

## Role 6 — Workload, benchmark, load, `main()` (885–1016 and 1601–end)
Deterministic generator (xorshift64, seed 42): `uniform`, `zipf`, `scan`, `shift` (popularity changes every 300). `bench` runs 2000 requests per policy; `load` hammers a real daemon.
**Golden numbers (cap 16, 60 keys):** zipf → lru 1239, lfu 1397, lrfu 1269, 2q 1290, arc 1291; scan → all 0.

## Roles 7, 8, 9 — Web bridge (1017–1419) and self-test (1420–1600)
- **Role 7** Bridge core (1017–1211): state, one cache per policy, ticker, SSE publish.
- **Role 8** HTTP API + SSE (1212–1419): handlers, validation, `/api/events`.
- **Role 9** Self-test (1420–1600): golden numbers, invariants, parser, daemon, HTTP.
Browsers can't open Unix sockets, so the bridge holds one cache per policy, feeds them **the same requests**, and serves JSON.
Routes: `/api/health /api/state /api/config /api/step /api/cmd /api/reset /api/events`.
`/api/events` is **SSE**: `state` every 500 ms, `evt` per operation. Validation: keys 1..500, capacity 1..200, rate 0.5..200, step 1..5000; bad input → 400; QUIT/SUBSCRIBE rejected on `/api/cmd`.
`selftest` checks golden numbers, invariants (size ≤ capacity, dump == stored keys), the parser, a real daemon and the HTTP API.

## Cheat sheet
| Algorithm | Evicts | Wins at | Loses at |
|---|---|---|---|
| LRU | oldest use | normal work | scans |
| LFU | fewest uses | zipf | shift |
| LRFU | lowest score | in between | — |
| 2Q | oldest in `in` first | scans | — |
| ARC | per `target` | adapts | extra memory |

## Likely questions
1. **Why 0% on scan for everyone?** Every key is new and never repeats.
2. **Why a fixed seed?** Fair, repeatable comparison (golden tests).
3. **Why a mutex?** Several goroutines touch one cache.
4. **2Q vs ARC?** 2Q has fixed sizes; ARC tunes `target` itself.
5. **Why does GET also SET?** Read-through on a miss.

## Role split (balanced, ~130-230 lines each, all code)
| # | Role | Lines | Size |
|---|---|---|---|
| 1 | Cache core (header + `Cache` + the interface) | 1-163 | 163 |
| 2 | LRU + LFU together | 164-299 | 136 |
| 3 | LRFU + 2Q | 300-487 | 188 |
| 4 | ARC | 488-620 | 133 |
| 5 | Protocol + daemon (Unix socket) - *Ammar's* | 621-884 | 264 |
| 6 | Workload + benchmark + load + `main()` | 885-1016 and 1601-end | 206 |
| 7 | Bridge core (state, ticker, SSE publish) | 1017-1211 | 195 |
| 8 | HTTP API + SSE (handlers, validation) | 1212-1419 | 208 |
| 9 | Self-test (+ `contains`/`findPage`) | 1420-1600 | 181 |

(ARC is the hardest algorithm so it gets fewer lines; LRU is the easiest so it is paired with LFU.)


The GUI is explained in `GUI-AND-ALGORITHMS-EN.md`.
