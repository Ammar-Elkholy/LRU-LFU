//go:build ignore

// onefile - the WHOLE project in ONE Go file, split among 9 teammates (the PART markers below are just the code sections).
//
// Everything is plain Go standard library. Every part is real, working code and
// every part has something technical to explain.
//
//	ROLE 1  Cache core         lines    1-164   header, Cache, the policy interface, events, stats, fake slow backend
//	ROLE 2  LRU + LFU          lines  165-306   1 list / 1 list per use-count + lowest
//	ROLE 3  LRFU + 2Q          lines  307-501   decayed score / two queues + ghost list (scan resistant)
//	ROLE 4  ARC                lines  502-635   self-tuning, 4 lists, adaptive target
//	ROLE 5  Protocol + daemon  lines  636-900   text protocol, Unix socket, goroutine per client, ctl client
//	ROLE 6  Workload + main    lines  901-1030 + 1612-end   xorshift generator, zipf/scan/shift, bench, load, main()
//	ROLE 7  Bridge core        lines 1031-1201  state, caches per policy, ticker loop, SSE publish, helpers
//	ROLE 8  HTTP API + SSE     lines 1202-1436  /api/* handlers, validation, Server-Sent Events
//	ROLE 9  Self-test          lines 1437-1611  contains/findPage, golden numbers, invariants, parser, daemon + HTTP tests
//
// (line numbers above are for main.go; this file has extra comment lines)
//
// How to run (from this folder):
//
//	go run . bench                       compare the 5 policies on 4 traffic patterns
//	go run . daemon lru /tmp/c.sock 16   start a cache daemon (policy, socket, capacity)
//	go run . ctl /tmp/c.sock set a 1     talk to it:  get KEY | set KEY VALUE | del KEY | stats | dump
//	go run . load /tmp/c.sock zipf 1000  send 1000 GETs of a pattern to a running daemon
//	go run . web 127.0.0.1:8081          the browser lab (open the address in a browser)
//	go run . selftest                    all checks, prints PASS or the first failure
//
// The browser page is ../../web/index.html (pass -page FILE to use another one).
package main

