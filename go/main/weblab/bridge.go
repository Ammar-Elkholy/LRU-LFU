// Package weblab is the web bridge: a protocol client that drives two cache
// daemons (LRU and LFU) with one workload and exposes them over HTTP + SSE.
//
// All shared state lives in Bridge and is guarded by Bridge.mu.
package weblab

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"lrulfu/cache"
	"lrulfu/server"
	"lrulfu/workload"
)

const (
	defaultSeed = 42
	shiftEvery  = 100 // requests per phase of the "shift" pattern
	ioTimeout   = 2 * time.Second
)

// Options says how to build a Bridge.
type Options struct {
	LRUSocket, LFUSocket string // both empty = spawn in-process daemons
	Capacity             int    // used in spawn mode
	Keys                 int
	Rate                 float64
	Pattern              string
	Seed                 uint64
	Index                []byte // served at GET /
}

// ---- JSON shapes (the HTTP contract) --------------------------------------

type Entry struct {
	Key  string `json:"key"`
	Freq int    `json:"freq"`
}

type LastEvent struct {
	Type string `json:"type"`
	Key  string `json:"key"`
}

type Side struct {
	Hits      int64      `json:"hits"`
	Misses    int64      `json:"misses"`
	Evictions int64      `json:"evictions"`
	Size      int        `json:"size"`
	Capacity  int        `json:"capacity"`
	Policy    string     `json:"policy"`
	SavedMs   int64      `json:"saved_ms"`
	Dump      []Entry    `json:"dump"`
	Last      *LastEvent `json:"last"`
}

type State struct {
	Impl     string  `json:"impl"`
	Running  bool    `json:"running"`
	Pattern  string  `json:"pattern"`
	Keys     int     `json:"keys"`
	Rate     float64 `json:"rate"`
	Capacity int     `json:"capacity"`
	Seq      int64   `json:"seq"`
	Sent     int64   `json:"sent"`
	LRU      Side    `json:"lru"`
	LFU      Side    `json:"lfu"`
}

// ---- one daemon ------------------------------------------------------------

// side is the bridge's view of one daemon: a command connection (request /
// reply) and a subscribe connection (events only).
type side struct {
	name, path string
	cmd        net.Conn
	cmdR       *bufio.Reader
	sub        net.Conn
	dead       bool           // set when this side is replaced or closed
	base, raw  [3]int64       // STATS counters at last reset / latest raw
	snap       Side           // latest STATS/DUMP view
	srv        *server.Server // spawn mode only
}

func dial(path string) (net.Conn, error) {
	return net.DialTimeout("unix", path, ioTimeout)
}

// call sends one line and reads one reply line. Caller holds Bridge.mu.
// A failed exchange drops the connection so the next call redials.
func (s *side) call(line string) (string, error) {
	if s.cmd == nil {
		c, err := dial(s.path)
		if err != nil {
			return "", err
		}
		s.cmd, s.cmdR = c, bufio.NewReader(c)
	}
	s.cmd.SetDeadline(time.Now().Add(ioTimeout))
	if _, err := fmt.Fprintf(s.cmd, "%s\n", line); err != nil {
		s.dropCmd()
		return "", err
	}
	reply, err := s.cmdR.ReadString('\n')
	if err != nil {
		s.dropCmd()
		return "", err
	}
	return strings.TrimRight(reply, "\r\n"), nil
}

func (s *side) dropCmd() {
	if s.cmd != nil {
		s.cmd.Close()
	}
	s.cmd, s.cmdR = nil, nil
}

// refresh reads STATS and DUMP into s.snap. Caller holds Bridge.mu.
func (s *side) refresh() {
	if r, err := s.call("STATS"); err == nil {
		s.parseStats(r)
	}
	if r, err := s.call("DUMP"); err == nil && !strings.HasPrefix(r, "ERR") {
		d := []Entry{}
		for _, f := range strings.Fields(r) {
			i := strings.LastIndexByte(f, ':')
			if i < 0 {
				continue
			}
			n, _ := strconv.Atoi(f[i+1:])
			d = append(d, Entry{Key: f[:i], Freq: n})
		}
		s.snap.Dump = d
	}
}

