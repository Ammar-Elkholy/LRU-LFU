//! The daemon's LRU/LFU cache. Same bucket design as study/lru_lfu.c (and
//! study/lru_lfu.rs): entries sit in buckets by use count, and the victim is
//! always the oldest entry of the lowest bucket. A HashMap finds a key.
//!
//! Nodes and buckets live in two Vecs (arenas); links between them are
//! `usize` indices, and freed slots go on a free list. No pointers, no
//! Rc/RefCell, no unsafe.
//!
//! A Cache is NOT safe for concurrent use: the server must serialize calls
//! (for example behind a Mutex).

use std::collections::HashMap;

/// What just happened inside the cache.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum EventType {
    Hit,
    Miss,
    Insert,
    Update,
    Evict,
    Delete,
}

impl EventType {
    /// The word used on the wire: hit, miss, insert, update, evict, delete.
    pub fn as_str(self) -> &'static str {
        match self {
            EventType::Hit => "hit",
            EventType::Miss => "miss",
            EventType::Insert => "insert",
            EventType::Update => "update",
            EventType::Evict => "evict",
            EventType::Delete => "delete",
        }
    }
}

/// What happened, counted. Only `get` counts hits and misses.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct Stats {
    pub hits: u64,
    pub misses: u64,
    pub evictions: u64,
}

/// One line of `dump`. `freq` is 0 under LRU.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Entry {
    pub key: String,
    pub freq: u32,
}

/// Told about every event. Evict is announced BEFORE the victim is removed.
pub type Listener = Box<dyn FnMut(EventType, &str) + Send>;

// @snippet arena_nodes
struct Node {
    key: String,
    value: String,
    bucket: usize,        // the bucket this node is in
    newer: Option<usize>, // neighbours inside that bucket
    older: Option<usize>,
}

struct Bucket {
    freq: u32,
    newest: Option<usize>,
    oldest: Option<usize>,
    lower: Option<usize>, // neighbouring buckets, sorted by freq
    higher: Option<usize>,
}
// @end

/// Holds at most `capacity` entries.
// @snippet arena_cache
pub struct Cache {
    lfu: bool,
    capacity: usize,
    items: HashMap<String, usize>, // key -> index into `nodes`
    nodes: Vec<Node>,
    free_nodes: Vec<usize>,
    buckets: Vec<Bucket>,
    free_buckets: Vec<usize>,
    lowest: Option<usize>, // bucket with the smallest freq
    stats: Stats,
    listener: Option<Listener>,
}
// @end

impl Cache {
    /// Make a cache. `policy` is "lru" or "lfu".
    pub fn new(capacity: usize, policy: &str) -> Result<Cache, String> {
        if capacity < 1 {
            return Err("capacity must be at least 1".to_string());
        }
        if policy != "lru" && policy != "lfu" {
            return Err(format!("unknown policy {policy:?} (use lru or lfu)"));
        }
        Ok(Cache {
            lfu: policy == "lfu",
            capacity,
            items: HashMap::new(),
            nodes: Vec::new(),
            free_nodes: Vec::new(),
            buckets: Vec::new(),
            free_buckets: Vec::new(),
            lowest: None,
            stats: Stats::default(),
            listener: None,
        })
    }

    /// Register a function that is told about every event.
    pub fn set_listener(&mut self, listener: Listener) {
        self.listener = Some(listener);
    }

    fn emit(&mut self, ev: EventType, key: &str) {
        if let Some(f) = self.listener.as_mut() {
            f(ev, key);
        }
    }

    // ------------------------------------------------------------ buckets

    /// Put node n at the front (newest end) of bucket b.
    fn push(&mut self, b: usize, n: usize) {
        let old_newest = self.buckets[b].newest;
        self.nodes[n].bucket = b;
        self.nodes[n].newer = None;
        self.nodes[n].older = old_newest;
        match old_newest {
            Some(o) => self.nodes[o].newer = Some(n),
            None => self.buckets[b].oldest = Some(n),
        }
        self.buckets[b].newest = Some(n);
    }

    /// Take node n out of its bucket.
    fn unlink(&mut self, n: usize) {
        let b = self.nodes[n].bucket;
        let (newer, older) = (self.nodes[n].newer, self.nodes[n].older);
        match newer {
            Some(x) => self.nodes[x].older = older,
            None => self.buckets[b].newest = older,
        }
        match older {
            Some(x) => self.nodes[x].newer = newer,
            None => self.buckets[b].oldest = newer,
        }
    }

