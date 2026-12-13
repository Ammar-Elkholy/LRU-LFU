# c/gui

`lab.html` is the browser lab. Open it directly: it runs in demo mode (built-in simulation).
To use it against real C daemons it needs a bridge: run the weblab from `go/main` or `rust/main`
with `--lru-socket` / `--lfu-socket` pointing at your `c/main/bin/cached` sockets, and open the bridge's URL.