// parseStats reads "hits=N misses=N evictions=N size=S/C policy=P ...".
func (s *side) parseStats(r string) {
	var raw [3]int64
	for _, f := range strings.Fields(r) {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			continue
		}
		switch k {
		case "hits", "misses", "evictions":
			i := map[string]int{"hits": 0, "misses": 1, "evictions": 2}[k]
			raw[i], _ = strconv.ParseInt(v, 10, 64)
		case "size":
			a, b, _ := strings.Cut(v, "/")
			s.snap.Size, _ = strconv.Atoi(a)
			s.snap.Capacity, _ = strconv.Atoi(b)
		case "policy":
			s.snap.Policy = v
		}
	}
	// Report counters relative to the last reset (daemons cannot zero them).
	s.snap.Hits = raw[0] - s.base[0]
	s.snap.Misses = raw[1] - s.base[1]
	s.snap.Evictions = raw[2] - s.base[2]
	s.snap.SavedMs = s.snap.Hits * 50
	s.raw = raw
}

// ---- the bridge -----------------------------------------------------------

// Bridge owns both daemon connections, the workload and the SSE listeners.
type Bridge struct {
	mu       sync.Mutex
	opts     Options
	spawn    bool
	tmpdir   string
	gen      int // spawn generation, makes socket names unique
	lru, lfu *side

	running  bool
	pattern  string
	keys     int
	rate     float64
	capacity int // wanted capacity (spawn mode)
	wl       *workload.Workload
	sent     int64
	seq      int64
	lastStep time.Time

	subs map[chan string]struct{} // SSE listeners
	kick chan struct{}            // wakes the workload driver
	done chan struct{}
	wg   sync.WaitGroup
}

// New connects to (or spawns) the daemons and starts the workload driver.
func New(o Options) (*Bridge, error) {
	if o.Seed == 0 {
		o.Seed = defaultSeed
	}
	if o.Capacity < 1 {
		o.Capacity = 16
	}
	b := &Bridge{
		opts: o, spawn: o.LRUSocket == "" && o.LFUSocket == "",
		pattern: o.Pattern, keys: o.Keys, rate: o.Rate, capacity: o.Capacity,
		running: true,
		subs:    map[chan string]struct{}{},
		kick:    make(chan struct{}, 1),
		done:    make(chan struct{}),
	}
	if _, ok := workload.FromName(b.pattern); !ok || b.keys < 1 || b.rate <= 0 {
		return nil, fmt.Errorf("bad pattern, keys or rate")
	}
	b.newWorkload()
	if b.spawn {
		dir, err := os.MkdirTemp("/tmp", "weblab-")
		if err != nil {
			return nil, err
		}
		b.tmpdir = dir
	}
	if err := b.connect(); err != nil {
		b.Close()
		return nil, err
	}
	b.wg.Add(2)
	go b.drive()
	go b.tick()
	return b, nil
}

func (b *Bridge) newWorkload() {
	p, _ := workload.FromName(b.pattern)
	b.wl = workload.New(p, b.keys, b.opts.Seed, shiftEvery)
}

// connect (re)creates both sides. Caller holds mu, or New is still running.
func (b *Bridge) connect() error {
	b.gen++
	lp, fp := b.opts.LRUSocket, b.opts.LFUSocket
	var lsrv, fsrv *server.Server
	if b.spawn {
		var err error
		lp = filepath.Join(b.tmpdir, fmt.Sprintf("lru%d.sock", b.gen))
		fp = filepath.Join(b.tmpdir, fmt.Sprintf("lfu%d.sock", b.gen))
		if lsrv, err = startDaemon(lp, "lru", b.capacity); err != nil {
			return err
		}
		if fsrv, err = startDaemon(fp, "lfu", b.capacity); err != nil {
			lsrv.Stop()
			return err
		}
	}
	l, f := &side{name: "lru", path: lp, srv: lsrv}, &side{name: "lfu", path: fp, srv: fsrv}
	for _, s := range []*side{l, f} {
		s.snap.Dump = []Entry{}
		if _, err := s.call("STATS"); err != nil {
			l.stop()
			f.stop()
			return fmt.Errorf("cannot reach %s daemon at %s: %v", s.name, s.path, err)
		}
		go b.listen(s)
	}
	b.lru, b.lfu = l, f
	return nil
}

func startDaemon(path, policy string, capacity int) (*server.Server, error) {
	c, err := cache.New(capacity, policy)
	if err != nil {
		return nil, err
	}
	srv, err := server.Listen(path, c)
	if err != nil {
		return nil, err
	}
	go srv.Run()
	return srv, nil
}

// stop closes the side's connections and (spawn mode) its daemon.
// Caller holds mu (or the side is not yet shared).
func (s *side) stop() {
	s.dead = true
	s.dropCmd()
	if s.sub != nil {
		s.sub.Close()
	}
	if s.srv != nil {
		s.srv.Stop()
	}
}

