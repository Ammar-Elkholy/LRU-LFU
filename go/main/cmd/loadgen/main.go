// loadgen - sends a repeatable stream of GET requests to one or more daemons.
//
//	loadgen --socket PATH [--socket PATH2 ...] [--pattern uniform|zipf|scan|shift]
//	        [--keys N] [--requests N] [--delay-ms N] [--seed N]
//
// Every request goes to EVERY socket, so you can point it at an LRU daemon and
// an LFU daemon and compare them on exactly the same traffic.
package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"lrulfu/workload"
)

const maxSockets = 4

// conn is one daemon connection with a buffered reader for its replies.
type conn struct {
	c net.Conn
	r *bufio.Reader
}

// ask sends one line and returns the one-line reply (without the newline).
func (c *conn) ask(line string) (string, error) {
	if _, err := c.c.Write([]byte(line + "\n")); err != nil {
		return "", err
	}
	reply, err := c.r.ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(reply, "\n"), nil
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: loadgen --socket PATH [--socket PATH2] [--pattern uniform|zipf|scan|shift]\n"+
		"               [--keys N] [--requests N] [--delay-ms N] [--seed N]")
	os.Exit(1)
}

func main() {
	var paths []string
	pattern, _ := workload.FromName("zipf")
	keys, requests, delayMS := 100, 1000, 0
	seed := uint64(42)

	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		hasValue := i+1 < len(args)
		num := func() int { i++; n, _ := strconv.Atoi(args[i]); return n }
		switch {
		case args[i] == "--socket" && hasValue && len(paths) < maxSockets:
			i++
			paths = append(paths, args[i])
		case args[i] == "--pattern" && hasValue:
			i++
			p, ok := workload.FromName(args[i])
			if !ok {
				fmt.Fprintf(os.Stderr, "unknown pattern: %s\n", args[i])
				os.Exit(1)
			}
			pattern = p
		case args[i] == "--keys" && hasValue:
			keys = num()
		case args[i] == "--requests" && hasValue:
			requests = num()
		case args[i] == "--delay-ms" && hasValue:
			delayMS = num()
		case args[i] == "--seed" && hasValue:
			i++
			seed, _ = strconv.ParseUint(args[i], 10, 64)
		default:
			usage()
		}
	}
	if len(paths) == 0 || keys < 1 || requests < 0 {
		fmt.Fprintln(os.Stderr, "need at least one --socket, and --keys >= 1")
		os.Exit(1)
	}

	conns := make([]*conn, len(paths))
	for i, p := range paths {
		c, err := net.Dial("unix", p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cannot connect to %s\n", p)
			os.Exit(1)
		}
		conns[i] = &conn{c, bufio.NewReader(c)}
	}

	// For "shift", the hot keys move once, halfway through the run.
	work := workload.New(pattern, keys, seed, requests/2)
	for n := 0; n < requests; n++ {
		line := fmt.Sprintf("GET key%d", work.Next())
		for i, c := range conns {
			if _, err := c.ask(line); err != nil {
				fmt.Fprintf(os.Stderr, "lost connection to %s\n", paths[i])
				os.Exit(1)
			}
		}
		if delayMS > 0 {
			time.Sleep(time.Duration(delayMS) * time.Millisecond)
		}
	}

	for i, c := range conns {
		if reply, err := c.ask("STATS"); err == nil {
			fmt.Printf("%s: %s\n", paths[i], reply)
		}
		c.c.Close()
	}
}
