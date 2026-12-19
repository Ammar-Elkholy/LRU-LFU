# LRU / LFU Caching Daemon

A small cache server (LRU and LFU eviction) written three times: C, Go, Rust.
Same protocol, same tests, same behaviour. Course: CSC4041 Systems Programming.

## Folders

```
c/main/     C daemon + tools (cached, cachectl, loadgen, viewer), unit tests, study file
c/gui/      lab.html - the browser lab (demo mode)
go/main/    Go version (cache, server, workload, weblab bridge), tests, study file
go/gui/     lab.html (same page)
rust/main/  Rust version (plain rustc, std only), tests, study file
rust/gui/   lab.html (same page)
```

**Go bonus:** the Go version also has LRFU, 2Q and ARC (5 policies total), all in one file,
`go/main/cache/cache.go`. The lab page lets you show/hide policies, run scenarios and bursts,
and replay your own key sequence. `make -C go/main enginetest` checks the in-browser demo
against the Go hit counts. Who-does-what for 9 people: `docs/TEAM.md`.

Each `main/` has a `study/lru_lfu.*` file: LRU + LFU in ONE file, the best place to start reading.

## How to run

```sh
# C  (needs a C compiler; the viewer needs ncurses)
make -C c/main                 # builds c/main/bin/{cached,cachectl,loadgen,viewer}
make -C c/main test            # unit tests (with sanitizers)
make -C c/main integration     # real daemon end to end

# Go
make -C go/main test integ     # vet + tests (-race), then the shared integration test
make -C go/main web            # browser lab at http://127.0.0.1:8081

# Rust
make -C rust/main test check integ
make -C rust/main web          # browser lab at http://127.0.0.1:8082
```

The Go and Rust `integ` targets build the C `cachectl` from `c/main` and run `c/main/tests/integration.sh`
against their own daemon. `webtest` (Go/Rust Makefiles) runs `c/main/tests/web_api.sh` (needs node + curl).

Quick try: `bin/cached --policy lru --capacity 5 --socket /tmp/cached.sock` then
`bin/cachectl --socket /tmp/cached.sock set a 1` / `get a` / `stats`.

## Browser lab (GUI)

Open `c/gui/lab.html` directly: it runs in demo mode. To drive real daemons, run the Go or Rust
`weblab` bridge (`--lru-socket` / `--lfu-socket`, see `go/main/bin/weblab -h`) and open its URL.

## Zaker pages (study pages, open in a browser)

- [c/main/zaker-yasta.html](c/main/zaker-yasta.html) - the C version
- [go/main/zaker-yasta-go.html](go/main/zaker-yasta-go.html) - the Go version
- [rust/main/zaker-yasta-rust.html](rust/main/zaker-yasta-rust.html) - the Rust version

Also `c/main/explainer.html`: what a cache, LRU and LFU are.