import (
	"bufio"
	"container/list"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ======================================================================
// PART 1 - CACHE CORE
//
// A Cache stores the VALUES and counts hits and misses. It does not decide
// who gets evicted: it asks a `policy`. The policy only tracks KEYS.
// So all five algorithms plug into the same Cache through 4 methods.
// ======================================================================

// دي أسماء الخوارزميات الخمسة بالترتيب اللي الموقع بيعرضهم بيه. لو عايز تضيف خوارزمية جديدة ضيف اسمها هنا.
var Policies = []string{"lru", "lfu", "lrfu", "2q", "arc"}

// الداتابيز البطيئة (وهمية): كل miss بيكلفنا 50 ملي ثانية. بنحسب بيها الوقت اللي الكاش وفّره.
const BackendLatencyMS = 50

// بتجيب القيمة من الباك إند الوهمي. الشغل الحقيقي: قيمة المفتاح بتبقى "value-of-" + المفتاح.
func fetch(key string) string { return "value-of-" + key }

// عدادات: hits = لقيناه في الكاش، misses = ملقيناهوش، evictions = اتشال عشان نعمل مكان.
type Stats struct{ Hits, Misses, Evictions uint64 }

// سطر واحد في الـ Dump: المفتاح + رقم صغير (badge) معناه بيختلف حسب الخوارزمية (LFU = عدد الاستخدام، 2Q/ARC = أنهي قايمة).
type Entry struct {
	Key  string `json:"key"`
	Freq uint   `json:"freq"`
}

// ده قلب التصميم: كل خوارزمية لازم تعمل الـ 4 دوال دول بس، والكاش مش بيهمه مين اللي شغال.
// يعني نغيّر LRU بـ ARC من غير ما نلمس سطر واحد في الكاش. (ده اسمه Strategy pattern).
type policy interface {
	// hit: مفتاح موجود اتستخدم دلوقتي، حدّث ترتيبه/عداده.
	hit(key string)
	// admit: مفتاح جديد داخل. لو الكاش مليان لازم تشيل واحد وترجّع اسمه (victim).
	admit(key string) (victim string, evicted bool)
	// forget: المستخدم مسح المفتاح بإيده، شيله من حساباتك.
	forget(key string)
	// dump: رجّع المفاتيح بالترتيب، وأول واحد هو الضحية الجاية (اللي هيتشال لو حصل eviction).
	dump() []Entry
}

// الكاش نفسه: بيخزن القيم في map، وبيسأل الـ policy تقرر مين يتشال. الـ listener بيبلّغ الموقع بكل حدث.
type Cache struct {
	name     string
	capacity int
	values   map[string]string
	pol      policy
	stats    Stats
	listener func(ev, key string)
}

// المصنع: بياخد السعة والاسم ويعمل الخوارزمية المناسبة. اسم غلط = error.
func newCache(capacity int, name string) (*Cache, error) {
	if capacity < 1 {
		return nil, fmt.Errorf("capacity must be at least 1")
	}
	var p policy
	// هنا اختيار الخوارزمية من الاسم.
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
	return &Cache{name: name, capacity: capacity, values: map[string]string{}, pol: p}, nil
}

// بتبلّغ الـ listener (لو موجود) إن حصل حدث: hit/miss/insert/update/evict/delete.
func (c *Cache) emit(ev, key string) {
	if c.listener != nil {
		c.listener(ev, key)
	}
}

// Get: لو المفتاح موجود = hit وبنقول للـ policy تحدّثه. لو مش موجود = miss ومفيش حاجة بتتغير جوه.
func (c *Cache) Get(key string) (string, bool) {
	v, ok := c.values[key]
	if !ok {
		c.stats.Misses++
		c.emit("miss", key)
		return "", false
	}
	c.stats.Hits++
	c.pol.hit(key)
	c.emit("hit", key)
	return v, true
}

// Set: لو المفتاح موجود بنحدّث قيمته (يتحسب استخدام ومفيش طرد).
// لو جديد والكاش مليان، الـ policy بتختار الضحية وإحنا بنمسحها.
func (c *Cache) Set(key, value string) {
	if _, ok := c.values[key]; ok {
		c.values[key] = value
		c.pol.hit(key)
		c.emit("update", key)
		return
	}
	// بنسأل الـ policy: ادخّل المفتاح الجديد، وقولي مين اللي لازم يخرج (لو لزم).
	if victim, evicted := c.pol.admit(key); evicted {
		// بنعلن الطرد وقيمة الضحية لسه متخزنة، عشان اللي بيسمع يشوفها قبل ما تتمسح.
		c.emit("evict", victim)
		delete(c.values, victim)
		c.stats.Evictions++
	}
	c.values[key] = value
	c.emit("insert", key)
}

// Delete: مسح يدوي. بيرجّع true لو المفتاح كان موجود.
func (c *Cache) Delete(key string) bool {
	if _, ok := c.values[key]; !ok {
		return false
	}
	c.pol.forget(key)
	delete(c.values, key)
	c.emit("delete", key)
	return true
}

// بتعرض محتوى الكاش بترتيب الطرد، من غير ما تغيّر حاجة.
func (c *Cache) Dump() []Entry { return c.pol.dump() }

// ======================================================================
// PART 2 - LRU - Least Recently Used
//
// Evict the key nobody touched for the longest time.
// One list, ordered by last use: front = used just now, back = victim.
// ======================================================================

// LRU = اطرد اللي محدش لمسه من أطول وقت. قايمة واحدة: الأمام = لسه مستخدم، الخلف = الضحية.
type lru struct {
	capacity int
	// الـ list.List دي قايمة مربوطة (linked list) جاهزة من Go: الإضافة والنقل فيها O(1).
	order *list.List
	// map بتوصّلنا لمكان أي مفتاح في القايمة على طول، من غير ما نلف عليها.
	at map[string]*list.Element
}

func newLRU(capacity int) *lru {
	return &lru{capacity: capacity, order: list.New(), at: make(map[string]*list.Element)}
}

// لما المفتاح يتستخدم، بننقله لأول القايمة (بقى الأحدث).
func (p *lru) hit(key string) {
	// ده سطر LRU كله: انقله للأمام.
	p.order.MoveToFront(p.at[key])
}

// مفتاح جديد: لو مليان نشيل اللي في آخر القايمة (الأقدم)، وبعدين نحط الجديد في الأول.
func (p *lru) admit(key string) (victim string, evicted bool) {
	if len(p.at) >= p.capacity {
		victim, evicted = p.order.Back().Value.(string), true
		p.forget(victim)
	}
	// الجديد دايمًا في الأمام لأنه لسه مستخدم.
	p.at[key] = p.order.PushFront(key)
	return
}

// مسح مفتاح من القايمة والـ map.
func (p *lru) forget(key string) {
	p.order.Remove(p.at[key])
	delete(p.at, key)
}

// بنمشي من الخلف للأمام، فالأقدم (الضحية) يطلع الأول.
func (p *lru) dump() []Entry {
	out := make([]Entry, 0, len(p.at))
	for e := p.order.Back(); e != nil; e = e.Prev() {
		out = append(out, Entry{Key: e.Value.(string)})
	}
	return out
}

// ======================================================================
// PART 3 - LFU - Least Frequently Used
//
// Evict the key used the fewest times (tie: the one that waited longest).
// Keys sit in one list per use count; the victim is the oldest key of the
// lowest count.
//
//	byCount[1] = [D C]   byCount[2] = [A]   byCount[5] = [B]   (front = newest)
// ======================================================================

// عنصر LFU: المفتاح + كام مرة اتستخدم.
type lfuItem struct {
	key   string
	count uint
}

// LFU = اطرد الأقل استخدامًا (ولو اتساووا، اللي استنى أطول). مفيش قايمة واحدة: في قايمة لكل عدد استخدام.
type lfu struct {
	capacity int
	// قوايم حسب العدد: byCount[1] فيها اللي اتستخدم مرة، byCount[2] مرتين... وهكذا.
	byCount map[uint]*list.List
	at      map[string]*list.Element
	// أصغر عدد استخدام موجود حاليًا. منه نعرف الضحية بسرعة.
	lowest uint
}

func newLFU(capacity int) *lfu {
	return &lfu{capacity: capacity, byCount: make(map[uint]*list.List), at: make(map[string]*list.Element)}
}

// بتحط العنصر في قايمة عدده (في الأمام = الأحدث بين المتساويين).
func (p *lfu) place(item *lfuItem) {
	if p.byCount[item.count] == nil {
		p.byCount[item.count] = list.New()
	}
	p.at[item.key] = p.byCount[item.count].PushFront(item)
}

// بتشيل العنصر من قايمة عدده، ولو القايمة فضيت بتمسحها.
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

// بتحسب `lowest` من جديد. لازم بعد المسح أو الطرد لأن الأصغر ممكن يتغير.
func (p *lfu) findLowest() {
	p.lowest = 0
	for count := range p.byCount {
		if p.lowest == 0 || count < p.lowest {
			p.lowest = count
		}
	}
}

// استخدام جديد: شيله من قايمته، زوّد عداده 1، وحطه في قايمة العدد الأكبر.
func (p *lfu) hit(key string) {
	item := p.unplace(key)
	item.count++
	p.place(item)
	p.findLowest()
}

// جديد: لو مليان، الضحية هي أقدم واحد في أقل قايمة. المفتاح الجديد بيبدأ بعدد 1.
func (p *lfu) admit(key string) (victim string, evicted bool) {
	if len(p.at) >= p.capacity {
		// Back() = الأقدم في القايمة. ده بيكسر التعادل لصالح اللي استنى أكتر.
		victim, evicted = p.byCount[p.lowest].Back().Value.(*lfuItem).key, true
		p.unplace(victim)
	}
	p.place(&lfuItem{key: key, count: 1})
	p.lowest = 1
	return
}

// مسح يدوي ثم إعادة حساب الأصغر.
func (p *lfu) forget(key string) {
	p.unplace(key)
	p.findLowest()
}

// بنرتب الأعداد من الأصغر للأكبر، وجوه كل عدد من الأقدم للأحدث. الـ badge = عدد الاستخدام.
func (p *lfu) dump() []Entry {
	counts := make([]int, 0, len(p.byCount))
	for count := range p.byCount {
		counts = append(counts, int(count))
	}
	sort.Ints(counts)
	out := make([]Entry, 0, len(p.at))
	for _, count := range counts {
		for e := p.byCount[uint(count)].Back(); e != nil; e = e.Prev() {
			out = append(out, Entry{Key: e.Value.(*lfuItem).key, Freq: uint(count)})
		}
	}
	return out
}

// ======================================================================
// PART 4 - LRFU - Least Recently AND Frequently Used   (bonus)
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

// لامبدا = سرعة نسيان الاستخدامات القديمة. صغيرة = أقرب لـ LFU، كبيرة = أقرب لـ LRU. 0.1 حل وسط.
const lrfuLambda = 0.1

// كل مفتاح له درجة (score) وآخر وقت استخدام.
type lrfuItem struct {
	key   string
	score float64
	last  uint64
}

// clock هو "الوقت": عداد بيزيد 1 مع كل استخدام أو إدخال، مش ساعة حقيقية.
type lrfu struct {
	capacity int
	clock    uint64
	items    map[string]*lrfuItem
}

func newLRFU(capacity int) *lrfu {
	return &lrfu{capacity: capacity, items: make(map[string]*lrfuItem)}
}

// الدرجة دلوقتي = الدرجة القديمة × 0.5 أُس (لامبدا × الوقت اللي عدى). يعني الماضي بيتبخر تدريجيًا.
func (p *lrfu) scoreNow(it *lrfuItem) float64 {
	return it.score * math.Pow(0.5, lrfuLambda*float64(p.clock-it.last))
}

// استخدام جديد: الدرجة = 1 + (القديمة بعد ما بهتت).
func (p *lrfu) hit(key string) {
	p.clock++
	it := p.items[key]
	it.score = 1 + p.scoreNow(it)
	it.last = p.clock
}

// بترتب كل المفاتيح من أقل درجة لأعلى (ولو اتساووا، اللي اتستخدم من أقدم). الأول = الضحية.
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

// جديد: لو مليان نشيل صاحب أقل درجة. الجديد بيبدأ بدرجة 1. (الاختيار بيلف على الكل O(n) بس واضح ومقروء).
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

// الـ badge هنا = الدرجة × 100 مقرّبة، عشان تظهر كرقم صحيح في الموقع.
func (p *lrfu) dump() []Entry {
	out := make([]Entry, 0, len(p.items))
	for _, it := range p.ranked() {
		out = append(out, Entry{Key: it.key, Freq: uint(math.Round(p.scoreNow(it) * 100))})
	}
	return out
}

// ======================================================================
// PART 5 - 2Q - Two Queues   (bonus)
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

// بنخزن لكل مفتاح مكانه + أنهي قايمة هو فيها.
type twoQSlot struct {
	el    *list.Element
	queue *list.List
}

// 2Q: المفتاح الجديد لازم يثبت نفسه الأول. in = غرفة اختبار (FIFO) للجُداد، main = المكان الآمن (LRU)، ghost = ذاكرة بأسماء اللي خرجوا من in (من غير قيم).
type twoQ struct {
	capacity, inShare, ghostMax int
	in, main, ghost             *list.List
	at                          map[string]*twoQSlot
	ghostAt                     map[string]*list.Element
}

// in بياخد ربع المكان، والـ ghost نص السعة.
func newTwoQ(capacity int) *twoQ {
	return &twoQ{
		capacity: capacity,
		inShare:  max(1, capacity/4),
		ghostMax: max(1, capacity/2),
		in:       list.New(), main: list.New(), ghost: list.New(),
		at: make(map[string]*twoQSlot), ghostAt: make(map[string]*list.Element),
	}
}

// لو المفتاح في main نحدّثه. لو لسه في in مفيش تحديث (FIFO بسيط).
func (p *twoQ) hit(key string) {
	if s := p.at[key]; s.queue == p.main {
		p.main.MoveToFront(s.el)
	}
}

// نطرد من in لو عدّى حصته، غير كده من main.
func (p *twoQ) victimQueue() *list.List {
	if p.in.Len() > p.inShare || p.main.Len() == 0 {
		return p.in
	}
	return p.main
}

// لو المفتاح الجديد موجود في الـ ghost، يبقى اتطرد بدري غلط، فنديه مكان آمن في main على طول.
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
		// اللي خرج من in بنفتكر اسمه في الـ ghost. ولو الـ ghost كبر، بنشيل أقدم اسم.
		if q == p.in {
			p.ghostAt[victim] = p.ghost.PushFront(victim)
			if p.ghost.Len() > p.ghostMax {
				p.dropGhost(p.ghost.Back())
			}
		}
	}
	q := p.in
	if wasGhost {
		q = p.main
	}
	p.at[key] = &twoQSlot{el: q.PushFront(key), queue: q}
	return
}

