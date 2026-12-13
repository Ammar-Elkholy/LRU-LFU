package server

import (
	"bufio"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lrulfu/cache"
)

// start runs a server on a temp socket and stops it when the test ends.
func start(t *testing.T, policy string, capacity int) string {
	t.Helper()
	c, err := cache.New(capacity, policy)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(os.TempDir(), "srvtest-"+strings.ReplaceAll(t.Name(), "/", "_")+".sock")
	srv, err := Listen(path, c)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Run()
	t.Cleanup(func() {
		srv.Stop()
		<-srv.done
	})
	return path
}

// conn is a tiny test client.
type tc struct {
	t *testing.T
	c net.Conn
	r *bufio.Reader
}

func dial(t *testing.T, path string) *tc {
	t.Helper()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return &tc{t, c, bufio.NewReader(c)}
}

func (c *tc) read() string {
	c.t.Helper()
	c.c.SetReadDeadline(time.Now().Add(3 * time.Second))
	s, err := c.r.ReadString('\n')
	if err != nil {
		c.t.Fatalf("read: %v (got %q)", err, s)
	}
	return strings.TrimSuffix(s, "\n")
}

func (c *tc) ask(line string) string {
	c.t.Helper()
	if _, err := c.c.Write([]byte(line + "\n")); err != nil {
		c.t.Fatal(err)
	}
	return c.read()
}

func expect(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSetGetMissHit(t *testing.T) {
	c := dial(t, start(t, "lru", 3))
	expect(t, c.ask("set a 1"), "OK")
	expect(t, c.ask("GET a"), "HIT 1")
	expect(t, c.ask("get b"), "MISS value-of-b")
	expect(t, c.ask("get b"), "HIT value-of-b")
	expect(t, c.ask("set s hello big world"), "OK")
	expect(t, c.ask("get s"), "HIT hello big world")
	expect(t, c.ask("del s"), "OK")
	expect(t, c.ask("del s"), "NOTFOUND")
}

func TestStats(t *testing.T) {
	c := dial(t, start(t, "lfu", 3))
	c.ask("get a") // miss
	c.ask("get a") // hit
	c.ask("get a") // hit
	expect(t, c.ask("stats"), "hits=2 misses=1 evictions=0 size=1/3 policy=lfu saved_ms=100")
}

func TestDumpOrder(t *testing.T) {
	c := dial(t, start(t, "lru", 3))
	expect(t, c.ask("dump"), "") // empty cache: an empty line
	c.ask("get a")
	c.ask("get b")
	c.ask("get c")
	expect(t, c.ask("dump"), "a:0 b:0 c:0")
	c.ask("get d") // evicts a
	expect(t, c.ask("dump"), "b:0 c:0 d:0")
}

func TestErrors(t *testing.T) {
	c := dial(t, start(t, "lru", 3))
	expect(t, c.ask(""), "ERR empty command")
	expect(t, c.ask("xx"), "ERR unknown command")
	expect(t, c.ask("get"), "ERR missing key")
	expect(t, c.ask("set a"), "ERR missing value")
	expect(t, c.ask("stats now"), "ERR this command takes no arguments")
	expect(t, c.ask("get "+strings.Repeat("k", 70)), "ERR key too long (max 64)")
	expect(t, c.ask("set a "+strings.Repeat("v", 1100)), "ERR value too long (max 1024)")
	expect(t, c.ask("set a 1"), "OK") // still alive
}

func TestLineTooLong(t *testing.T) {
	c := dial(t, start(t, "lru", 3))
	c.c.Write([]byte(strings.Repeat("a", 5000)))
	expect(t, c.read(), "ERR line too long")
	c.c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.r.ReadString('\n'); err == nil {
		t.Error("connection should be closed after ERR line too long")
	}
	// the daemon itself must still work
	c2 := dial(t, c.c.RemoteAddr().String())
	expect(t, c2.ask("set z 1"), "OK")
}

func TestQuit(t *testing.T) {
	c := dial(t, start(t, "lru", 3))
	expect(t, c.ask("quit"), "OK")
	c.c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.r.ReadString('\n'); err == nil {
		t.Error("connection should be closed after QUIT")
	}
}

func TestTooManyClients(t *testing.T) {
	path := start(t, "lru", 3)
	var held []*tc
	for i := 0; i < MaxClients; i++ {
		c := dial(t, path)
		expect(t, c.ask("set a 1"), "OK") // makes sure the server has accepted it
		held = append(held, c)
	}
	extra := dial(t, path)
	expect(t, extra.read(), "ERR too many clients")
	_ = held
}

func TestSubscriberEventOrder(t *testing.T) {
	path := start(t, "lru", 2)
	sub := dial(t, path)
	expect(t, sub.ask("subscribe"), "OK")
	c := dial(t, path)
	c.ask("get a")
	c.ask("get b")
	for range 4 { // miss+insert for a and for b
		sub.read()
	}
	c.ask("get c") // full miss: miss, evict, insert
	expect(t, sub.read(), "EVT miss c")
	expect(t, sub.read(), "EVT evict a")
	expect(t, sub.read(), "EVT insert c")
}

// A subscriber that never reads must not stall the cache or other clients.
func TestSlowSubscriberDoesNotStall(t *testing.T) {
	path := start(t, "lru", 2)
	slow := dial(t, path)
	expect(t, slow.ask("subscribe"), "OK") // ...and now it never reads again

	c := dial(t, path)
	start := time.Now()
	for i := 0; i < 20000; i++ {
		if _, err := c.c.Write([]byte("get key" + strings.Repeat("x", i%5) + "\n")); err != nil {
			t.Fatal(err)
		}
		c.read()
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("cache owner was stalled by a slow subscriber: %v", d)
	}
	expect(t, c.ask("set z 1"), "OK")
}

func TestSocketInUseAndStale(t *testing.T) {
	path := start(t, "lru", 3)
	c, _ := cache.New(3, "lru")
	if _, err := Listen(path, c); err == nil {
		t.Error("second daemon on the same socket should be refused")
	}
	// a stale file (nobody listening) is replaced
	stale := filepath.Join(os.TempDir(), "srvtest-stale.sock")
	os.WriteFile(stale, nil, 0o600)
	srv, err := Listen(stale, c)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Run()
	srv.Stop()
	<-srv.done
	if _, err := os.Stat(stale); err == nil {
		t.Error("socket file should be removed on shutdown")
	}
}
