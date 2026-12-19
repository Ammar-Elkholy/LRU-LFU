// Package cache holds ALL the cache algorithms of the daemon in this ONE file.
//
// Read it top to bottom. Every algorithm is a small, separate section that
// implements the same 4-method interface (`policy`), so you can read, explain
// and test each one alone:
//
//	section 1  the shared pieces: Cache (API + events) and the policy interface
//	section 2  LRU   Least Recently Used          (the classic)
//	section 3  LFU   Least Frequently Used        (the classic)
//	section 4  LRFU  Recency + Frequency combined (bonus)
//	section 5  2Q    two queues, scan resistant   (bonus)
//	section 6  ARC   Adaptive Replacement Cache   (bonus)
//
// The Cache only stores values and counts hits/misses. WHO gets evicted is the
// policy's job, and it is the only thing that differs between the algorithms.
//
// A Cache is NOT safe for concurrent use: the server must serialize calls.
package cache

import (
	"container/list"
	"fmt"
	"math"
	"sort"
	"strings"
)

// ======================================================================
// 1. SHARED PIECES
// ======================================================================

// Policies are the names New accepts, in the order the GUI shows them.
var Policies = []string{"lru", "lfu", "lrfu", "2q", "arc"}

// EventType says what just happened inside the cache.
type EventType string

const (
	EvHit    EventType = "hit"
	EvMiss   EventType = "miss"
	EvInsert EventType = "insert"
	EvUpdate EventType = "update"
	EvEvict  EventType = "evict"
	EvDelete EventType = "delete"
)

// Stats counts what happened. Only Get counts hits and misses.
type Stats struct {
	Hits, Misses, Evictions uint64
}

// Entry is one line of Dump. Freq is a small badge that depends on the policy:
//
//	lru   0 (nothing to show)           lfu   how many times the key was used
//	lrfu  its CRF score x 100           2q    1 = probation queue, 2 = main queue
//	arc   1 = T1 (seen once), 2 = T2 (seen again)
type Entry struct {
	Key  string
	Freq uint
}

// policy is the one thing that differs between the algorithms. The Cache
// calls it; the policy only tracks KEYS (the Cache keeps the values).
type policy interface {
	// hit: a key that is in the cache was just used.
	hit(key string)
	// admit: a NEW key is being added. If the cache was full, the policy
	// removes one key from its own books and returns it as the victim.
	admit(key string) (victim string, evicted bool)
	// forget: the key was deleted by the user.
	forget(key string)
	// dump lists the keys in the cache, next victim first.
	dump() []Entry
}

// Cache holds at most capacity entries.
type Cache struct {
	name     string
	capacity int
	values   map[string]string
	pol      policy
	stats    Stats
	listener func(ev EventType, key string)
}

// New makes a cache. policy is one of Policies.
func New(capacity int, name string) (*Cache, error) {
	if capacity < 1 {
		return nil, fmt.Errorf("capacity must be at least 1")
	}
	var p policy
	switch name {
	case "lru":
		p = newLRU(capacity)
	case "lfu":
		p = newLFU(capacity)
	case "lrfu":
		p = newLRFU(capacity)
	case "2q":
		p = newTwoQ(capacity)
	case "arc":
		p = newARC(capacity)
	default:
		return nil, fmt.Errorf("unknown policy %q (use %s)", name, strings.Join(Policies, ", "))
	}
	return &Cache{name: name, capacity: capacity, values: make(map[string]string), pol: p}, nil
}

// SetListener registers a function that is told about every event.
func (c *Cache) SetListener(fn func(ev EventType, key string)) { c.listener = fn }

func (c *Cache) emit(ev EventType, key string) {
	if c.listener != nil {
		c.listener(ev, key)
	}
}

// Get reads a key. A hit counts as a use.
func (c *Cache) Get(key string) (string, bool) {
	value, found := c.values[key]
	if !found {
		c.stats.Misses++
		c.emit(EvMiss, key)
		return "", false
	}
	c.stats.Hits++
	c.pol.hit(key)
	c.emit(EvHit, key)
	return value, true
}

