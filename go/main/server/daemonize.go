package server

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// childMarker is set in the environment of the detached child so it knows it
// must not detach again.
const childMarker = "CACHED_DETACHED_CHILD"

// IsDaemonChild reports whether this process is the detached copy.
func IsDaemonChild() bool { return os.Getenv(childMarker) == "1" }

// Detach starts a copy of this program in its own session (Setsid: no
// terminal, so Ctrl-C or closing the terminal cannot reach it) with stdio on
// /dev/null, and returns once that copy is serving on socketPath. The caller
// (the parent) then exits 0.
//
// Go cannot fork() safely, so we re-run ourselves instead. The child then
// holds the socket, which is why the caller validates everything first.
func Detach(args []string, socketPath string) error {
	devnull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer devnull.Close()

	// @snippet detach
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), childMarker+"=1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = devnull, devnull, devnull
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	// @end

	// Wait until the child answers on the socket, or dies trying.
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-exited:
			return fmt.Errorf("daemon exited during startup (see the log file)")
		case <-deadline:
			return fmt.Errorf("daemon did not start within 5 seconds")
		case <-time.After(20 * time.Millisecond):
			if InUse(socketPath) {
				return nil
			}
		}
	}
}