// listen is the event reader for one side: SUBSCRIBE, then "EVT type key".
// It redials every second if the daemon goes away, until the side is dead.
func (b *Bridge) listen(s *side) {
	for {
		c, err := dial(s.path)
		if err == nil {
			r := bufio.NewReader(c)
			c.SetDeadline(time.Now().Add(ioTimeout))
			// @snippet subscribe
			fmt.Fprint(c, "SUBSCRIBE\n")
			if ack, err := r.ReadString('\n'); err == nil && strings.HasPrefix(ack, "OK") {
				b.mu.Lock()
				if s.dead {
					b.mu.Unlock()
					c.Close()
					return
				}
				s.sub = c
				b.mu.Unlock()
				c.SetDeadline(time.Time{})
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						break
					}
					b.onEvent(s, strings.TrimSpace(line))
				}
			}
			// @end
			c.Close()
		}
		b.mu.Lock()
		dead := s.dead
		b.mu.Unlock()
		if dead {
			return
		}
		select {
		case <-b.done:
			return
		case <-time.After(time.Second):
		}
	}
}

// onEvent records one "EVT type key" line and tells the SSE listeners.
func (b *Bridge) onEvent(s *side, line string) {
	f := strings.Fields(line)
	if len(f) != 3 || f[0] != "EVT" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if s.dead {
		return
	}
	b.seq++
	s.snap.Last = &LastEvent{Type: f[1], Key: f[2]}
	data, _ := json.Marshal(map[string]any{"seq": b.seq, "side": s.name, "type": f[1], "key": f[2]})
	b.broadcastLocked("event: evt\ndata: " + string(data) + "\n\n")
}

// broadcastLocked never blocks: a listener with a full queue misses the message.
func (b *Bridge) broadcastLocked(msg string) {
	for ch := range b.subs {
		select {
		case ch <- msg:
		default:
		}
	}
}

// ---- workload ---------------------------------------------------------------

func (b *Bridge) interval() time.Duration {
	return time.Duration(float64(time.Second) / b.rate)
}

// stepLocked sends the next workload GET to both sides.
func (b *Bridge) stepLocked() {
	line := fmt.Sprintf("GET key%d", b.wl.Next())
	b.lru.call(line)
	b.lfu.call(line)
	b.sent++
	b.lastStep = time.Now()
}

// drive sends one request per interval while running.
func (b *Bridge) drive() {
	defer b.wg.Done()
	for {
		b.mu.Lock()
		wait := 100 * time.Millisecond
		if b.running {
			wait = b.interval() - time.Since(b.lastStep)
			if wait <= 0 {
				b.stepLocked()
				wait = b.interval()
			}
		}
		b.mu.Unlock()
		select {
		case <-b.done:
			return
		case <-b.kick:
		case <-time.After(wait):
		}
	}
}

func (b *Bridge) wake() {
	select {
	case b.kick <- struct{}{}:
	default:
	}
}

// tick broadcasts the full state to SSE listeners every 500 ms.
func (b *Bridge) tick() {
	defer b.wg.Done()
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-b.done:
			return
		case <-t.C:
			b.mu.Lock()
			if len(b.subs) > 0 {
				b.broadcastLocked(stateMsg(b.stateLocked()))
			}
			b.mu.Unlock()
		}
	}
}

func stateMsg(st State) string {
	data, _ := json.Marshal(st)
	return "event: state\ndata: " + string(data) + "\n\n"
}

// ---- public operations ---------------------------------------------------------

// State refreshes STATS/DUMP from both daemons and returns the snapshot.
func (b *Bridge) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stateLocked()
}

func (b *Bridge) stateLocked() State {
	b.lru.refresh()
	b.lfu.refresh()
	st := State{
		Impl: "go", Running: b.running, Pattern: b.pattern, Keys: b.keys,
		Rate: b.rate, Capacity: b.capacity, Seq: b.seq, Sent: b.sent,
		LRU: b.lru.snap, LFU: b.lfu.snap,
	}
	if !b.spawn && b.lru.snap.Capacity > 0 {
		st.Capacity = b.lru.snap.Capacity // daemons decide
	}
	return st
}

// Step sends one workload request now.
func (b *Bridge) Step() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stepLocked()
	return b.stateLocked()
}

// Cmd sends a raw line to the chosen side(s) and returns the replies.
func (b *Bridge) Cmd(line, target string) map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]string{}
	for _, s := range []*side{b.lru, b.lfu} {
		if target == "both" || target == s.name {
			r, err := s.call(line)
			if err != nil {
				r = "ERR bridge: " + err.Error()
			}
			out[s.name] = r
		}
	}
	return out
}

// Reset clears both caches and the counters and restarts the workload.
func (b *Bridge) Reset() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.resetLocked()
	return b.stateLocked()
}