// Set stores a key. An existing key gets a new value and counts as a use
// (it never evicts). A new key on a full cache evicts the policy's victim.
func (c *Cache) Set(key, value string) {
	if _, found := c.values[key]; found {
		c.values[key] = value
		c.pol.hit(key)
		c.emit(EvUpdate, key)
		return
	}
	if victim, evicted := c.pol.admit(key); evicted {
		c.emit(EvEvict, victim) // announce while the victim is still in the cache
		delete(c.values, victim)
		c.stats.Evictions++
	}
	c.values[key] = value
	c.emit(EvInsert, key)
}

// Delete removes a key. It reports whether the key was there.
func (c *Cache) Delete(key string) bool {
	if _, found := c.values[key]; !found {
		return false
	}
	c.pol.forget(key)
	delete(c.values, key)
	c.emit(EvDelete, key)
	return true
}

func (c *Cache) Stats() Stats       { return c.stats }
func (c *Cache) Size() int          { return len(c.values) }
func (c *Cache) Capacity() int      { return c.capacity }
func (c *Cache) PolicyName() string { return c.name }
func (c *Cache) Dump() []Entry      { return c.pol.dump() }

// ======================================================================
// 2. LRU - Least Recently Used
//
// Evict the key nobody touched for the longest time.
// One list, ordered by last use: front = used just now, back = victim.
// ======================================================================

type lru struct {
	capacity int
	order    *list.List               // front = newest, back = oldest
	at       map[string]*list.Element // key -> its place in the list
}

func newLRU(capacity int) *lru {
	return &lru{capacity: capacity, order: list.New(), at: make(map[string]*list.Element)}
}

func (p *lru) hit(key string) {
	p.order.MoveToFront(p.at[key]) // used now: newest
}

func (p *lru) admit(key string) (victim string, evicted bool) {
	if len(p.at) >= p.capacity {
		victim, evicted = p.order.Back().Value.(string), true
		p.forget(victim)
	}
	p.at[key] = p.order.PushFront(key)
	return
}

func (p *lru) forget(key string) {
	p.order.Remove(p.at[key])
	delete(p.at, key)
}

func (p *lru) dump() []Entry {
	out := make([]Entry, 0, len(p.at))
	for e := p.order.Back(); e != nil; e = e.Prev() { // oldest first
		out = append(out, Entry{Key: e.Value.(string)})
	}
	return out
}

// ======================================================================
// 3. LFU - Least Frequently Used
//
// Evict the key used the fewest times (tie: the one that waited longest).
// Keys sit in one list per use count; the victim is the oldest key of the
// lowest count.
//
//	byCount[1] = [D C]   byCount[2] = [A]   byCount[5] = [B]   (front = newest)
// ======================================================================

type lfuItem struct {
	key   string
	count uint // how many times the key was used
}

type lfu struct {
	capacity int
	byCount  map[uint]*list.List      // use count -> keys with that count
	at       map[string]*list.Element // key -> its place (Value is *lfuItem)
	lowest   uint                     // smallest use count that has keys
}

func newLFU(capacity int) *lfu {
	return &lfu{capacity: capacity, byCount: make(map[uint]*list.List), at: make(map[string]*list.Element)}
}

// place puts the item at the newest end of the list for its count.
func (p *lfu) place(item *lfuItem) {
	if p.byCount[item.count] == nil {
		p.byCount[item.count] = list.New()
	}
	p.at[item.key] = p.byCount[item.count].PushFront(item)
}

// unplace takes the key out of its list and drops the list if it is now empty.
func (p *lfu) unplace(key string) *lfuItem {
	item := p.at[key].Value.(*lfuItem)
	l := p.byCount[item.count]
	l.Remove(p.at[key])
	if l.Len() == 0 {
		delete(p.byCount, item.count)
	}
	delete(p.at, key)
	return item
}

