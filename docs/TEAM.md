# Team roles (9 people)

Everything is Go except the web page. The five algorithms live in **one file**,
`go/cache/cache.go`, one numbered section each, so each person presents their own part.

| # | Role | Owns (all in `go/main/study/onefile/main.go`) | Be ready to explain |
|---|------|------|---------------------|
| 1 | Cache core | Part 1 (lines 49-163) | `Cache`, the `policy` interface (`hit`/`admit`/`forget`/`dump`), events, stats; why the policy only picks the victim |
| 2 | LRU | Part 2 | One list, front = just used, back = victim |
| 3 | LFU | Part 3 | Use counts, a list per count, `lowest`, ties go to the oldest |
| 4 | LRFU (bonus) | Part 4 | Score = uses decayed by age (lambda 0.1); between LRU and LFU |
| 5 | 2Q (bonus) | Part 5 | `in` probation queue, `main`, ghost list; why a scan can't flush it |
| 6 | ARC (bonus) | Part 6 | T1/T2, ghosts B1/B2, the adaptive `target` |
| 7 | Protocol + daemon | Part 7 | Unix socket, line protocol, `parse`/`execute`, mutex + goroutine per client, SUBSCRIBE |
| 8 | Workload + benchmark + load | Part 8 | xorshift64, uniform/zipf/scan/shift, golden hit counts, `bench`, `load` |
| 9 | Web bridge + API + SSE + self-test | Part 9 | One cache per policy fed the same requests, validation, `/api/*`, SSE, `selftest` |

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