// بتمسح اسم من الـ ghost.
func (p *twoQ) dropGhost(el *list.Element) {
	delete(p.ghostAt, p.ghost.Remove(el).(string))
}

// مسح يدوي من أي قايمة المفتاح فيها.
func (p *twoQ) forget(key string) {
	s := p.at[key]
	s.queue.Remove(s.el)
	delete(p.at, key)
}

// الضحية الجاية أول، والـ badge: 1 = in، 2 = main.
func (p *twoQ) dump() []Entry {
	first := p.victimQueue()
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
		for e := q.Back(); e != nil; e = e.Prev() {
			out = append(out, Entry{Key: e.Value.(string), Freq: badge})
		}
	}
	return out
}

// ======================================================================
// PART 6 - ARC - Adaptive Replacement Cache   (bonus)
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

// مكان مفتاح في ARC: العنصر + القايمة اللي هو فيها.
type arcSlot struct {
	el   *list.Element
	list *list.List
}

// ARC: قايمتين t1 (اتشاف مرة) و t2 (اتشاف مرتين+)، وقايمتين ghost: b1/b2 (أسماء اللي طلعوا منهم).
// target = كام مكان t1 المفروض ياخد. بيتعدل لوحده حسب أخطائنا، عشان كده اسمها Adaptive.
type arc struct {
	capacity, target int
	t1, t2, b1, b2   *list.List
	where            map[string]*arcSlot
}

// بداية فاضية، target = 0.
func newARC(capacity int) *arc {
	return &arc{
		capacity: capacity,
		t1:       list.New(), t2: list.New(), b1: list.New(), b2: list.New(),
		where: make(map[string]*arcSlot),
	}
}

// انقل المفتاح لأول قايمة تانية (بيشيله من القديمة الأول).
func (p *arc) moveToFront(key string, to *list.List) {
	p.remove(key)
	p.where[key] = &arcSlot{el: to.PushFront(key), list: to}
}

// شيل المفتاح من أي قايمة هو فيها.
func (p *arc) remove(key string) {
	if s := p.where[key]; s != nil {
		s.list.Remove(s.el)
		delete(p.where, key)
	}
}

// شيل أقدم مفتاح في القايمة وارجّع اسمه.
func (p *arc) dropOldest(l *list.List) string {
	key := l.Back().Value.(string)
	p.remove(key)
	return key
}

// كام مفتاح متخزن فعلًا (t1 + t2). الـ ghost مش بيتحسب لأنه من غير قيم.
func (p *arc) resident() int { return p.t1.Len() + p.t2.Len() }

// القرار الأساسي: نطرد من t1 ولا t2؟ لو t1 عدّى حصته (target) نطرد منه، غير كده من t2.
func (p *arc) takeFromT1(newKeyWasInB2 bool) bool {
	t1 := p.t1.Len()
	if p.t2.Len() == 0 {
		return true
	}
	return t1 >= 1 && (t1 > p.target || (newKeyWasInB2 && t1 == p.target))
}

// لو الكاش مليان، اطرد حد وحوّله لـ ghost (b1 لو من t1، b2 لو من t2).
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

// أي استخدام تاني = المفتاح بقى مجرّب، يتنقل لأول t2.
func (p *arc) hit(key string) { p.moveToFront(key, p.t2) }