// findLowest recomputes `lowest` (needed after a delete or an eviction).
func (p *lfu) findLowest() {
	p.lowest = 0
	for count := range p.byCount {
		if p.lowest == 0 || count < p.lowest {
			p.lowest = count
		}
	}
}

func (p *lfu) hit(key string) {
	item := p.unplace(key)
	item.count++ // used once more: move up one list
	p.place(item)
	p.findLowest()
}

func (p *lfu) admit(key string) (victim string, evicted bool) {
	if len(p.at) >= p.capacity {
		victim, evicted = p.byCount[p.lowest].Back().Value.(*lfuItem).key, true
		p.unplace(victim)
	}
	p.place(&lfuItem{key: key, count: 1}) // a new key has been used once
	p.lowest = 1
	return
}

func (p *lfu) forget(key string) {
	p.unplace(key)
	p.findLowest()
}

func (p *lfu) dump() []Entry {
	counts := make([]int, 0, len(p.byCount))
	for count := range p.byCount {
		counts = append(counts, int(count))
	}
	sort.Ints(counts)
	out := make([]Entry, 0, len(p.at))
	for _, count := range counts {
		for e := p.byCount[uint(count)].Back(); e != nil; e = e.Prev() { // oldest first
			out = append(out, Entry{Key: e.Value.(*lfuItem).key, Freq: uint(count)})
		}
	}
	return out
}

// ======================================================================
// 4. LRFU - Least Recently AND Frequently Used   (bonus)
//
// One number per key mixes both ideas: the CRF score (Combined Recency and
// Frequency). Every use adds 1, but older uses fade away over time:
//
//	score_now = 1 + score_before * 0.5 ^ (lambda * time_since_last_use)
//
// Evict the key with the LOWEST score right now.
//
//	lambda -> 0 : nothing fades, so it counts uses            = LFU
//	lambda -> 1 : only the latest use matters                 = LRU
//
// "Time" is a counter that goes up by one on every use or insert.
// Finding the victim scans all keys (O(n)): slower, but easy to read.
// ======================================================================

const lrfuLambda = 0.1 // in between: recent uses count more, old ones fade slowly

type lrfuItem struct {
	key   string
	score float64 // CRF as it was at time `last`
	last  uint64  // time of the last use
}

type lrfu struct {
	capacity int
	clock    uint64
	items    map[string]*lrfuItem
}

func newLRFU(capacity int) *lrfu {
	return &lrfu{capacity: capacity, items: make(map[string]*lrfuItem)}
}

// scoreNow is the item's CRF right now: its old score, faded by the time passed.
func (p *lrfu) scoreNow(it *lrfuItem) float64 {
	return it.score * math.Pow(0.5, lrfuLambda*float64(p.clock-it.last))
}

func (p *lrfu) hit(key string) {
	p.clock++
	it := p.items[key]
	it.score = 1 + p.scoreNow(it) // fade the old uses, add this one
	it.last = p.clock
}

// ranked returns all items, lowest score first (tie: used longest ago first).
func (p *lrfu) ranked() []*lrfuItem {
	all := make([]*lrfuItem, 0, len(p.items))
	for _, it := range p.items {
		all = append(all, it)
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := p.scoreNow(all[i]), p.scoreNow(all[j])
		if a != b {
			return a < b
		}
		return all[i].last < all[j].last
	})
	return all
}

func (p *lrfu) admit(key string) (victim string, evicted bool) {
	p.clock++
	if len(p.items) >= p.capacity {
		victim, evicted = p.ranked()[0].key, true
		delete(p.items, victim)
	}
	p.items[key] = &lrfuItem{key: key, score: 1, last: p.clock}
	return
}

func (p *lrfu) forget(key string) { delete(p.items, key) }

func (p *lrfu) dump() []Entry {
	out := make([]Entry, 0, len(p.items))
	for _, it := range p.ranked() {
		out = append(out, Entry{Key: it.key, Freq: uint(math.Round(p.scoreNow(it) * 100))})
	}
	return out
}

