// cached - the caching daemon.
//
//	cached [--policy lru|lfu|lrfu|2q|arc] [--capacity N] [--socket PATH] [--daemon --log FILE]
//
// Startup order matters: everything that can fail (capacity, policy, socket
// in use) is checked BEFORE we detach, so the error reaches the terminal and
// the exit code is 1.
package main

import (
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"lrulfu/cache"
	"lrulfu/server"
)

func usage() {
	fmt.Fprintln(os.Stderr, "usage: cached [--policy lru|lfu|lrfu|2q|arc] [--capacity N] [--socket PATH]\n"+
		"              [--daemon --log FILE]")
}

// atol reads a leading integer like C atol: "12abc" is 12, "abc" is 0.
func atol(s string) int {
	n, sign, i := 0, 1, 0
	if i < len(s) && (s[i] == '-' || s[i] == '+') {
		if s[i] == '-' {
			sign = -1
		}
		i++
	}
	for ; i < len(s) && s[i] >= '0' && s[i] <= '9'; i++ {
		n = n*10 + int(s[i]-'0')
	}
	return sign * n
}

func main() {
	policy, socketPath, logPath := "lru", "/tmp/cached-go.sock", ""
	capacity, daemon := 5, false

	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		hasValue := i+1 < len(args)
		switch {
		case args[i] == "--policy" && hasValue:
			i++
			policy = args[i]
		case args[i] == "--capacity" && hasValue:
			i++
			capacity = atol(args[i])
		case args[i] == "--socket" && hasValue:
			i++
			socketPath = args[i]
		case args[i] == "--log" && hasValue:
			i++
			logPath = args[i]
		case args[i] == "--daemon":
			daemon = true
		default:
			usage()
			os.Exit(1)
		}
	}

	if capacity < 1 {
		fmt.Fprintln(os.Stderr, "capacity must be at least 1")
		os.Exit(1)
	}
	if daemon && logPath == "" {
		fmt.Fprintln(os.Stderr, "--daemon needs --log FILE (a daemon has no terminal to print to)")
		os.Exit(1)
	}
	c, err := cache.New(capacity, policy)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot create cache (policy must be one of: "+strings.Join(cache.Policies, ", ")+")")
		os.Exit(1)
	}

	// Parent of a --daemon start: check the socket, start the detached copy, leave.
	if daemon && !server.IsDaemonChild() {
		if server.InUse(socketPath) {
			fmt.Fprintf(os.Stderr, "another daemon is already listening on %s\n", socketPath)
			os.Exit(1)
		}
		if err := server.OpenLog(logPath); err != nil { // fail early if the log is unusable
			fmt.Fprintf(os.Stderr, "cannot open log file: %v\n", err)
			os.Exit(1)
		}
		if err := server.Detach(os.Args[1:], socketPath); err != nil {
			fmt.Fprintln(os.Stderr, "cannot daemonize:", err)
			os.Exit(1)
		}
		return
	}

	// Foreground run, or the detached child.
	if logPath != "" {
		if err := server.OpenLog(logPath); err != nil {
			fmt.Fprintf(os.Stderr, "cannot open log file: %v\n", err)
			os.Exit(1)
		}
	}
	srv, err := server.Listen(socketPath, c)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	// @snippet signals
	signal.Ignore(syscall.SIGHUP)
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGUSR1)
	go func() {
		for sig := range sigs {
			if sig == syscall.SIGUSR1 {
				srv.LogStats()
			} else {
				srv.Stop()
			}
		}
	}()
	// @end

	server.Logf("cached started: policy=%s capacity=%d socket=%s", policy, capacity, socketPath)
	srv.Run()
	server.Logf("cached stopping")
}
