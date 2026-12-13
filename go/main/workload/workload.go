// Package workload makes the same request stream on every machine:
// a xorshift64 random number generator plus four key patterns.
// It is a bit-for-bit port of src/workload.c.
package workload

// Pattern is the shape of the request stream.
type Pattern int

const (
	Uniform Pattern = iota
	Zipf
	Scan
	Shift
)

var names = []string{"uniform", "zipf", "scan", "shift"}

func (p Pattern) String() string { return names[p] }

// FromName finds a pattern by name.
func FromName(name string) (Pattern, bool) {
	for i, n := range names {
		if n == name {
			return Pattern(i), true
		}
	}
	return 0, false
}

// Workload gives out key numbers 0..keys-1.
type Workload struct {
	pattern    Pattern
	keys       int
	shiftEvery int
	made       int
	rng        uint64
	cumulative []float64 // zipf running totals, see zipfPick
}

// New makes a workload. keys must be at least 1.
func New(pattern Pattern, keys int, seed uint64, shiftEvery int) *Workload {
	if keys < 1 {
		return nil
	}
	if shiftEvery < 1 {
		shiftEvery = 1
	}
	if seed == 0 {
		seed = 1 // xorshift must not start at 0
	}
	w := &Workload{pattern: pattern, keys: keys, shiftEvery: shiftEvery, rng: seed}
	total := 0.0
	for i := 0; i < keys; i++ {
		total += 1.0 / float64(i+1)
		w.cumulative = append(w.cumulative, total)
	}
	return w
}

// next is the small random number generator (xorshift64).
func (w *Workload) next() uint64 {
	x := w.rng
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	w.rng = x
	return x
}

// unit is a uniform number in [0, 1).
func (w *Workload) unit() float64 {
	return float64(w.next()>>11) / 9007199254740992.0
}

// zipfPick: key i is chosen with weight 1/(i+1). Binary search on the running totals.
func (w *Workload) zipfPick() int {
	target := w.unit() * w.cumulative[w.keys-1]
	lo, hi := 0, w.keys-1
	for lo < hi { // first index whose total >= target
		mid := (lo + hi) / 2
		if w.cumulative[mid] >= target {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}

// Next returns the next key number.
func (w *Workload) Next() int {
	n := w.made
	w.made++
	switch w.pattern {
	case Uniform:
		return int(w.next() % uint64(w.keys))
	case Scan:
		return n % w.keys
	case Shift:
		key := w.zipfPick()
		if (n/w.shiftEvery)%2 == 1 { // odd phase: the hot keys have moved
			key = (key + w.keys/2) % w.keys
		}
		return key
	default:
		return w.zipfPick()
	}
}
