// weblab - web bridge between a browser GUI and the LRU/LFU cache daemons.
//
//	weblab [--addr HOST:PORT] [--lru-socket P --lfu-socket P | --spawn]
//	       [--capacity N] [--keys N] [--rate R] [--pattern NAME] [--seed N]
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"lrulfu/web"
	"lrulfu/weblab"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8081", "listen address")
	lru := flag.String("lru-socket", "", "socket of a running LRU daemon")
	lfu := flag.String("lfu-socket", "", "socket of a running LFU daemon")
	spawn := flag.Bool("spawn", false, "start in-process daemons (default when no socket flags)")
	capacity := flag.Int("capacity", 16, "cache capacity (spawn mode)")
	keys := flag.Int("keys", 60, "number of distinct keys")
	rate := flag.Float64("rate", 10, "requests per second")
	pattern := flag.String("pattern", "zipf", "uniform|zipf|scan|shift")
	seed := flag.Uint64("seed", 42, "workload seed")
	flag.Parse()

	if (*lru == "") != (*lfu == "") {
		fatal("give both --lru-socket and --lfu-socket, or neither")
	}
	if *spawn && *lru != "" {
		fatal("--spawn cannot be combined with socket flags")
	}

	b, err := weblab.New(weblab.Options{
		LRUSocket: *lru, LFUSocket: *lfu, Capacity: *capacity,
		Keys: *keys, Rate: *rate, Pattern: *pattern, Seed: *seed, Index: web.Index,
	})
	if err != nil {
		fatal(err.Error())
	}
	srv := &http.Server{Addr: *addr, Handler: b.Handler(), ReadHeaderTimeout: 5 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	fmt.Println("weblab listening on http://" + *addr)

	select {
	case err := <-errc:
		b.Close()
		fatal(err.Error())
	case <-ctx.Done():
	}
	b.Close() // ends SSE streams and removes spawned sockets
	sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	srv.Shutdown(sctx)
}

func fatal(msg string) {
	fmt.Fprintln(os.Stderr, "weblab:", msg)
	os.Exit(1)
}