// 3 حالات: المفتاح في b1، أو في b2، أو جديد خالص.
func (p *arc) admit(key string) (victim string, evicted bool) {
	switch s := p.where[key]; {
	// اتطرد من t1 بدري! يعني الحداثة تستاهل مكان أكتر، فنكبّر target.
	case s != nil && s.list == p.b1:
		p.target = min(p.capacity, p.target+max(p.b2.Len()/p.b1.Len(), 1))
		victim, evicted = p.makeRoom(false)
		p.moveToFront(key, p.t2)
	// اتطرد من t2 بدري! يعني التكرار يستاهل مكان أكتر، فنصغّر target.
	case s != nil && s.list == p.b2:
		p.target = max(0, p.target-max(p.b1.Len()/p.b2.Len(), 1))
		victim, evicted = p.makeRoom(true)
		p.moveToFront(key, p.t2)
	// مفتاح جديد خالص: بيدخل t1. وقبلها بننضّف لو القوايم كلها كبرت (الحد الأقصى 2 × السعة).
	default:
		total := p.t1.Len() + p.t2.Len() + p.b1.Len() + p.b2.Len()
		if p.t1.Len()+p.b1.Len() == p.capacity {
			if p.t1.Len() < p.capacity {
				p.dropOldest(p.b1)
				victim, evicted = p.makeRoom(false)
			} else {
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

// مسح يدوي.
func (p *arc) forget(key string) { p.remove(key) }

// الضحية الجاية أول. الـ badge: 1 = t1، 2 = t2.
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
		for e := l.Back(); e != nil; e = e.Prev() {
			out = append(out, Entry{Key: e.Value.(string), Freq: badge})
		}
	}
	return out
}

// ======================================================================
// PART 7 - PROTOCOL + DAEMON
//
// The daemon holds ONE Cache and talks to clients over a Unix socket with
// a text protocol, one line per request, one line per reply:
//
//	GET k        -> HIT <value> | MISS <value>   (a miss reads the backend and stores it: read-through)
//	SET k v      -> OK
//	DEL k        -> OK | NOTFOUND
//	STATS        -> hits=.. misses=.. evictions=.. size=a/b policy=.. saved_ms=..
//	DUMP         -> key:badge key:badge ...      (next victim first)
//	SUBSCRIBE    -> OK, then the server pushes "EVT <type> <key>" lines
//	QUIT         -> OK, then the server closes the connection
//	anything bad -> ERR <why>
//
// Concurrency: one goroutine per client reads lines; ONE mutex protects the
// Cache (it is not thread-safe); one writer goroutine per client sends the
// replies, so a slow client can never block the cache.
// ======================================================================

const (
	// حدود الأمان: المفتاح 64 حرف، القيمة 1024، والسطر كله له سقف. ده بيمنع أي عميل يبعت حاجة ضخمة.
	maxKeyLen   = 64
	maxValueLen = 1024
	maxLineLen  = maxKeyLen + maxValueLen + 64
)

// أمر بعد التحليل: verb (GET/SET..)، key، value، أو err لو الأمر غلط.
type command struct {
	verb, key, value string
	err              string
}

// المحلل: بياخد السطر الخام ويطلع أمر منظم أو رسالة خطأ واضحة. كل التحققات هنا.
func parse(line string) command {
	line = strings.TrimSpace(line)
	if line == "" {
		return command{err: "empty command"}
	}
	if len(line) >= maxLineLen {
		return command{err: "line too long"}
	}
	// بنقسم أول كلمة (الأمر) عن الباقي. SplitN مع 2 عشان القيمة ممكن يبقى فيها مسافات.
	fields := strings.SplitN(line, " ", 2)
	verb := strings.ToUpper(fields[0])
	rest := ""
	if len(fields) == 2 {
		rest = strings.TrimSpace(fields[1])
	}
	switch verb {
	// الأوامر دي مبتاخدش arguments.
	case "STATS", "DUMP", "SUBSCRIBE", "QUIT":
		if rest != "" {
			return command{err: "this command takes no arguments"}
		}
		return command{verb: verb}
	case "GET", "SET", "DEL":
	default:
		return command{err: "unknown command"}
	}
	if rest == "" {
		return command{err: "missing key"}
	}
	// المفتاح أول كلمة، وكل الباقي هو القيمة.
	kv := strings.SplitN(rest, " ", 2)
	key, value := kv[0], ""
	if len(kv) == 2 {
		value = strings.TrimSpace(kv[1])
	}
	switch {
	case len(key) > maxKeyLen:
		return command{err: "key too long (max 64)"}
	case verb == "SET" && value == "":
		return command{err: "missing value"}
	case verb == "SET" && len(value) > maxValueLen:
		return command{err: "value too long (max 1024)"}
	case verb != "SET" && value != "":
		return command{err: "too many arguments"}
	}
	return command{verb: verb, key: key, value: value}
}

// المنفّذ: بيشغّل أمر على الكاش ويرجّع نص الرد. نفس الدالة بتخدم الـ daemon والـ web والـ bench.
func execute(c *Cache, cmd command) string {
	if cmd.err != "" {
		return "ERR " + cmd.err
	}
	switch cmd.verb {
	// GET = read-through: لو hit نرجّع القيمة، لو miss نجيبها من الباك إند ونخزنها وبعدين نرد MISS.
	case "GET":
		if v, ok := c.Get(cmd.key); ok {
			return "HIT " + v
		}
		v := fetch(cmd.key)
		c.Set(cmd.key, v)
		return "MISS " + v
	case "SET":
		c.Set(cmd.key, cmd.value)
		return "OK"
	case "DEL":
		if c.Delete(cmd.key) {
			return "OK"
		}
		return "NOTFOUND"
	// الإحصائيات. saved_ms = كام ملي ثانية وفّرها الكاش (hits × 50).
	case "STATS":
		s := c.stats
		return fmt.Sprintf("hits=%d misses=%d evictions=%d size=%d/%d policy=%s saved_ms=%d",
			s.Hits, s.Misses, s.Evictions, len(c.values), c.capacity, c.name, s.Hits*BackendLatencyMS)
	case "DUMP":
		parts := []string{}
		for _, e := range c.Dump() {
			parts = append(parts, fmt.Sprintf("%s:%d", e.Key, e.Freq))
		}
		return strings.Join(parts, " ")
	case "SUBSCRIBE", "QUIT":
		return "OK"
	}
	return "ERR unknown command"
}

// عميل واحد متوصل: الـ connection، وقناة (out) للرد عليه، وهل مشترك في الأحداث.
type client struct {
	conn       net.Conn
	out        chan string
	subscribed bool
	closed     bool
}

// الـ daemon: كاش واحد + قفل واحد (mu) + قايمة العملاء. الكاش مش thread-safe فالقفل ضروري.
type daemon struct {
	mu      sync.Mutex
	cache   *Cache
	clients map[*client]bool
	ln      net.Listener
}

// إرسال رد: لو قناة العميل مليانة (بطيء)، نقفله بدل ما نوقف السيرفر كله.
func (d *daemon) send(c *client, line string) {
	if c.closed {
		return
	}
	select {
	case c.out <- line:
	default:
		d.drop(c)
	}
}

// قفل عميل مرة واحدة بس (closed بيمنع التكرار).
func (d *daemon) drop(c *client) {
	if c.closed {
		return
	}
	c.closed = true
	delete(d.clients, c)
	close(c.out)
}

// بتشغّل السيرفر على Unix socket: أولًا تتأكد مفيش daemon شغال، وبعدين تفتح السوكت.
func serve(path string, c *Cache) error {
	if conn, err := net.Dial("unix", path); err == nil {
		conn.Close()
		return fmt.Errorf("a daemon is already running on %s", path)
	}
	os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	sig := make(chan os.Signal, 1)
	// لما تدوس Ctrl+C نقفل بنظافة ونمسح ملف السوكت.
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() { <-sig; ln.Close() }()
	fmt.Printf("cached: policy=%s capacity=%d socket=%s\n", c.name, c.capacity, path)
	runDaemon(ln, c)
	os.Remove(path)
	return nil
}

// الحلقة الرئيسية: بتقبل اتصال وتشغّل goroutine لكل عميل (go d.handle).
func runDaemon(ln net.Listener, c *Cache) {
	d := &daemon{cache: c, clients: map[*client]bool{}, ln: ln}
	// أي حدث في الكاش بيتبعت كسطر "EVT ..." لكل اللي عاملين SUBSCRIBE.
	c.listener = func(ev, key string) {
		for cl := range d.clients {
			if cl.subscribed {
				d.send(cl, "EVT "+ev+" "+key)
			}
		}
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go d.handle(conn)
	}
}

// معالج عميل واحد. فيه goroutine للكتابة، والقراءة في الـ loop الأساسي.
func (d *daemon) handle(conn net.Conn) {
	cl := &client{conn: conn, out: make(chan string, 256)}
	d.mu.Lock()
	d.clients[cl] = true
	d.mu.Unlock()

	done := make(chan struct{})
	go func() {
		// goroutine الكاتب: بياخد الردود من القناة ويبعتها، فالعميل البطيء مبيعطّلش الكاش.
		w := bufio.NewWriter(conn)
		for line := range cl.out {
			w.WriteString(line + "\n")
			if len(cl.out) == 0 {
				w.Flush()
			}
		}
		w.Flush()
		conn.Close()
		close(done)
	}()

	// القارئ: كل سطر = أمر. الـ Buffer بيحدد أقصى حجم سطر.
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 4096), maxLineLen*2)
	for sc.Scan() {
		cmd := parse(sc.Text())
		d.mu.Lock()
		// القفل بيتاخد لحظة التنفيذ بس. ده اللي بيخلي الكاش آمن مع عملاء كتير.
		reply := execute(d.cache, cmd)
		if cmd.err == "" && cmd.verb == "SUBSCRIBE" {
			cl.subscribed = true
		}
		d.send(cl, reply)
		quit := cmd.err == "" && cmd.verb == "QUIT"
		if quit {
			d.drop(cl)
		}
		d.mu.Unlock()
		if quit {
			break
		}
	}
	d.mu.Lock()
	d.drop(cl)
	d.mu.Unlock()
	<-done
}

