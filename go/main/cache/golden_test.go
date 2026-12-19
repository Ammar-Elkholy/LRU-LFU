package cache

import (
	"fmt"
	"testing"

	"lrulfu/workload"
)

// goldenRun is the traffic every policy sees in the golden tests: the same
// numbers are checked by tests/engine_policies.js against the in-browser demo,
// so the Go caches and their JavaScript ports must agree request by request.
func goldenRun(t *testing.T, policy, pattern string) (hits, misses int) {
	t.Helper()
	c, err := New(16, policy)
	if err != nil {
		t.Fatal(err)
	}
	pat, _ := workload.FromName(pattern)
	w := workload.New(pat, 60, 42, 300)
	for range 2000 {
		key := fmt.Sprintf("key%d", w.Next())
		if _, ok := c.Get(key); ok {
			hits++
		} else {
			misses++
			c.Set(key, "value-of-"+key)
		}
	}
	return
}

// golden[pattern][policy] = hits out of 2000 requests (keys 60, capacity 16, seed 42).
var golden = map[string]map[string]int{
	"zipf":    {"lru": 1239, "lfu": 1397, "lrfu": 1269, "2q": 1290, "arc": 1291},
	"scan":    {"lru": 0, "lfu": 0, "lrfu": 0, "2q": 0, "arc": 0},
	"shift":   {"lru": 1228, "lfu": 1123, "lrfu": 1246, "2q": 1249, "arc": 1246},
	"uniform": {"lru": 538, "lfu": 535, "lrfu": 541, "2q": 548, "arc": 537},
}

func TestGoldenHitCounts(t *testing.T) {
	for pattern, want := range golden {
		for _, policy := range Policies {
			if h, m := goldenRun(t, policy, pattern); h != want[policy] || h+m != 2000 {
				t.Errorf("%s/%s: %d hits of %d, want %d hits", pattern, policy, h, h+m, want[policy])
			}
		}
	}
}
