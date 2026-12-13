// Package server is the daemon's unix-socket server.
//
// Threading model (mirrors the C poll loop): ONE goroutine, the "owner",
// touches the cache. Everything else only passes messages to it:
//
//	accept goroutine ---- new connection ---> owner
//	reader goroutine ---- one line --------> owner   (one reader per client)
//	owner ---- reply line ---> client's out channel ---> writer goroutine
//
// So the cache needs no locks. A client that stops reading only fills its own
// out channel (or hits the write deadline); the owner never waits for it.
//
// Reading order: Listen -> Run -> handleLine -> reply.
package server

import (
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"lrulfu/cache"
)

const (
	MaxClients   = 64
	LineBufSize  = 2048                   // longest line we accept from a client
	outQueueLen  = 256                    // lines waiting to be written to one client
	writeTimeout = 500 * time.Millisecond // a client must accept a write within this
)

// client is one connection. The fields marked "owner" are only touched by the
// owner goroutine.
type client struct {
	conn       net.Conn
	out        chan string // lines for the writer goroutine; closed by the owner
	subscribed bool        // owner
	closed     bool        // owner: no more output is accepted
}

// Messages sent to the owner goroutine.
type (
	newConn struct{ conn net.Conn }
	gotLine struct {
		c       *client
		line    string
		tooLong bool
	}
	goneConn struct{ c *client }
)

// Server owns the cache and the listening socket.
type Server struct {
	ln      net.Listener
	path    string
	cache   *cache.Cache
	clients map[*client]bool
	inbox   chan any      // messages for the owner
	stop    chan struct{} // closed by Stop
	stats   chan struct{} // LogStats requests
	done    chan struct{} // closed when Run has finished
}

// InUse reports whether a daemon is already answering on this socket path.
func InUse(path string) bool {
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// Listen opens the socket. It refuses if another daemon answers there, and
// removes a stale socket file left behind by a crashed daemon.
func Listen(path string, c *cache.Cache) (*Server, error) {
	if InUse(path) {
		return nil, fmt.Errorf("another daemon is already listening on %s", path)
	}
	os.Remove(path) // stale file
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("cannot listen: %v", err)
	}
	return &Server{
		ln:      ln,
		path:    path,
		cache:   c,
		clients: map[*client]bool{},
		inbox:   make(chan any),
		stop:    make(chan struct{}),
		stats:   make(chan struct{}, 1),
		done:    make(chan struct{}),
	}, nil
}

// Stop asks Run to return. Safe to call from a signal-handling goroutine.
func (s *Server) Stop() {
	select {
	case <-s.stop:
	default:
		close(s.stop)
	}
}

// LogStats asks the owner goroutine to log one "stats ..." line.
func (s *Server) LogStats() {
	select {
	case s.stats <- struct{}{}:
	default: // one is already pending
	}
}

// Run is the owner goroutine: it serves until Stop, then cleans up.
func (s *Server) Run() {
	defer close(s.done)
	s.cache.SetListener(s.onEvent)
	go s.acceptLoop()

	// @snippet owner
	for {
		select {
		case <-s.stop:
			s.shutdown()
			return
		case <-s.stats:
			st := s.cache.Stats()
			Logf("stats hits=%d misses=%d evictions=%d size=%d/%d policy=%s",
				st.Hits, st.Misses, st.Evictions, s.cache.Size(), s.cache.Capacity(), s.cache.PolicyName())
		case m := <-s.inbox:
			switch m := m.(type) {
			case newConn:
				s.addClient(m.conn)
			case gotLine:
				s.handleLine(m.c, m)
			case goneConn:
				s.drop(m.c)
			}
		}
	}
	// @end
}

func (s *Server) shutdown() {
	s.cache.SetListener(nil)
	s.ln.Close() // also removes the socket file
	os.Remove(s.path)
	for c := range s.clients {
		s.drop(c)
	}
}

// send hands a message to the owner, or gives up if the server is stopping.
func (s *Server) send(m any) bool {
	select {
	case s.inbox <- m:
		return true
	case <-s.stop:
		return false
	}
}

// ---------------------------------------------------------------------------
// Connections
// ---------------------------------------------------------------------------

func (s *Server) acceptLoop() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return // listener closed
		}
		if !s.send(newConn{conn}) {
			conn.Close()
			return
		}
	}
}

func (s *Server) addClient(conn net.Conn) {
	if len(s.clients) >= MaxClients {
		go func() { // never block the owner on a stranger
			conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			conn.Write([]byte("ERR too many clients\n"))
			conn.Close()
		}()
		return
	}
	c := &client{conn: conn, out: make(chan string, outQueueLen)}
	s.clients[c] = true
	go s.readLoop(c)
	go writeLoop(c)
}