// بتبعت سطر وتستنى سطر رد. بيستخدمها ctl و load.
func ask(conn net.Conn, r *bufio.Reader, line string) (string, error) {
	if _, err := conn.Write([]byte(line + "\n")); err != nil {
		return "", err
	}
	reply, err := r.ReadString('\n')
	return strings.TrimRight(reply, "\r\n"), err
}

// أداة سطر الأوامر: بتتصل بالـ daemon وتبعت أمر وحيد وتطبع الرد.
func ctl(path string, args []string) int {
	conn, err := net.Dial("unix", path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cannot connect to %s (is the daemon running?)\n", path)
		return 1
	}
	defer conn.Close()
	reply, err := ask(conn, bufio.NewReader(conn), strings.Join(args, " "))
	if err != nil && reply == "" {
		fmt.Fprintln(os.Stderr, "no reply:", err)
		return 1
	}
	fmt.Println(reply)
	if strings.HasPrefix(reply, "ERR") {
		return 1
	}
	return 0
}

// ======================================================================
// PART 8 - WORKLOAD GENERATOR + BENCHMARK + LOAD GENERATOR
//
// To compare algorithms fairly they must see the SAME requests. This is a
// deterministic generator: same seed => same stream on every machine (and
// the same numbers as the C and Rust versions).
//
//	uniform  every key equally likely
//	zipf     a few keys are very popular (key i has weight 1/(i+1))  = real life
//	scan     0,1,2,...,keys-1,0,1,...  every key once, in order      = LRU's nightmare
//	shift    zipf, but the hot keys MOVE every `shiftEvery` requests = tests adaptation
// ======================================================================

// أنماط الطلبات: uniform عشوائي متساوي، zipf شعبية (أمثلة الحياة)، scan تمشي بالترتيب، shift الشعبية بتتنقل.
var patterns = []string{"uniform", "zipf", "scan", "shift"}

// مولّد طلبات حتمي: نفس الـ seed = نفس الطلبات دايمًا، فالمقارنة عادلة بين الخوارزميات.
type Workload struct {
	pattern    string
	keys       int
	shiftEvery int
	made       int
	rng        uint64
	// جدول مجاميع الأوزان لـ zipf. بنختار منه بالبحث الثنائي.
	cumulative []float64
}

// بيبني الجدول: وزن المفتاح i = 1/(i+1) (الأول الأشهر).
func newWorkload(pattern string, keys int, seed uint64, shiftEvery int) *Workload {
	if shiftEvery < 1 {
		shiftEvery = 1
	}
	if seed == 0 {
		seed = 1
	}
	w := &Workload{pattern: pattern, keys: keys, shiftEvery: shiftEvery, rng: seed}
	total := 0.0
	for i := 0; i < keys; i++ {
		total += 1.0 / float64(i+1)
		w.cumulative = append(w.cumulative, total)
	}
	return w
}

// xorshift: مولّد أرقام عشوائية صغير وسريع، ونفس النتيجة على أي جهاز.
func (w *Workload) next() uint64 {
	x := w.rng
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	w.rng = x
	return x
}

