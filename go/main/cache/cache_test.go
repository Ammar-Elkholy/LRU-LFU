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

// ---- the bonus algorithms, each alone ----

// Every policy must keep the same promises, whatever it evicts.
func TestAllPoliciesInvariants(t *testing.T) {
	for _, name := range Policies {
		t.Run(name, func(t *testing.T) {
			c := mustNew(t, 5, name)
			x := uint32(12345)
			for i := 0; i < 5000; i++ {
				x = x*1664525 + 1013904223 // tiny deterministic random numbers
				key := "k" + string(rune('a'+(x>>16)%12))
				switch (x >> 8) % 7 {
				case 0:
					c.Delete(key)
				case 1, 2:
					c.Set(key, key+"!")
				default:
					if v, ok := c.Get(key); ok && v != key+"!" {
						t.Fatalf("Get(%s) = %q", key, v)
					} else if !ok {
						c.Set(key, key+"!")
					}
				}
				d := c.Dump()
				if c.Size() > 5 || len(d) != c.Size() {
					t.Fatalf("step %d: size %d, dump %v", i, c.Size(), d)
				}
				seen := map[string]bool{}
				for _, e := range d {
					if seen[e.Key] {
						t.Fatalf("step %d: duplicate %s in %v", i, e.Key, d)
					}
					seen[e.Key] = true
					if _, ok := c.values[e.Key]; !ok {
						t.Fatalf("step %d: dump has %s but the cache does not", i, e.Key)
					}
				}
			}
		})
	}
}

// LRFU: A is used 3 times, B and C once. D arrives: B is the weakest (once, and oldest).
func TestLRFUMixesRecencyAndFrequency(t *testing.T) {
	c := mustNew(t, 3, "lrfu")
	c.Set("A", "1")
	c.Get("A")
	c.Get("A")
	c.Set("B", "1")
	c.Set("C", "1")
	c.Set("D", "1")
	if _, ok := c.Get("B"); ok {
		t.Error("B should be the victim")
	}
	for _, k := range []string{"A", "C", "D"} {
		if _, ok := c.values[k]; !ok {
			t.Errorf("%s should stay", k)
		}
	}
}

// 2Q: a key that came back from the ghost list lives in main and survives a scan.
func TestTwoQSurvivesScan(t *testing.T) {
	c := mustNew(t, 4, "2q")
	for _, k := range strings.Fields("h a b c d") { // d pushes h out of `in` into the ghost list
		c.Set(k, "v")
	}
	c.Set("h", "v")           // ghost hit: goes to main
	for i := 0; i < 20; i++ { // a long scan of keys that never come back
		c.Set("scan"+string(rune('a'+i)), "v")
	}
	if _, ok := c.Get("h"); !ok {
		t.Error("h was flushed by the scan")
	}
}

// ARC: a hit in the b1 ghost list makes room for recency (target grows).
func TestARCAdapts(t *testing.T) {
	c := mustNew(t, 2, "arc")
	c.Set("a", "v")
	c.Get("a")      // a: seen twice -> t2
	c.Set("b", "v") // t1
	c.Set("c", "v") // evicts b into ghost b1
	a := c.pol.(*arc)
	if _, ok := a.where["b"]; !ok || a.where["b"].list != a.b1 || a.target != 0 {
		t.Fatalf("b should be a ghost in b1, target 0 (target %d)", a.target)
	}
	var evicted []string
	c.SetListener(func(ev EventType, key string) {
		if ev == EvEvict {
			evicted = append(evicted, key)
		}
	})
	c.Set("b", "v") // ghost hit
	if a.target != 1 {
		t.Errorf("target = %d, want 1", a.target)
	}
	if len(evicted) != 1 || evicted[0] != "a" {
		t.Errorf("evicted %v, want [a]", evicted)
	}
	if d := c.Dump(); len(d) != 2 || d[0].Key != "c" && d[1].Key != "c" {
		t.Errorf("dump %v", d)
	}
}