// readLoop collects bytes, cuts them into lines and passes each to the owner.
// It mirrors the C buffer: a full 2048-byte buffer without a newline is an error.
func (s *Server) readLoop(c *client) {
	defer s.send(goneConn{c})
	var buf [LineBufSize]byte
	n := 0
	for {
		got, err := c.conn.Read(buf[n:])
		n += got
		for {
			nl := indexByte(buf[:n], '\n')
			if nl < 0 {
				break
			}
			if !s.send(gotLine{c: c, line: string(buf[:nl])}) {
				return
			}
			copy(buf[:], buf[nl+1:n])
			n -= nl + 1
		}
		if n == len(buf) {
			s.send(gotLine{c: c, tooLong: true})
			return
		}
		if err != nil {
			return
		}
	}
}

func indexByte(b []byte, x byte) int {
	for i, v := range b {
		if v == x {
			return i
		}
	}
	return -1
}

// writeLoop writes queued lines. If a write takes longer than writeTimeout
// the client is too slow: close the connection (the reader then reports it gone).
// @snippet writer
func writeLoop(c *client) {
	failed := false
	for line := range c.out {
		if failed {
			continue // keep draining so the owner is never blocked
		}
		c.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
		if _, err := c.conn.Write([]byte(line)); err != nil {
			failed = true
			c.conn.Close()
		}
	}
	c.conn.Close() // out was closed: flushed everything, now hang up
}

// @end

// drop forgets a client at once. Lines still queued are discarded.
func (s *Server) drop(c *client) {
	if !s.clients[c] {
		return
	}
	delete(s.clients, c)
	c.subscribed = false
	if !c.closed {
		c.closed = true
		close(c.out)
	}
	c.conn.Close()
}

// closeAfterFlush hangs up once everything already queued has been written.
func (s *Server) closeAfterFlush(c *client) {
	delete(s.clients, c)
	c.subscribed = false
	if !c.closed {
		c.closed = true
		close(c.out) // writeLoop closes the connection after the last line
	}
}

// reply queues one line. A client whose queue is full is dropped.
// @snippet reply
func (s *Server) reply(c *client, format string, args ...any) {
	if c.closed {
		return
	}
	select {
	case c.out <- fmt.Sprintf(format, args...) + "\n":
	default:
		s.drop(c)
	}
}

// @end

// ---------------------------------------------------------------------------
// Cache events -> subscribers (this feeds the visualizer)
// ---------------------------------------------------------------------------

func (s *Server) onEvent(ev cache.EventType, key string) {
	for c := range s.clients {
		if c.subscribed {
			s.reply(c, "EVT %s %s", ev, key)
		}
	}
}

// ---------------------------------------------------------------------------
// Command handling
// ---------------------------------------------------------------------------

func (s *Server) handleLine(c *client, m gotLine) {
	if c.closed {
		return
	}
	if m.tooLong {
		s.reply(c, "ERR line too long")
		s.closeAfterFlush(c)
		return
	}
	cmd := cache.Parse(m.line)
	switch cmd.Type {
	case cache.CmdGet:
		if v, ok := s.cache.Get(cmd.Key); ok {
			s.reply(c, "HIT %s", v)
		} else { // miss: read-through. Fetch from the pretend backend and remember it.
			v := cache.Fetch(cmd.Key)
			s.cache.Set(cmd.Key, v)
			s.reply(c, "MISS %s", v)
		}
	case cache.CmdSet:
		s.cache.Set(cmd.Key, cmd.Value)
		s.reply(c, "OK")
	case cache.CmdDel:
		if s.cache.Delete(cmd.Key) {
			s.reply(c, "OK")
		} else {
			s.reply(c, "NOTFOUND")
		}
	case cache.CmdStats:
		st := s.cache.Stats()
		s.reply(c, "hits=%d misses=%d evictions=%d size=%d/%d policy=%s saved_ms=%d",
			st.Hits, st.Misses, st.Evictions, s.cache.Size(), s.cache.Capacity(),
			s.cache.PolicyName(), st.Hits*cache.BackendLatencyMS)
	case cache.CmdDump:
		var parts []string
		for _, e := range s.cache.Dump() {
			parts = append(parts, fmt.Sprintf("%s:%d", e.Key, e.Freq))
		}
		s.reply(c, "%s", strings.Join(parts, " "))
	case cache.CmdSubscribe:
		c.subscribed = true
		s.reply(c, "OK")
	case cache.CmdQuit:
		s.reply(c, "OK")
		s.closeAfterFlush(c)
	case cache.CmdBad:
		s.reply(c, "ERR %s", cmd.Err)
	}
}
