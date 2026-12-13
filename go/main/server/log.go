package server

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// The log goes to stdout until OpenLog points it at a file.
var (
	logMu  sync.Mutex
	logOut io.Writer = os.Stdout
)

// OpenLog makes later Logf calls append to the file at path.
func OpenLog(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	logMu.Lock()
	logOut = f
	logMu.Unlock()
	return nil
}

// Logf writes one line: "[YYYY-MM-DD HH:MM:SS] message".
func Logf(format string, args ...any) {
	logMu.Lock()
	defer logMu.Unlock()
	fmt.Fprintf(logOut, "[%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, args...))
}
