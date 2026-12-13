// lru_lfu.go - LRU and LFU caching in ONE file, to read and discuss top to bottom.
// This is the Go twin of lru_lfu.c: same design, same demo, same output.
//
//	go run study/lru_lfu.go
//
// A cache is a small, fast store in front of a slow source. It holds only
// `capacity` items. When it is FULL and a new item arrives, one old item must
// be EVICTED (thrown out). The eviction policy decides which one:
//
//	LRU  Least Recently Used     the item nobody touched for the longest time
//	LFU  Least Frequently Used   the item used the fewest times
//	                             (tie: the one that has waited longest)
//
// THE ONE IDEA THIS FILE IS BUILT ON
// Keep every item in "buckets". A bucket holds the items that have been used
// the same number of times, ordered newest -> oldest:
//
//	lowest -> [used 1x: D C] <-> [used 2x: A] <-> [used 5x: B] ...
//
// The victim is ALWAYS the oldest item of the lowest bucket. Both policies
// differ in one line only: what happens to an item when it is used.
//
//	LRU: it goes to the front (newest) of the SAME bucket.   (one bucket total)
//	LFU: it moves to the NEXT bucket (used n -> n+1 times).
//
// Every step only moves a few pointers, so each operation is O(1).
//
// Parts of this file:  1. data structures   2. buckets   3. hash table lookup
//
//  4. the cache API     5. demo + self-test (main)
package main

import "fmt"

// ---------------------------------------------------------------- 1. data

type Policy int

const (
	LRU Policy = iota
	LFU
)

type Entry struct {
	key, value   string
	chain        *Entry  // next entry in the same hash slot
	bucket       *Bucket // the bucket this entry is in
	newer, older *Entry  // neighbours inside that bucket
}

type Bucket struct {
	freq           uint // how many times its entries were used
	newest, oldest *Entry
	lower, higher  *Bucket // neighbouring buckets, sorted by freq
}

type Cache struct {
	policy                  Policy
	capacity, size          int
	slots                   []*Entry // hash table: array of chains
	nslots                  int      // fixed: 2 x capacity, so chains stay short
	lowest                  *Bucket  // bucket with the smallest freq
	hits, misses, evictions uint64
}

// ---------------------------------------------------------------- 2. buckets

