// cachectl - command-line client for the daemon.
//
//	cachectl [--socket PATH] get KEY | set KEY VALUE | del KEY | stats | dump
//
// It joins its arguments into one line, sends it, prints the one-line reply.
// Exit status: 0 on success, 1 if the daemon answered ERR or is unreachable.
package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"strings"
)

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

func main() {
	socketPath := "/tmp/cached-go.sock"
	args := os.Args[1:]
	if len(args) >= 2 && args[0] == "--socket" {
		socketPath = args[1]
		args = args[2:]
	}
	if len(args) == 0 {
		fail("usage: cachectl [--socket PATH] get KEY | set KEY VALUE | del KEY | stats | dump")
	}

	line := strings.Join(args, " ")
	if len(line)+1 >= 2048 {
		fail("command too long")
	}

	conn, err := net.Dial("unix", socketPath)
	if err != nil {
		fail("cannot connect to %s (is cached running?)", socketPath)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte(line + "\n")); err != nil {
		fail("write: %v", err)
	}

	reply, _ := bufio.NewReader(conn).ReadString('\n') // whatever arrived, up to the newline
	fmt.Print(reply)
	if !strings.HasSuffix(reply, "\n") {
		fmt.Println()
	}
	if strings.HasPrefix(reply, "ERR") {
		os.Exit(1)
	}
}