// ======================================================================
// 5. 2Q - Two Queues   (bonus)
//
// A key must prove itself before it gets a safe place, so one big scan of
// never-repeated keys cannot flush the useful ones (LRU's weakness).
//
//	in    FIFO probation queue: every new key starts here        (1/4 of the space)
//	main  LRU list: keys that came back after leaving `in`
//	ghost remembers the KEYS (no values) that left `in` recently
//
// A new key that is in `ghost` was evicted too early, so it goes straight to
// `main`. Eviction takes the oldest of `in` when `in` is over its share,
// otherwise the least recently used of `main`.
// ======================================================================

type twoQSlot struct {
	el    *list.Element
	queue *list.List // the queue the key is in
}

type twoQ struct {
	capacity, inShare, ghostMax int
	in, main, ghost             *list.List // front = newest
	at                          map[string]*twoQSlot
	ghostAt                     map[string]*list.Element
}

func newTwoQ(capacity int) *twoQ {
	return &twoQ{
		capacity: capacity,
		inShare:  max(1, capacity/4),
		ghostMax: max(1, capacity/2),
		in:       list.New(), main: list.New(), ghost: list.New(),
		at: make(map[string]*twoQSlot), ghostAt: make(map[string]*list.Element),
	}
}

func (p *twoQ) hit(key string) {
	if s := p.at[key]; s.queue == p.main {
		p.main.MoveToFront(s.el) // main is LRU; `in` is FIFO, so a hit there changes nothing
	}
}

// victimQueue is where the next eviction would come from.
func (p *twoQ) victimQueue() *list.List {
	if p.in.Len() > p.inShare || p.main.Len() == 0 {
		return p.in
	}
	return p.main
}

func (p *twoQ) admit(key string) (victim string, evicted bool) {
	_, wasGhost := p.ghostAt[key]
	if wasGhost {
		p.ghost.Remove(p.ghostAt[key])
		delete(p.ghostAt, key)
	}
	if len(p.at) >= p.capacity {
		q := p.victimQueue()
		victim, evicted = q.Back().Value.(string), true
		p.forget(victim)
		if q == p.in { // remember it, in case it comes back soon
			p.ghostAt[victim] = p.ghost.PushFront(victim)
			if p.ghost.Len() > p.ghostMax {
				p.dropGhost(p.ghost.Back())
			}
		}
	}
	q := p.in
	if wasGhost {
		q = p.main // it came back: it deserves the main queue
	}
	p.at[key] = &twoQSlot{el: q.PushFront(key), queue: q}
	return
}

func (p *twoQ) dropGhost(el *list.Element) {
	delete(p.ghostAt, p.ghost.Remove(el).(string))
}

func (p *twoQ) forget(key string) {
	s := p.at[key]
	s.queue.Remove(s.el)
	delete(p.at, key)
}

func (p *twoQ) dump() []Entry {
	first := p.victimQueue() // the queue the next victim comes from is listed first
	second := p.main
	if first == p.main {
		second = p.in
	}
	var out []Entry
	for _, q := range []*list.List{first, second} {
		badge := uint(1)
		if q == p.main {
			badge = 2
		}
		for e := q.Back(); e != nil; e = e.Prev() { // oldest first
			out = append(out, Entry{Key: e.Value.(string), Freq: badge})
		}
	}
	return out
}

// ======================================================================
// 6. ARC - Adaptive Replacement Cache   (bonus)
//
// Two LRU lists share the cache, and the split between them ADAPTS:
//
//	t1  keys seen ONCE recently          (recency)
//	t2  keys seen at least TWICE         (frequency)
//	b1  ghosts: keys recently evicted from t1 (keys only, no values)
//	b2  ghosts: keys recently evicted from t2
//
// `target` is how many places t1 should get. A ghost hit is a hint that we
// evicted the wrong side: a hit in b1 means "recency deserves more room"
// (target grows), a hit in b2 means "frequency deserves more room" (target
// shrinks). So ARC tunes itself between LRU-like and LFU-like behaviour.
// ======================================================================