// bucketPush puts e at the front (newest end) of bucket b.
func bucketPush(b *Bucket, e *Entry) {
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

// entryUnlink takes e out of its bucket.
func entryUnlink(e *Entry) {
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

// bucketDropIfEmpty removes a bucket that has become empty (no entries left).
func bucketDropIfEmpty(c *Cache, b *Bucket) {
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

// bucketAfter returns the bucket for `freq` that sits right after `after`
// (nil = at the bottom). It is created if it does not exist yet.
func bucketAfter(c *Cache, after *Bucket, freq uint) *Bucket {
	next := c.lowest
	if after != nil {
		next = after.higher
	}
	if next != nil && next.freq == freq {
		return next
	}

	b := &Bucket{freq: freq, lower: after, higher: next}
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

// touch: an entry was just used. THIS is where LRU and LFU differ.
func touch(c *Cache, e *Entry) {
	old := e.bucket
	dest := old // LRU: stay in the same bucket ...
	if c.policy == LFU {
		dest = bucketAfter(c, old, old.freq+1) // LFU: move up one bucket
	}
	entryUnlink(e)
	bucketPush(dest, e) // ... at the newest end
	if dest != old {
		bucketDropIfEmpty(c, old)
	}
}

// ---------------------------------------------------------------- 3. hash table

func slotOf(c *Cache, key string) int { // djb2 string hash
	h := uint64(5381)
	for i := 0; i < len(key); i++ {
		h = h*33 + uint64(key[i])
	}
	return int(h % uint64(c.nslots))
}

func find(c *Cache, key string) *Entry {
	for e := c.slots[slotOf(c, key)]; e != nil; e = e.chain {
		if e.key == key {
			return e
		}
	}
	return nil
}

// destroyEntry removes e from the hash table and its bucket.
func destroyEntry(c *Cache, e *Entry) {
	link := &c.slots[slotOf(c, e.key)]
	for *link != e {
		link = &(*link).chain
	}
	*link = e.chain

	b := e.bucket
	entryUnlink(e)
	bucketDropIfEmpty(c, b)
	c.size--
}

// ---------------------------------------------------------------- 4. the cache API

// cacheCreate returns nil if capacity is 0.
func cacheCreate(capacity int, policy Policy) *Cache {
	if capacity == 0 {
		return nil
	}
	return &Cache{
		policy:   policy,
		capacity: capacity,
		nslots:   capacity * 2,
		slots:    make([]*Entry, capacity*2),
	}
}

// cacheVictim: the key that would be evicted next, or "" if the cache is empty.
func cacheVictim(c *Cache) string {
	if c.lowest == nil {
		return ""
	}
	return c.lowest.oldest.key
}

// cacheGet reads a key. Returns its value, or ok=false on a miss.
// A hit counts as a use.
func cacheGet(c *Cache, key string) (string, bool) {
	e := find(c, key)
	if e == nil {
		c.misses++
		return "", false
	}
	c.hits++
	touch(c, e)
	return e.value, true
}

// cacheSet stores a key. A new key on a full cache evicts the victim first.
// An existing key gets its value replaced and counts as a use.
func cacheSet(c *Cache, key, value string) {
	e := find(c, key)
	if e != nil { // update
		e.value = value
		touch(c, e)
		return
	}

	if c.size == c.capacity { // full: evict the victim
		destroyEntry(c, c.lowest.oldest)
		c.evictions++
	}

	first := bucketAfter(c, nil, 1) // a new key has been used once
	e = &Entry{key: key, value: value}
	bucketPush(first, e)
	i := slotOf(c, key)
	e.chain = c.slots[i]
	c.slots[i] = e
	c.size++
}

// cacheDelete removes a key. Returns true if it was there.
func cacheDelete(c *Cache, key string) bool {
	e := find(c, key)
	if e == nil {
		return false
	}
	destroyEntry(c, e)
	return true
}

// cachePrint prints "[A x2] [B x1] ..." with the next victim first.
func cachePrint(c *Cache) {
	for b := c.lowest; b != nil; b = b.higher {
		for e := b.oldest; e != nil; e = e.newer {
			if c.policy == LFU {
				fmt.Printf(" [%s x%d]", e.key, b.freq)
			} else {
				fmt.Printf(" [%s]", e.key)
			}
		}
	}
	fmt.Println()
}

// ---------------------------------------------------------------- 5. demo + self-test

// request is one request, the way a real program uses a cache: ask the cache,
// and on a miss fetch from the slow source and store the result.
func request(c *Cache, key string) {
	fmt.Printf("  GET %-2s ", key)
	if _, ok := cacheGet(c, key); ok {
		fmt.Printf("HIT   ")
	} else {
		if c.size == c.capacity {
			fmt.Printf("MISS  evict %-2s ", cacheVictim(c))
		} else {
			fmt.Printf("MISS  ")
		}
		cacheSet(c, key, "value-from-slow-source")
	}
	cachePrint(c)
}

// check stops the program if a self-test condition is false.
func check(ok bool) {
	if !ok {
		panic("self-test failed")
	}
}

func main() {
	// The same requests on both policies. Capacity 3.
	// A is used twice, then B and C once, then a NEW key D forces an eviction.
	requests := []string{"A", "A", "B", "C", "D", "A"}
	names := []string{"LRU", "LFU"}
	policies := []Policy{LRU, LFU}
	var caches [2]*Cache

	for p := 0; p < 2; p++ {
		fmt.Printf("%s (capacity 3)   [next victim first]\n", names[p])
		caches[p] = cacheCreate(3, policies[p])
		for _, key := range requests {
			request(caches[p], key)
		}
		fmt.Printf("  hits %d, misses %d, evictions %d\n\n",
			caches[p].hits, caches[p].misses, caches[p].evictions)
	}
	fmt.Print("When D arrived, LRU threw out A (A was used longest ago),\n" +
		"but LFU threw out B (A had been used twice, B only once).\n" +
		"So the last request for A is a miss for LRU and a hit for LFU.\n\n")

	// Self-test: check the story above and the edge cases.
	check(caches[0].hits == 1 && caches[0].misses == 5) // LRU
	check(caches[1].hits == 2 && caches[1].misses == 4) // LFU

	c := cacheCreate(2, LRU) // update does not evict
	cacheSet(c, "a", "1")
	cacheSet(c, "b", "2")
	cacheSet(c, "a", "one") // a is now the newest
	v, _ := cacheGet(c, "a")
	check(v == "one" && c.evictions == 0)
	cacheSet(c, "c", "3") // evicts b, not a
	_, okB := cacheGet(c, "b")
	_, okA := cacheGet(c, "a")
	check(!okB && okA)
	check(cacheDelete(c, "a") && !cacheDelete(c, "a"))
	check(c.size == 1 && cacheVictim(c) == "c")

	c = cacheCreate(1, LFU) // capacity 1 always replaces
	cacheSet(c, "x", "1")
	cacheSet(c, "y", "2")
	_, okX := cacheGet(c, "x")
	_, okY := cacheGet(c, "y")
	check(!okX && okY && c.evictions == 1)

	check(cacheCreate(0, LRU) == nil) // capacity 0 is refused
	fmt.Println("self-test: OK")
}
