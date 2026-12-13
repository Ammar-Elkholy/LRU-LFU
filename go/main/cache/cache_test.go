package cache

import (
	"reflect"
	"strings"
	"testing"
)

func mustNew(t *testing.T, capacity int, policy string) *Cache {
	t.Helper()
	c, err := New(capacity, policy)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNewRejectsBadArgs(t *testing.T) {
	if _, err := New(0, "lru"); err == nil {
		t.Error("capacity 0 accepted")
	}
	if _, err := New(4, "nope"); err == nil {
		t.Error("unknown policy accepted")
	}
}

// 'A A B C D A' at capacity 3: LRU gets 1 hit, LFU gets 2.
func TestPoliciesDiffer(t *testing.T) {
	for policy, wantHits := range map[string]uint64{"lru": 1, "lfu": 2} {
		c := mustNew(t, 3, policy)
		for _, k := range strings.Fields("A A B C D A") {
			if _, ok := c.Get(k); !ok {
				c.Set(k, "v")
			}
		}
		if s := c.Stats(); s.Hits != wantHits || s.Misses != 6-wantHits {
			t.Errorf("%s: %+v", policy, s)
		}
	}
}

func TestUpdateNeverEvicts(t *testing.T) {
	c := mustNew(t, 2, "lru")
	c.Set("a", "1")
	c.Set("b", "2")
	c.Set("a", "one") // a is now the newest
	if v, _ := c.Get("a"); v != "one" || c.Stats().Evictions != 0 {
		t.Fatal("update changed the wrong thing")
	}
	c.Set("c", "3") // evicts b, not a
	if _, ok := c.Get("b"); ok {
		t.Error("b should be gone")
	}
	if _, ok := c.Get("a"); !ok {
		t.Error("a should be kept")
	}
}

func TestCapacityOneLFU(t *testing.T) {
	c := mustNew(t, 1, "lfu")
	c.Set("x", "1")
	c.Set("y", "2")
	if _, ok := c.Get("x"); ok {
		t.Error("x should be evicted")
	}
	if _, ok := c.Get("y"); !ok || c.Stats().Evictions != 1 {
		t.Error("y should be the only entry")
	}
}

func TestDeleteTwice(t *testing.T) {
	c := mustNew(t, 3, "lru")
	c.Set("a", "1")
	if !c.Delete("a") || c.Delete("a") {
		t.Error("delete should be true then false")
	}
	if c.Size() != 0 {
		t.Error("size should be 0")
	}
}

func TestEventOrder(t *testing.T) {
	c := mustNew(t, 2, "lru")
	var log []string
	c.SetListener(func(ev EventType, key string) { log = append(log, string(ev)+":"+key) })
	c.Get("a")
	c.Set("a", "1")
	c.Set("b", "2")
	c.Get("a")
	c.Set("c", "3") // full: evict b, then insert c
	c.Set("a", "new")
	c.Delete("a")
	want := "miss:a insert:a insert:b hit:a evict:b insert:c update:a delete:a"
	if got := strings.Join(log, " "); got != want {
		t.Errorf("events\n got %s\nwant %s", got, want)
	}
}

// The evict event is sent while the victim is still in the cache.
func TestEvictBeforeRemoval(t *testing.T) {
	c := mustNew(t, 1, "lru")
	c.Set("a", "1")
	c.SetListener(func(ev EventType, key string) {
		if ev == EvEvict && c.Size() != 1 {
			t.Error("victim already removed")
		}
	})
	c.Set("b", "2")
}

func TestDumpVictimFirst(t *testing.T) {
	c := mustNew(t, 3, "lfu")
	c.Set("a", "1")
	c.Set("b", "2")
	c.Set("c", "3")
	c.Get("a")
	c.Get("a")
	c.Get("b")
	want := []Entry{{"c", 1}, {"b", 2}, {"a", 3}}
	if got := c.Dump(); !reflect.DeepEqual(got, want) {
		t.Errorf("lfu dump %v", got)
	}

	l := mustNew(t, 3, "lru")
	l.Set("a", "1")
	l.Set("b", "2")
	l.Set("c", "3")
	l.Get("a")
	want = []Entry{{"b", 0}, {"c", 0}, {"a", 0}}
	if got := l.Dump(); !reflect.DeepEqual(got, want) {
		t.Errorf("lru dump %v", got)
	}
	if l.PolicyName() != "lru" || l.Capacity() != 3 {
		t.Error("name or capacity wrong")
	}
}

func TestFetch(t *testing.T) {
	if Fetch("k") != "value-of-k" || BackendLatencyMS != 50 {
		t.Error("backend")
	}
}
