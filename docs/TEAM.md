# Team roles (9 people)

Everything is Go except the web page. The five algorithms live in **one file**,
`go/cache/cache.go`, one numbered section each, so each person presents their own part.

| # | Role | Owns | Be ready to explain |
|---|------|------|---------------------|
| 1 | Cache core | `cache.go` section 1: `Cache`, the `policy` interface (`hit`/`admit`/`forget`/`dump`), `Get`/`Set`/`Delete`, events, stats | How one `Cache` runs any policy; why the policy only picks the victim |
| 2 | LRU | `cache.go` section 2 | One list, front = just used, back = victim |
| 3 | LFU | `cache.go` section 3 | Use counts, lists per count, `lowest`, ties go to the oldest |
| 4 | LRFU (bonus) | `cache.go` section 4 | Score = uses decayed by age (lambda 0.1); between LRU and LFU |
| 5 | 2Q (bonus) | `cache.go` section 5 | `in` probation queue, `main` queue, ghost list; why a scan can't flush it |
| 6 | ARC (bonus) | `cache.go` section 6 | T1/T2, ghosts B1/B2, the adaptive `target` |
| 7 | Daemon and protocol | `go/server/`, `go/cmd/cached`, `cachectl` | Unix socket, GET/SET/DEL/STATS/DUMP/SUBSCRIBE/QUIT, one goroutine per client |
| 8 | Web bridge and HTTP API | `go/weblab/`, `go/cmd/weblab`, `go/workload/`, `go/cmd/loadgen` | One daemon per policy fed the same workload; `/api/state`, `/api/cmd`, SSE |
| 9 | GUI, tests, docs | `go/web/index.html`, `cache_test.go`, `tests/web_api.sh`, README | Per-policy panels and chart, the badges, the demo fallback, how to run the tests |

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

Opening `go/web/index.html` from `file://` runs the in-browser demo, which only has LRU and LFU.
All five policies need the Go server.