type arcSlot struct {
	el   *list.Element
	list *list.List // t1, t2, b1 or b2
}

type arc struct {
	capacity, target int
	t1, t2, b1, b2   *list.List          // front = newest
	where            map[string]*arcSlot // every key we know, ghosts included
}

func newARC(capacity int) *arc {
	return &arc{
		capacity: capacity,
		t1:       list.New(), t2: list.New(), b1: list.New(), b2: list.New(),
		where: make(map[string]*arcSlot),
	}
}

// moveToFront puts key at the newest end of list `to` (adding it if unknown).
func (p *arc) moveToFront(key string, to *list.List) {
	p.remove(key)
	p.where[key] = &arcSlot{el: to.PushFront(key), list: to}
}

func (p *arc) remove(key string) {
	if s := p.where[key]; s != nil {
		s.list.Remove(s.el)
		delete(p.where, key)
	}
}

// dropOldest forgets the oldest key of a list and returns it.
func (p *arc) dropOldest(l *list.List) string {
	key := l.Back().Value.(string)
	p.remove(key)
	return key
}

func (p *arc) resident() int { return p.t1.Len() + p.t2.Len() }

// takeFromT1 says which list gives up a key: t1 if it is over its target.
func (p *arc) takeFromT1(newKeyWasInB2 bool) bool {
	t1 := p.t1.Len()
	if p.t2.Len() == 0 {
		return true
	}
	return t1 >= 1 && (t1 > p.target || (newKeyWasInB2 && t1 == p.target))
}

// makeRoom evicts one resident key and keeps its name as a ghost.
func (p *arc) makeRoom(newKeyWasInB2 bool) (victim string, evicted bool) {
	if p.resident() < p.capacity {
		return "", false
	}
	if p.takeFromT1(newKeyWasInB2) {
		victim = p.dropOldest(p.t1)
		p.moveToFront(victim, p.b1)
	} else {
		victim = p.dropOldest(p.t2)
		p.moveToFront(victim, p.b2)
	}
	return victim, true
}

func (p *arc) hit(key string) { p.moveToFront(key, p.t2) } // seen again: frequent

func (p *arc) admit(key string) (victim string, evicted bool) {
	switch s := p.where[key]; {
	case s != nil && s.list == p.b1: // ghost hit: we evicted it too soon from t1
		p.target = min(p.capacity, p.target+max(p.b2.Len()/p.b1.Len(), 1))
		victim, evicted = p.makeRoom(false)
		p.moveToFront(key, p.t2)
	case s != nil && s.list == p.b2: // ghost hit: we evicted it too soon from t2
		p.target = max(0, p.target-max(p.b1.Len()/p.b2.Len(), 1))
		victim, evicted = p.makeRoom(true)
		p.moveToFront(key, p.t2)
	default: // never seen (or forgotten)
		total := p.t1.Len() + p.t2.Len() + p.b1.Len() + p.b2.Len()
		if p.t1.Len()+p.b1.Len() == p.capacity {
			if p.t1.Len() < p.capacity {
				p.dropOldest(p.b1)
				victim, evicted = p.makeRoom(false)
			} else { // t1 fills the whole cache and has no ghosts: plain eviction
				victim, evicted = p.dropOldest(p.t1), true
			}
		} else if total >= p.capacity {
			if total == 2*p.capacity {
				p.dropOldest(p.b2)
			}
			victim, evicted = p.makeRoom(false)
		}
		p.moveToFront(key, p.t1)
	}
	return
}

func (p *arc) forget(key string) { p.remove(key) }

func (p *arc) dump() []Entry {
	first, second := p.t2, p.t1
	if p.takeFromT1(false) {
		first, second = p.t1, p.t2
	}
	var out []Entry
	for _, l := range []*list.List{first, second} {
		badge := uint(1)
		if l == p.t2 {
			badge = 2
		}
		for e := l.Back(); e != nil; e = e.Prev() { // oldest first
			out = append(out, Entry{Key: e.Value.(string), Freq: badge})
		}
	}
	return out
}