// بنختار رقم عشوائي ونبحث عنه في الجدول بالبحث الثنائي، فالمفاتيح الأولى تتختار أكتر.
func (w *Workload) zipfPick() int {
	target := float64(w.next()>>11) / 9007199254740992.0 * w.cumulative[w.keys-1]
	lo, hi := 0, w.keys-1
	for lo < hi {
		mid := (lo + hi) / 2
		if w.cumulative[mid] >= target {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}

// الطلب الجاي حسب النمط. في shift بنزحزح المفاتيح للنص كل shiftEvery طلب.
func (w *Workload) Next() int {
	n := w.made
	w.made++
	switch w.pattern {
	case "uniform":
		return int(w.next() % uint64(w.keys))
	case "scan":
		return n % w.keys
	case "shift":
		key := w.zipfPick()
		if (n/w.shiftEvery)%2 == 1 {
			key = (key + w.keys/2) % w.keys
		}
		return key
	}
	return w.zipfPick()
}

// بتشغّل خوارزمية على نمط وترجّع عدد الـ hits. دي الأرقام اللي في الـ golden.
func runBench(policy, pattern string, capacity, keys, requests int) int {
	c, _ := newCache(capacity, policy)
	w := newWorkload(pattern, keys, 42, 300)
	for i := 0; i < requests; i++ {
		execute(c, command{verb: "GET", key: fmt.Sprintf("key%d", w.Next())})
	}
	return int(c.stats.Hits)
}

// جدول المقارنة: كل نمط × كل خوارزمية، بنسبة مئوية.
func bench() {
	fmt.Printf("hit rate, capacity 16, 60 keys, 2000 requests (higher is better)\n\n%-9s", "")
	for _, p := range Policies {
		fmt.Printf("%8s", p)
	}
	fmt.Println()
	for _, pat := range patterns {
		fmt.Printf("%-9s", pat)
		for _, p := range Policies {
			fmt.Printf("%7.1f%%", float64(runBench(p, pat, 16, 60, 2000))/20)
		}
		fmt.Println()
	}
}

// مولّد حمل: بيبعت N طلب GET للـ daemon الحقيقي ويطبع الوقت والإحصائيات.
func load(path, pattern string, n int) int {
	conn, err := net.Dial("unix", path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot connect to", path)
		return 1
	}
	defer conn.Close()
	r := bufio.NewReader(conn)
	w := newWorkload(pattern, 60, 42, 300)
	start := time.Now()
	for i := 0; i < n; i++ {
		if _, err := ask(conn, r, fmt.Sprintf("GET key%d", w.Next())); err != nil {
			fmt.Fprintln(os.Stderr, "daemon went away:", err)
			return 1
		}
	}
	stats, _ := ask(conn, r, "STATS")
	fmt.Printf("%d requests in %v\n%s\n", n, time.Since(start).Round(time.Millisecond), stats)
	return 0
}

// ======================================================================
// PART 9 - WEB BRIDGE: HTTP API + SERVER-SENT EVENTS + SELF-TEST
//
// The browser cannot open a Unix socket, so the bridge sits in between.
// It keeps one Cache per policy, feeds ALL of them the same workload, and
// shows the result as JSON:
//
//	GET  /api/health   {"ok":true}
//	GET  /api/state    everything the page draws (see State)
//	POST /api/config   {"running":bool,"pattern":..,"keys":1..500,"rate":0.5..200,"capacity":1..200}
//	POST /api/step     {"n":1..5000}  run n workload requests right now
//	POST /api/cmd      {"line":"GET a","target":"both"|"lru"|...}  a protocol line, sent to one or all caches
//	POST /api/reset    empty the caches, restart the workload
//	GET  /api/events   Server-Sent Events: "evt" per cache event, "state" every 500 ms
//	GET  /             the web page
//
// One mutex protects everything. A ticker goroutine sends `rate` requests/second.
// (Here the caches live inside the process and are driven through the same
// execute() as the daemon; the full project spawns one real daemon per policy.)
// ======================================================================

// آخر حدث حصل لكل كاش، الموقع بيستخدمه للأنيميشن.
type lastEvent struct {
	Type string `json:"type"`
	Key  string `json:"key"`
}

// بيانات خوارزمية واحدة زي ما الموقع بيرسمها. الـ `json:".."` بتحدد اسم الحقل في الـ JSON.
type Side struct {
	Name      string     `json:"name"`
	Hits      uint64     `json:"hits"`
	Misses    uint64     `json:"misses"`
	Evictions uint64     `json:"evictions"`
	Size      int        `json:"size"`
	Capacity  int        `json:"capacity"`
	Policy    string     `json:"policy"`
	SavedMs   uint64     `json:"saved_ms"`
	Dump      []Entry    `json:"dump"`
	Last      *lastEvent `json:"last"`
}

// الحالة الكاملة اللي الصفحة بترسمها: الإعدادات + الخمس خوارزميات.
type State struct {
	Impl     string  `json:"impl"`
	Running  bool    `json:"running"`
	Pattern  string  `json:"pattern"`
	Keys     int     `json:"keys"`
	Rate     float64 `json:"rate"`
	Capacity int     `json:"capacity"`
	Seq      int64   `json:"seq"`
	Sent     int64   `json:"sent"`
	Sides    []Side  `json:"sides"`
}

// الجسر: المتصفح مش بيفتح Unix socket، فالجسر بيمسك 5 كاشات (واحد لكل خوارزمية) ويديهم كلهم نفس الطلبات.
type Bridge struct {
	mu       sync.Mutex
	page     []byte
	caches   []*Cache
	wl       *Workload
	last     map[string]*lastEvent
	subs     map[chan string]bool
	running  bool
	pattern  string
	keys     int
	capacity int
	rate     float64
	seq      int64
	sent     int64
	done     chan struct{}
}

// أقصى عدد خطوات في الطلب الواحد (حماية).
const maxBurst = 5000

// الإعدادات الافتراضية: zipf، 60 مفتاح، سعة 16، 10 طلب/ثانية.
func newBridge(page []byte) *Bridge {
	b := &Bridge{page: page, subs: map[chan string]bool{}, done: make(chan struct{}),
		running: true, pattern: "zipf", keys: 60, capacity: 16, rate: 10}
	b.build()
	return b
}

// بيعمل الكاشات الخمسة من الأول ويربط كل واحد بـ listener بيبعت الحدث للمتصفح.
func (b *Bridge) build() {
	b.caches = nil
	b.last = map[string]*lastEvent{}
	for _, name := range Policies {
		c, _ := newCache(b.capacity, name)
		name := name
		c.listener = func(ev, key string) {
			b.seq++
			b.last[name] = &lastEvent{ev, key}
			msg, _ := json.Marshal(map[string]any{"seq": b.seq, "side": name, "type": ev, "key": key})
			// الحدث بيتبعت للمتصفح بصيغة Server-Sent Events (سطر event + سطر data).
			b.publish("event: evt\ndata: " + string(msg) + "\n\n")
		}
		b.caches = append(b.caches, c)
	}
	b.wl = newWorkload(b.pattern, b.keys, 42, 20)
}

// بتوزّع رسالة على كل المتصفحات المشتركة. لو واحد بطيء بنتخطاه (default).
func (b *Bridge) publish(msg string) {
	for ch := range b.subs {
		select {
		case ch <- msg:
		default:
		}
	}
}

// بتبني الـ State كامل من الكاشات الحالية.
func (b *Bridge) state() State {
	st := State{Impl: "go", Running: b.running, Pattern: b.pattern, Keys: b.keys, Rate: b.rate,
		Capacity: b.capacity, Seq: b.seq, Sent: b.sent}
	for _, c := range b.caches {
		st.Sides = append(st.Sides, Side{Name: c.name, Hits: c.stats.Hits, Misses: c.stats.Misses,
			Evictions: c.stats.Evictions, Size: len(c.values), Capacity: c.capacity, Policy: c.name,
			SavedMs: c.stats.Hits * BackendLatencyMS, Dump: c.Dump(), Last: b.last[c.name]})
	}
	return st
}

// بتحوّل الـ State لرسالة SSE.
func stateMsg(st State) string {
	data, _ := json.Marshal(st)
	return "event: state\ndata: " + string(data) + "\n\n"
}

// بتشغّل n طلب: كل طلب بيروح لكل الخمس كاشات، فالمقارنة عادلة.
func (b *Bridge) step(n int) {
	for i := 0; i < n; i++ {
		cmd := command{verb: "GET", key: fmt.Sprintf("key%d", b.wl.Next())}
		for _, c := range b.caches {
			execute(c, cmd)
		}
		b.sent++
	}
}

// الساعة: كل 40 ملي ثانية بنحسب كام طلب نبعت حسب الـ rate، وكل 500 ملي بنبعت الحالة.
func (b *Bridge) loop() {
	tick := time.NewTicker(40 * time.Millisecond)
	defer tick.Stop()
	last, acc, sinceState := time.Now(), 0.0, time.Duration(0)
	for {
		select {
		case <-b.done:
			return
		case now := <-tick.C:
			dt := min(now.Sub(last), 250*time.Millisecond)
			last = now
			b.mu.Lock()
			if b.running {
				acc += b.rate * dt.Seconds()
				n := min(int(acc), 25)
				acc -= float64(int(acc))
				b.step(n)
			}
			if sinceState += dt; sinceState >= 500*time.Millisecond {
				sinceState = 0
				b.publish(stateMsg(b.state()))
			}
			b.mu.Unlock()
		}
	}
}

// مساعد: يكتب رد JSON.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// مساعد: يكتب خطأ بصيغة {"error": ...}.
func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// غلاف لأي endpoint: يتأكد من الـ method الصحيح، ولو حصل panic يرد 500 بدل ما السيرفر يقع.
func route(method string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recover() != nil {
				writeErr(w, 500, "internal error")
			}
		}()
		if r.Method != method {
			w.Header().Set("Allow", method)
			writeErr(w, 405, "method not allowed")
			return
		}
		h(w, r)
	}
}

// بيقرأ الـ body بحد أقصى 4 كيلو (حماية من الطلبات الضخمة).
func body(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil {
		writeErr(w, 413, "request body too large (max 4 KB)")
		return nil, false
	}
	return data, true
}

// جدول الـ routes: كل عنوان /api/... بيروح لدالة. وعنوان / بيرجّع صفحة الموقع.
func (b *Bridge) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", route("GET", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "impl": "go"})
	}))
	mux.HandleFunc("/api/state", route("GET", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		writeJSON(w, 200, b.state())
	}))
	mux.HandleFunc("/api/config", route("POST", b.handleConfig))
	mux.HandleFunc("/api/step", route("POST", b.handleStep))
	mux.HandleFunc("/api/cmd", route("POST", b.handleCmd))
	mux.HandleFunc("/api/reset", route("POST", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.build()
		b.sent = 0
		writeJSON(w, 200, b.state())
	}))
	mux.HandleFunc("/api/events", route("GET", b.handleEvents))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			writeErr(w, 404, "not found")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(b.page)
	})
	return mux
}

