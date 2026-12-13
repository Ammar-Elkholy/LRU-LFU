// Package cache is the daemon's LRU/LFU cache. It uses the same bucket design
// as study/lru_lfu.c: entries sit in buckets by use count, and the victim is
// always the oldest entry of the lowest bucket. A Go map finds a key.
//
// A Cache is NOT safe for concurrent use: the server must serialize calls.
package cache

import "fmt"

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

// Entry is one line of Dump. Freq is 0 under LRU.
type Entry struct {
	Key  string
	Freq uint
}

// @snippet structs
type entry struct {
	key, value   string
	bucket       *bucket
	newer, older *entry // neighbours inside the bucket
}

type bucket struct {
	freq           uint
	newest, oldest *entry
	lower, higher  *bucket // neighbouring buckets, sorted by freq
}

// Cache holds at most capacity entries.
type Cache struct {
	lfu      bool
	capacity int
	items    map[string]*entry
	lowest   *bucket // bucket with the smallest freq
	stats    Stats
	listener func(ev EventType, key string)
}

// @end

// New makes a cache. policy is "lru" or "lfu".
func New(capacity int, policy string) (*Cache, error) {
	if capacity < 1 {
		return nil, fmt.Errorf("capacity must be at least 1")
	}
	if policy != "lru" && policy != "lfu" {
		return nil, fmt.Errorf("unknown policy %q (use lru or lfu)", policy)
	}
	return &Cache{lfu: policy == "lfu", capacity: capacity, items: make(map[string]*entry)}, nil
}

// SetListener registers a function that is told about every event.
func (c *Cache) SetListener(fn func(ev EventType, key string)) { c.listener = fn }

func (c *Cache) emit(ev EventType, key string) {
	if c.listener != nil {
		c.listener(ev, key)
	}
}

// ---------------------------------------------------------------- buckets

// push puts e at the front (newest end) of bucket b.
func push(b *bucket, e *entry) {
	e.bucket = b
	e.newer = nil
	e.older = b.newest
	if b.newest != nil {
		b.newest.newer = e
	} else {
		b.oldest = e
	}
	b.newest = e
}

// unlink takes e out of its bucket.
func unlink(e *entry) {
	b := e.bucket
	if e.newer != nil {
		e.newer.older = e.older
	} else {
		b.newest = e.older
	}
	if e.older != nil {
		e.older.newer = e.newer
	} else {
		b.oldest = e.newer
	}
}

// dropIfEmpty removes a bucket that has no entries left.
func (c *Cache) dropIfEmpty(b *bucket) {
	if b.newest != nil {
		return
	}
	if b.lower != nil {
		b.lower.higher = b.higher
	} else {
		c.lowest = b.higher
	}
	if b.higher != nil {
		b.higher.lower = b.lower
	}
}

// bucketAfter returns the bucket for freq that sits right after `after`
// (nil = at the bottom), creating it if needed.
func (c *Cache) bucketAfter(after *bucket, freq uint) *bucket {
	next := c.lowest
	if after != nil {
		next = after.higher
	}
	if next != nil && next.freq == freq {
		return next
	}
	b := &bucket{freq: freq, lower: after, higher: next}
	if next != nil {
		next.lower = b
	}
	if after != nil {
		after.higher = b
	} else {
		c.lowest = b
	}
	return b
}

// @snippet touch
// touch: an entry was just used. This is the one place LRU and LFU differ.
func (c *Cache) touch(e *entry) {
	old := e.bucket
	dest := old // LRU: stay in the same bucket ...
	if c.lfu {
		dest = c.bucketAfter(old, old.freq+1) // LFU: move up one bucket
	}
	unlink(e)
	push(dest, e) // ... at the newest end
	if dest != old {
		c.dropIfEmpty(old)
	}
}

// @end

// remove takes e out of the cache completely.
func (c *Cache) remove(e *entry) {
	b := e.bucket
	unlink(e)
	c.dropIfEmpty(b)
	delete(c.items, e.key)
}

// ---------------------------------------------------------------- API

// Get reads a key. A hit counts as a use.
func (c *Cache) Get(key string) (string, bool) {
	e := c.items[key]
	if e == nil {
		c.stats.Misses++
		c.emit(EvMiss, key)
		return "", false
	}
	c.stats.Hits++
	c.touch(e)
	c.emit(EvHit, key)
	return e.value, true
}

// Set stores a key. An existing key gets a new value and counts as a use
// (it never evicts). A new key on a full cache evicts the victim first.
// @snippet set
func (c *Cache) Set(key, value string) {
	if e := c.items[key]; e != nil {
		e.value = value
		c.touch(e)
		c.emit(EvUpdate, key)
		return
	}
	if len(c.items) >= c.capacity {
		victim := c.lowest.oldest
		c.emit(EvEvict, victim.key) // announce while the victim is still in the cache
		c.remove(victim)
		c.stats.Evictions++
	}
	e := &entry{key: key, value: value}
	push(c.bucketAfter(nil, 1), e) // a new key has been used once
	c.items[key] = e
	c.emit(EvInsert, key)
}

// @end

// Delete removes a key. It reports whether the key was there.
func (c *Cache) Delete(key string) bool {
	e := c.items[key]
	if e == nil {
		return false
	}
	c.remove(e)
	c.emit(EvDelete, key)
	return true
}

func (c *Cache) Stats() Stats  { return c.stats }
func (c *Cache) Size() int     { return len(c.items) }
func (c *Cache) Capacity() int { return c.capacity }

// PolicyName is "lru" or "lfu".
func (c *Cache) PolicyName() string {
	if c.lfu {
		return "lfu"
	}
	return "lru"
}

// Dump lists the entries with the next victim first.
func (c *Cache) Dump() []Entry {
	out := make([]Entry, 0, len(c.items))
	for b := c.lowest; b != nil; b = b.higher {
		for e := b.oldest; e != nil; e = e.newer {
			f := b.freq
			if !c.lfu {
				f = 0
			}
			out = append(out, Entry{Key: e.key, Freq: f})
		}
	}
	return out
}
