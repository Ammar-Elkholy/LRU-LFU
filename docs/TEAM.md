# Team roles (9 people)

Everything is Go except the web page. The five algorithms live in **one file**,
`go/cache/cache.go`, one numbered section each, so each person presents their own role.

| # | Role | Lines in `go/main/study/onefile/main.go` | Size | Be ready to explain |
|---|------|------|------|---------------------|
| 1 | Cache core | 1-163 | 163 | `Cache`, the `policy` interface (`hit`/`admit`/`forget`/`dump`), events, stats; why the policy only picks the victim |
| 2 | LRU + LFU | 164-299 | 136 | LRU: one list, back = victim. LFU: a list per use-count, `lowest`, ties go to the oldest |
| 3 | LRFU + 2Q | 300-487 | 188 | LRFU: score = uses decayed by age (lambda 0.1). 2Q: `in` probation, `main`, ghost list; scan resistant |
| 4 | ARC | 488-620 | 133 | T1/T2, ghosts B1/B2, the adaptive `target` |
| 5 | Protocol + daemon (Ammar) | 621-884 | 264 | Unix socket, line protocol, `parse`/`execute`, mutex + goroutine per client, SUBSCRIBE |
| 6 | Workload + bench + load + `main()` | 885-1016, 1601-end | 206 | xorshift64, uniform/zipf/scan/shift, golden hit counts, `bench`, `load`, command dispatch |
| 7 | Bridge core | 1017-1211 | 195 | One cache per policy fed the same requests, ticker loop, SSE publish |
| 8 | HTTP API + SSE | 1212-1419 | 208 | `/api/*` handlers, validation, Server-Sent Events |
| 9 | Self-test | 1420-1600 | 181 | Golden numbers, invariants, parser, daemon + HTTP checks, `selftest` |

Every role is code. The study guides are `ZAKER-YASTA-AR.md` and `STUDY-GUIDE-EN.md`; the GUI and algorithm explainers are `GUI-AND-ALGORITHMS-AR.md` / `-EN.md`.

## Policies at a glance

| Policy | Evicts | Badge in GUI |
|---|---|---|
| LRU | longest unused | none |
| LFU | fewest uses | `xN` use count |
| LRFU | lowest decayed score | score |
| 2Q | oldest in `in`, else `main` | `in` / `main` |
| ARC | from T1 or T2, whichever `target` says | `T1` / `T2` |

## Run

```sh
cd go && make            # or: go build ./... && go test -race ./...
go run ./cmd/weblab      # then open http://127.0.0.1:8081
sh tests/web_api.sh      # with weblab running
```

Opening `go/web/index.html` from `file://` runs the in-browser demo with all five policies (same numbers as Go).
The one-file version: `cd go/main/study/onefile && go run . selftest | bench | web ADDR`.