// تغيير الإعدادات من الموقع. كل حقل بيتفحص ومدى قيمته (مثلاً السعة 1 لـ 200).
func (b *Bridge) handleConfig(w http.ResponseWriter, r *http.Request) {
	data, ok := body(w, r)
	if !ok {
		return
	}
	var raw map[string]json.RawMessage
	if len(strings.TrimSpace(string(data))) > 0 && (json.Unmarshal(data, &raw) != nil || raw == nil) {
		writeErr(w, 400, "body must be a JSON object")
		return
	}
	var (
		running        *bool
		pattern        *string
		keys, capacity *int
		rate           *float64
	)
	for k, v := range raw {
		var err error
		switch k {
		case "running":
			running = new(bool)
			err = json.Unmarshal(v, running)
		case "pattern":
			pattern = new(string)
			if err = json.Unmarshal(v, pattern); err == nil && !contains(patterns, *pattern) {
				err = fmt.Errorf("bad pattern")
			}
		case "keys":
			keys = new(int)
			if err = json.Unmarshal(v, keys); err == nil && (*keys < 1 || *keys > 500) {
				err = fmt.Errorf("range")
			}
		case "capacity":
			capacity = new(int)
			if err = json.Unmarshal(v, capacity); err == nil && (*capacity < 1 || *capacity > 200) {
				err = fmt.Errorf("range")
			}
		case "rate":
			rate = new(float64)
			if err = json.Unmarshal(v, rate); err == nil && !(*rate >= 0.5 && *rate <= 200) {
				err = fmt.Errorf("range")
			}
		default:
			writeErr(w, 400, "unknown field "+k)
			return
		}
		if err != nil {
			writeErr(w, 400, "bad value for "+k+" (pattern: uniform|zipf|scan|shift, keys 1-500, capacity 1-200, rate 0.5-200)")
			return
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	// تغيير السعة = نبني الكاشات من الأول. تغيير النمط أو المفاتيح = مولّد طلبات جديد بس.
	rebuild, newStream := false, false
	if running != nil {
		b.running = *running
	}
	if rate != nil {
		b.rate = *rate
	}
	if capacity != nil && *capacity != b.capacity {
		b.capacity, rebuild = *capacity, true
	}
	if pattern != nil && *pattern != b.pattern {
		b.pattern, newStream = *pattern, true
	}
	if keys != nil && *keys != b.keys {
		b.keys, newStream = *keys, true
	}
	if rebuild {
		b.build()
		b.sent = 0
	} else if newStream {
		b.wl = newWorkload(b.pattern, b.keys, 42, 20)
	}
	writeJSON(w, 200, b.state())
}

// تشغيل n طلب فورًا (للأزرار +1 و +100 وهكذا).
func (b *Bridge) handleStep(w http.ResponseWriter, r *http.Request) {
	data, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
	var req struct{ N int }
	if len(strings.TrimSpace(string(data))) > 0 && json.Unmarshal(data, &req) != nil {
		writeErr(w, 400, "bad json")
		return
	}
	if req.N == 0 {
		req.N = 1
	}
	if req.N < 1 || req.N > maxBurst {
		writeErr(w, 400, "n must be 1..5000")
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.step(req.N)
	writeJSON(w, 200, b.state())
}

// بتبعت أمر بروتوكول (زي GET a) لكاش واحد أو لكل الكاشات. ممنوع QUIT و SUBSCRIBE هنا.
func (b *Bridge) handleCmd(w http.ResponseWriter, r *http.Request) {
	data, ok := body(w, r)
	if !ok {
		return
	}
	var req struct{ Line, Target string }
	if json.Unmarshal(data, &req) != nil {
		writeErr(w, 400, `body must be {"line":...,"target":...}`)
		return
	}
	line := strings.TrimSpace(req.Line)
	if line == "" || strings.ContainsAny(line, "\r\n") {
		writeErr(w, 400, "line must be one non-empty line")
		return
	}
	cmd := parse(line)
	if cmd.verb == "QUIT" || cmd.verb == "SUBSCRIBE" {
		writeErr(w, 400, cmd.verb+" is not allowed here")
		return
	}
	if req.Target == "" || req.Target == "all" {
		req.Target = "both"
	}
	if req.Target != "both" && !contains(Policies, req.Target) {
		writeErr(w, 400, "target must be both or one of "+strings.Join(Policies, ", "))
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]string{}
	for _, c := range b.caches {
		if req.Target == "both" || req.Target == c.name {
			out[c.name] = execute(c, cmd)
		}
	}
	writeJSON(w, 200, out)
}

// SSE: اتصال مفتوح بيدفع الأحداث للمتصفح لحظيًا. فيه ping كل 15 ثانية عشان الاتصال ميتقفلش.
func (b *Bridge) handleEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, 500, "streaming not supported")
		return
	}
	ch := make(chan string, 256)
	b.mu.Lock()
	b.subs[ch] = true
	first := stateMsg(b.state())
	b.mu.Unlock()
	defer func() { b.mu.Lock(); delete(b.subs, ch); b.mu.Unlock() }()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(200)
	io.WriteString(w, first)
	fl.Flush()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		var msg string
		select {
		case <-r.Context().Done():
			return
		case <-b.done:
			return
		case <-ping.C:
			msg = ": ping\n\n"
		case msg = <-ch:
		}
		if _, err := io.WriteString(w, msg); err != nil {
			return
		}
		fl.Flush()
	}
}

// مساعد: هل النص موجود في القايمة؟
func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// بتدور على ملف index.html بتاع الموقع في أماكن معروفة، ولو ملقتهوش بترجّع صفحة بسيطة والـ API يفضل شغال.
func findPage(path string) []byte {
	for _, p := range []string{path, "../../web/index.html", "go/web/index.html", "web/index.html"} {
		if p == "" {
			continue
		}
		if data, err := os.ReadFile(p); err == nil {
			return data
		}
	}
	return []byte("<h1>onefile</h1><p>page not found: pass -page FILE. The API still works at /api/state</p>")
}

// ----------------------------------------------------------------------
// SELF-TEST: `go run . selftest`
// ----------------------------------------------------------------------

// الأرقام المرجعية: عدد الـ hits المتوقع لكل نمط × خوارزمية (سعة 16، 60 مفتاح، seed 42، 2000 طلب). لو أي خوارزمية اتغيرت بالغلط، الاختبار هيفشل.
var golden = map[string]map[string]int{
	"zipf":    {"lru": 1239, "lfu": 1397, "lrfu": 1269, "2q": 1290, "arc": 1291},
	"scan":    {"lru": 0, "lfu": 0, "lrfu": 0, "2q": 0, "arc": 0},
	"shift":   {"lru": 1228, "lfu": 1123, "lrfu": 1246, "2q": 1249, "arc": 1246},
	"uniform": {"lru": 538, "lfu": 535, "lrfu": 541, "2q": 548, "arc": 537},
}