    /// Remove a bucket that has no nodes left.
    fn drop_if_empty(&mut self, b: usize) {
        if self.buckets[b].newest.is_some() {
            return;
        }
        let (lower, higher) = (self.buckets[b].lower, self.buckets[b].higher);
        match lower {
            Some(l) => self.buckets[l].higher = higher,
            None => self.lowest = higher,
        }
        if let Some(h) = higher {
            self.buckets[h].lower = lower;
        }
        self.free_buckets.push(b);
    }

    /// The bucket for `freq` that sits right after `after` (None = at the
    /// bottom), created if needed.
    fn bucket_after(&mut self, after: Option<usize>, freq: u32) -> usize {
        let next = match after {
            Some(a) => self.buckets[a].higher,
            None => self.lowest,
        };
        if let Some(n) = next {
            if self.buckets[n].freq == freq {
                return n;
            }
        }
        let fresh = Bucket { freq, newest: None, oldest: None, lower: after, higher: next };
        let b = match self.free_buckets.pop() {
            Some(i) => {
                self.buckets[i] = fresh;
                i
            }
            None => {
                self.buckets.push(fresh);
                self.buckets.len() - 1
            }
        };
        if let Some(n) = next {
            self.buckets[n].lower = Some(b);
        }
        match after {
            Some(a) => self.buckets[a].higher = Some(b),
            None => self.lowest = Some(b),
        }
        b
    }

    // @snippet touch
    /// A node was just used. This is the one place LRU and LFU differ.
    fn touch(&mut self, n: usize) {
        let old = self.nodes[n].bucket;
        let mut dest = old; // LRU: stay in the same bucket ...
        if self.lfu {
            let next_freq = self.buckets[old].freq + 1;
            dest = self.bucket_after(Some(old), next_freq); // LFU: move up one bucket
        }
        self.unlink(n);
        self.push(dest, n); // ... at the newest end
        if dest != old {
            self.drop_if_empty(old);
        }
    }
    // @end

    /// Take node n out of the cache completely.
    fn remove(&mut self, n: usize) {
        let b = self.nodes[n].bucket;
        self.unlink(n);
        self.drop_if_empty(b);
        let key = std::mem::take(&mut self.nodes[n].key);
        self.nodes[n].value = String::new();
        self.items.remove(&key);
        self.free_nodes.push(n);
    }

    /// The node that would be evicted next.
    fn victim_node(&self) -> Option<usize> {
        self.buckets[self.lowest?].oldest
    }

    // ------------------------------------------------------------ API

    /// Read a key. A hit counts as a use.
    pub fn get(&mut self, key: &str) -> Option<String> {
        let Some(&n) = self.items.get(key) else {
            self.stats.misses += 1;
            self.emit(EventType::Miss, key);
            return None;
        };
        self.stats.hits += 1;
        self.touch(n);
        self.emit(EventType::Hit, key);
        Some(self.nodes[n].value.clone())
    }

    /// Store a key. An existing key gets a new value and counts as a use
    /// (it never evicts). A new key on a full cache evicts the victim first.
    pub fn set(&mut self, key: &str, value: &str) {
        if let Some(&n) = self.items.get(key) {
            self.nodes[n].value = value.to_string();
            self.touch(n);
            self.emit(EventType::Update, key);
            return;
        }
        if self.items.len() >= self.capacity {
            if let Some(v) = self.victim_node() {
                let victim_key = self.nodes[v].key.clone();
                self.emit(EventType::Evict, &victim_key); // announce while the victim is still in
                self.remove(v);
                self.stats.evictions += 1;
            }
        }
        let first = self.bucket_after(None, 1); // a new key has been used once
        let node = Node {
            key: key.to_string(),
            value: value.to_string(),
            bucket: first,
            newer: None,
            older: None,
        };
        // @snippet slot_reuse
        let n = match self.free_nodes.pop() {
            Some(i) => {
                self.nodes[i] = node;
                i
            }
            None => {
                self.nodes.push(node);
                self.nodes.len() - 1
            }
        };
        // @end
        self.push(first, n);
        self.items.insert(key.to_string(), n);
        self.emit(EventType::Insert, key);
    }

    /// Remove a key. Returns whether the key was there.
    pub fn delete(&mut self, key: &str) -> bool {
        let Some(&n) = self.items.get(key) else {
            return false;
        };
        self.remove(n);
        self.emit(EventType::Delete, key);
        true
    }

    /// The key that would be evicted next, or None if the cache is empty.
    pub fn victim(&self) -> Option<&str> {
        Some(&self.nodes[self.victim_node()?].key)
    }

    pub fn stats(&self) -> Stats {
        self.stats
    }

    pub fn size(&self) -> usize {
        self.items.len()
    }

    pub fn capacity(&self) -> usize {
        self.capacity
    }

