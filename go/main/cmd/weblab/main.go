// weblab - web bridge between a browser GUI and the LRU/LFU cache daemons.
//
//	weblab [--addr HOST:PORT] [--socket POLICY=PATH ... (all five) | --spawn]
//	       [--capacity N] [--keys N] [--rate R] [--pattern NAME] [--seed N]
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"lrulfu/cache"
	"lrulfu/web"
	"lrulfu/weblab"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8081", "listen address")
	var socketFlags sockets
	flag.Var(&socketFlags, "socket", "POLICY=PATH of a running daemon (repeat for lru, lfu, lrfu, 2q, arc)")
	spawn := flag.Bool("spawn", false, "start in-process daemons (default when no socket flags)")
	capacity := flag.Int("capacity", 16, "cache capacity (spawn mode)")
	keys := flag.Int("keys", 60, "number of distinct keys")
	rate := flag.Float64("rate", 10, "requests per second")
	pattern := flag.String("pattern", "zipf", "uniform|zipf|scan|shift")
	seed := flag.Uint64("seed", 42, "workload seed")
	flag.Parse()

	if len(socketFlags) != 0 && len(socketFlags) != len(cache.Policies) {
		fatal("give a --socket for every policy (" + strings.Join(cache.Policies, ", ") + "), or none")
	}
	if *spawn && len(socketFlags) != 0 {
		fatal("--spawn cannot be combined with --socket")
	}

	b, err := weblab.New(weblab.Options{
		Sockets: socketFlags, Capacity: *capacity,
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

// sockets collects repeated --socket POLICY=PATH flags.
type sockets map[string]string

func (s *sockets) String() string { return fmt.Sprint(map[string]string(*s)) }

func (s *sockets) Set(v string) error {
	name, path, ok := strings.Cut(v, "=")
	if !ok || path == "" || !slices.Contains(cache.Policies, name) {
		return fmt.Errorf("want POLICY=PATH with POLICY one of %s", strings.Join(cache.Policies, ", "))
	}
	if *s == nil {
		*s = sockets{}
	}
	(*s)[name] = path
	return nil
}

func fatal(msg string) {
	fmt.Fprintln(os.Stderr, "weblab:", msg)
	os.Exit(1)
}