// الاختبار الذاتي `go run . selftest`: بيشغّل كل التشييكات وبيطبع PASS أو FAIL.
func selftest() int {
	fails := 0
	check := func(name string, ok bool, detail ...any) {
		if ok {
			fmt.Println("  ok   ", name)
			return
		}
		fails++
		fmt.Println("  FAIL ", name, fmt.Sprint(detail...))
	}

	for _, pat := range patterns {
		for _, pol := range Policies {
			// اختبار 1: الأرقام لازم تطابق الـ golden بالظبط.
			got := runBench(pol, pat, 16, 60, 2000)
			check(fmt.Sprintf("golden %s/%s", pat, pol), got == golden[pat][pol], " got ", got, " want ", golden[pat][pol])
		}
	}

	for _, pol := range Policies {
		c, _ := newCache(5, pol)
		// اختبار 2: عمليات عشوائية (Set/Get/Delete) 3000 مرة، ونتأكد دايمًا إن الحجم ≤ السعة والـ dump مطابق للمخزّن.
		seed, bad := uint64(7), ""
		for i := 0; i < 3000 && bad == ""; i++ {
			seed = seed*6364136223846793005 + 1442695040888963407
			k, op := fmt.Sprintf("k%d", (seed>>33)%12), (seed>>20)%3
			switch op {
			case 0:
				c.Set(k, "v")
			case 1:
				c.Get(k)
			default:
				c.Delete(k)
			}
			keys := map[string]bool{}
			for _, e := range c.Dump() {
				keys[e.Key] = true
			}
			switch {
			case len(c.values) > 5:
				bad = "size over capacity"
			case len(c.Dump()) != len(c.values) || len(keys) != len(c.values):
				bad = "dump does not match the stored keys"
			}
		}
		check("invariants "+pol, bad == "", bad)
	}

	// اختبار 3: المحلل لازم يرد برسالة الخطأ الصح لكل أمر غلط.
	for line, want := range map[string]string{
		"": "empty command", "FLY a": "unknown command", "GET": "missing key", "SET a": "missing value",
		"STATS x": "this command takes no arguments", "GET a b": "too many arguments",
	} {
		check("parse "+strconv.Quote(line), parse(line).err == want, parse(line).err)
	}
	c, _ := newCache(2, "lru")
	r := []string{execute(c, parse("SET a 1")), execute(c, parse("GET a")), execute(c, parse("GET b")), execute(c, parse("DEL zz"))}
	check("protocol replies", strings.Join(r, "|") == "OK|HIT 1|MISS value-of-b|NOTFOUND", r)

	// اختبار 4: daemon حقيقي على سوكت مؤقت: الاشتراك في الأحداث وأمر QUIT.
	dir, _ := os.MkdirTemp("", "onefile")
	defer os.RemoveAll(dir)
	sock := dir + "/s"
	ln, err := net.Listen("unix", sock)
	check("daemon listens", err == nil, err)
	if err == nil {
		dc, _ := newCache(2, "lru")
		go runDaemon(ln, dc)
		a, _ := net.Dial("unix", sock)
		ra := bufio.NewReader(a)
		sub, _ := net.Dial("unix", sock)
		rs := bufio.NewReader(sub)
		ask(sub, rs, "SUBSCRIBE")
		ask(a, ra, "SET x 1")
		ask(a, ra, "GET x")
		evt1, _ := rs.ReadString('\n')
		evt2, _ := rs.ReadString('\n')
		check("subscriber got events", evt1 == "EVT insert x\n" && evt2 == "EVT hit x\n", evt1, evt2)
		quit, _ := ask(a, ra, "QUIT")
		_, rerr := ra.ReadString('\n')
		check("QUIT closes the connection", quit == "OK" && rerr != nil, quit, rerr)
		a.Close()
		sub.Close()
		ln.Close()
	}

	// اختبار 5: نفس الـ seed لازم يدي نفس الطلبات (حتمي).
	w1, w2 := newWorkload("zipf", 60, 42, 300), newWorkload("zipf", 60, 42, 300)
	same := true
	for i := 0; i < 500; i++ {
		same = same && w1.Next() == w2.Next()
	}
	check("workload is deterministic", same)

	// اختبار 6: الـ API الحقيقي على سيرفر مؤقت: step، cmd، config، reset، والـ method الغلط = 405.
	b := newBridge([]byte("<html></html>"))
	b.running = false
	srv := httptest.NewServer(b.handler())
	defer srv.Close()
	post := func(path, payload string) (int, map[string]any) {
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(payload))
		if err != nil {
			return 0, nil
		}
		defer resp.Body.Close()
		var m map[string]any
		json.NewDecoder(resp.Body).Decode(&m)
		return resp.StatusCode, m
	}
	code, st := post("/api/step", `{"n":250}`)
	sides, _ := st["sides"].([]any)
	check("step 250 -> 5 sides, sent 250", code == 200 && len(sides) == 5 && st["sent"] == float64(250), code, st["sent"])
	allSum := len(sides) == 5
	for _, s := range sides {
		m := s.(map[string]any)
		allSum = allSum && m["hits"].(float64)+m["misses"].(float64) == 250
	}
	check("every side saw 250 requests", allSum)
	for _, badBody := range []string{`{"n":-1}`, `{"n":5001}`, `{"n":"x"}`, `nope`} {
		code, _ := post("/api/step", badBody)
		check("step rejects "+badBody, code == 400, code)
	}
	code, m := post("/api/cmd", `{"line":"GET zz","target":"2q"}`)
	check("cmd to one policy", code == 200 && len(m) == 1 && strings.HasPrefix(fmt.Sprint(m["2q"]), "MISS"), code, m)
	code, _ = post("/api/cmd", `{"line":"QUIT"}`)
	check("cmd refuses QUIT", code == 400, code)
	code, _ = post("/api/config", `{"capacity":0}`)
	check("config rejects capacity 0", code == 400, code)
	code, st = post("/api/config", `{"capacity":8,"pattern":"scan"}`)
	check("config applies and rebuilds", code == 200 && st["capacity"] == float64(8) && st["sent"] == float64(0), code, st)
	code, st = post("/api/reset", ``)
	check("reset", code == 200 && st["sent"] == float64(0), code)
	resp, err := http.Get(srv.URL + "/api/state")
	check("GET state", err == nil && resp.StatusCode == 200)
	resp, _ = http.Get(srv.URL + "/api/step")
	check("wrong method -> 405", resp != nil && resp.StatusCode == 405)

	close(b.done)
	if fails > 0 {
		fmt.Printf("\n%d FAILED\n", fails)
		return 1
	}
	fmt.Println("\nPASS")
	return 0
}

// ----------------------------------------------------------------------
// main: choose what to run
// ----------------------------------------------------------------------

// رسالة الاستخدام: أوامر البرنامج.
func usage() int {
	fmt.Fprintln(os.Stderr, `usage: onefile bench | selftest
       onefile daemon POLICY SOCKET [CAPACITY]     (POLICY: lru lfu lrfu 2q arc)
       onefile ctl SOCKET get KEY | set KEY VALUE | del KEY | stats | dump
       onefile load SOCKET PATTERN [N]
       onefile web [ADDR] [-page FILE]`)
	return 2
}

// نقطة البداية: أول كلمة بعد اسم البرنامج بتحدد المود: bench / selftest / daemon / ctl / load / web.
func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		os.Exit(usage())
	}
	switch args[0] {
	case "bench":
		bench()
	case "selftest":
		os.Exit(selftest())
	case "daemon":
		if len(args) < 3 {
			os.Exit(usage())
		}
		capacity := 16
		if len(args) > 3 {
			capacity, _ = strconv.Atoi(args[3])
		}
		c, err := newCache(capacity, args[1])
		if err == nil {
			err = serve(args[2], c)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "cached:", err)
			os.Exit(1)
		}
	case "ctl":
		if len(args) < 3 {
			os.Exit(usage())
		}
		os.Exit(ctl(args[1], args[2:]))
	case "load":
		if len(args) < 3 || !contains(patterns, args[2]) {
			os.Exit(usage())
		}
		n := 1000
		if len(args) > 3 {
			n, _ = strconv.Atoi(args[3])
		}
		os.Exit(load(args[1], args[2], n))
	// المود اللي بيشغّل الموقع: بنبني الجسر، نشغّل الساعة في goroutine، ونفتح سيرفر HTTP.
	case "web":
		addr, page := "127.0.0.1:8081", ""
		for i := 1; i < len(args); i++ {
			if args[i] == "-page" && i+1 < len(args) {
				page = args[i+1]
				i++
			} else {
				addr = args[i]
			}
		}
		b := newBridge(findPage(page))
		go b.loop()
		fmt.Printf("lab: http://%s/\n", addr)
		if err := http.ListenAndServe(addr, b.handler()); err != nil {
			fmt.Fprintln(os.Stderr, "web:", err)
			os.Exit(1)
		}
	default:
		os.Exit(usage())
	}
}