    /// "lru" or "lfu".
    pub fn policy_name(&self) -> &'static str {
        if self.lfu {
            "lfu"
        } else {
            "lru"
        }
    }

    /// The entries with the next victim first. `freq` is 0 under LRU.
    pub fn dump(&self) -> Vec<Entry> {
        let mut out = Vec::with_capacity(self.items.len());
        let mut b = self.lowest;
        while let Some(bi) = b {
            let freq = if self.lfu { self.buckets[bi].freq } else { 0 };
            let mut n = self.buckets[bi].oldest;
            while let Some(ni) = n {
                out.push(Entry { key: self.nodes[ni].key.clone(), freq });
                n = self.nodes[ni].newer;
            }
            b = self.buckets[bi].higher;
        }
        out
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::{Arc, Mutex};

    fn new(capacity: usize, policy: &str) -> Cache {
        Cache::new(capacity, policy).unwrap()
    }

    #[test]
    fn new_rejects_bad_args() {
        assert!(Cache::new(0, "lru").is_err());
        assert!(Cache::new(4, "nope").is_err());
    }

    /// 'A A B C D A' at capacity 3: LRU gets 1 hit, LFU gets 2.
    #[test]
    fn policies_differ() {
        for (policy, want_hits) in [("lru", 1), ("lfu", 2)] {
            let mut c = new(3, policy);
            for k in "A A B C D A".split(' ') {
                if c.get(k).is_none() {
                    c.set(k, "v");
                }
            }
            let s = c.stats();
            assert_eq!((s.hits, s.misses), (want_hits, 6 - want_hits), "{policy}");
        }
    }

    #[test]
    fn update_never_evicts() {
        let mut c = new(2, "lru");
        c.set("a", "1");
        c.set("b", "2");
        c.set("a", "one"); // a is now the newest
        assert_eq!(c.get("a").as_deref(), Some("one"));
        assert_eq!(c.stats().evictions, 0);
        c.set("c", "3"); // evicts b, not a
        assert!(c.get("b").is_none());
        assert!(c.get("a").is_some());
    }

    #[test]
    fn capacity_one_lfu() {
        let mut c = new(1, "lfu");
        c.set("x", "1");
        c.set("y", "2");
        assert!(c.get("x").is_none());
        assert!(c.get("y").is_some());
        assert_eq!(c.stats().evictions, 1);
    }

    #[test]
    fn delete_twice() {
        let mut c = new(3, "lru");
        c.set("a", "1");
        assert!(c.delete("a"));
        assert!(!c.delete("a"));
        assert_eq!(c.size(), 0);
        assert_eq!(c.victim(), None);
    }

    #[test]
    fn event_order() {
        let mut c = new(2, "lru");
        let log = Arc::new(Mutex::new(Vec::new()));
        let sink = Arc::clone(&log);
        c.set_listener(Box::new(move |ev, key| {
            sink.lock().unwrap().push(format!("{}:{}", ev.as_str(), key));
        }));
        c.get("a");
        c.set("a", "1");
        c.set("b", "2");
        c.get("a");
        c.set("c", "3"); // full: evict b, then insert c
        c.set("a", "new");
        c.delete("a");
        let want = "miss:a insert:a insert:b hit:a evict:b insert:c update:a delete:a";
        assert_eq!(log.lock().unwrap().join(" "), want);
    }

    #[test]
    fn dump_victim_first() {
        let e = |key: &str, freq| Entry { key: key.to_string(), freq };

        let mut c = new(3, "lfu");
        for k in ["a", "b", "c"] {
            c.set(k, "v");
        }
        c.get("a");
        c.get("a");
        c.get("b");
        assert_eq!(c.dump(), [e("c", 1), e("b", 2), e("a", 3)]);
        assert_eq!(c.victim(), Some("c"));

        let mut l = new(3, "lru");
        for k in ["a", "b", "c"] {
            l.set(k, "v");
        }
        l.get("a");
        assert_eq!(l.dump(), [e("b", 0), e("c", 0), e("a", 0)]);
        assert_eq!((l.policy_name(), l.capacity()), ("lru", 3));
        assert_eq!(c.policy_name(), "lfu");
    }

    /// Slots freed by eviction and delete are reused; the structure stays sound.
    #[test]
    fn arena_slots_are_reused() {
        let mut c = new(3, "lfu");
        for i in 0..200 {
            let k = format!("k{}", i % 7);
            if c.get(&k).is_none() {
                c.set(&k, "v");
            }
            if i % 5 == 0 {
                c.delete(&format!("k{}", (i + 3) % 7));
            }
            assert!(c.size() <= 3);
            assert_eq!(c.dump().len(), c.size());
        }
        assert!(c.nodes.len() <= 4 && c.buckets.len() <= 8);
    }
}