func (b *Bridge) resetLocked() {
	if b.spawn {
		old := []*side{b.lru, b.lfu}
		for _, s := range old {
			s.stop()
		}
		if err := b.connect(); err != nil {
			b.lru, b.lfu = old[0], old[1] // keep serving errors rather than nil sides
		}
	} else {
		// External daemons: delete every key, then remember the counters.
		for _, s := range []*side{b.lru, b.lfu} {
			if r, err := s.call("DUMP"); err == nil {
				for _, f := range strings.Fields(r) {
					if i := strings.LastIndexByte(f, ':'); i > 0 {
						s.call("DEL " + f[:i])
					}
				}
			}
			s.refresh()
			s.base = s.raw
			s.snap.Hits, s.snap.Misses, s.snap.Evictions, s.snap.SavedMs = 0, 0, 0, 0
		}
	}
	b.lru.snap.Last, b.lfu.snap.Last = nil, nil
	b.sent = 0
	b.newWorkload()
	b.lastStep = time.Now()
}

// Close stops the driver, the connections and spawned daemons.
func (b *Bridge) Close() {
	b.mu.Lock()
	select {
	case <-b.done:
	default:
		close(b.done)
	}
	for _, s := range []*side{b.lru, b.lfu} {
		if s != nil {
			s.stop()
		}
	}
	b.mu.Unlock()
	b.wg.Wait()
	if b.tmpdir != "" {
		time.Sleep(100 * time.Millisecond) // let daemons unlink their sockets
		os.RemoveAll(b.tmpdir)
	}
}

// ---- config ---------------------------------------------------------------------

// ConfigError carries the HTTP status for a rejected config.
type ConfigError struct {
	Status int
	Msg    string
}

func (e *ConfigError) Error() string { return e.Msg }

func bad(format string, a ...any) *ConfigError {
	return &ConfigError{400, fmt.Sprintf(format, a...)}
}

// Patch is a validated subset of the config; nil fields are unchanged.
type Patch struct {
	Running  *bool
	Pattern  *string
	Keys     *int
	Rate     *float64
	Capacity *int
}

// ParsePatch validates a /api/config body. Nothing is applied here.
func ParsePatch(body []byte) (*Patch, error) {
	var raw map[string]json.RawMessage
	if len(strings.TrimSpace(string(body))) == 0 {
		return &Patch{}, nil
	}
	if err := json.Unmarshal(body, &raw); err != nil || raw == nil {
		return nil, bad("body must be a JSON object")
	}
	p := &Patch{}
	for k, v := range raw {
		var err error
		switch k {
		case "running":
			var x bool
			if err = json.Unmarshal(v, &x); err != nil {
				return nil, bad("running must be true or false")
			}
			p.Running = &x
		case "pattern":
			var x string
			if err = json.Unmarshal(v, &x); err != nil {
				return nil, bad("pattern must be a string")
			}
			if _, ok := workload.FromName(x); !ok {
				return nil, bad("pattern must be one of uniform, zipf, scan, shift")
			}
			p.Pattern = &x
		case "keys":
			var x int
			if err = json.Unmarshal(v, &x); err != nil || x < 1 || x > 500 {
				return nil, bad("keys must be an integer from 1 to 500")
			}
			p.Keys = &x
		case "rate":
			var x float64
			if err = json.Unmarshal(v, &x); err != nil || !(x >= 0.5 && x <= 200) {
				return nil, bad("rate must be a number from 0.5 to 200")
			}
			p.Rate = &x
		case "capacity":
			var x int
			if err = json.Unmarshal(v, &x); err != nil || x < 1 || x > 200 {
				return nil, bad("capacity must be an integer from 1 to 200")
			}
			p.Capacity = &x
		default:
			return nil, bad("unknown field %q", k)
		}
	}
	return p, nil
}

// Configure applies a validated patch and returns the new state.
func (b *Bridge) Configure(p *Patch) (State, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p.Capacity != nil && *p.Capacity != b.capacity && !b.spawn {
		b.lru.refresh()
		if *p.Capacity != b.lru.snap.Capacity {
			return State{}, &ConfigError{409, "capacity is fixed by the daemons"}
		}
	}
	if p.Running != nil {
		b.running = *p.Running
	}
	if p.Rate != nil {
		b.rate = *p.Rate
	}
	if p.Pattern != nil || p.Keys != nil {
		if p.Pattern != nil {
			b.pattern = *p.Pattern
		}
		if p.Keys != nil {
			b.keys = *p.Keys
		}
		b.newWorkload()
	}
	if p.Capacity != nil && b.spawn && *p.Capacity != b.capacity {
		b.capacity = *p.Capacity
		b.resetLocked() // new caches with the new capacity
	}
	b.wake()
	return b.stateLocked(), nil
}
