// lru_lfu.rs - LRU and LFU caching in ONE file, to read and discuss top to bottom.
//
//   rustc --edition 2021 -o lru_lfu_rs study/lru_lfu.rs && ./lru_lfu_rs
//
// A cache is a small, fast store in front of a slow source. It holds only
// `capacity` items. When it is FULL and a new item arrives, one old item must
// be EVICTED (thrown out). The eviction policy decides which one:
//
//   LRU  Least Recently Used     the item nobody touched for the longest time
//   LFU  Least Frequently Used   the item used the fewest times
//                                (tie: the one that has waited longest)
//
// THE ONE IDEA THIS FILE IS BUILT ON
// Keep every item in "buckets". A bucket holds the items that have been used
// the same number of times, ordered newest -> oldest:
//
//   lowest -> [used 1x: D C] <-> [used 2x: A] <-> [used 5x: B] ...
//
// The victim is ALWAYS the oldest item of the lowest bucket. Both policies
// differ in one line only: what happens to an item when it is used.
//   LRU: it goes to the front (newest) of the SAME bucket.   (one bucket total)
//   LFU: it moves to the NEXT bucket (used n -> n+1 times).
// Every step only moves a few links, so each operation is O(1).
//
// RUST NOTE: the C file links entries with pointers. Here every entry and
// every bucket lives in a Vec (an "arena") and links are plain indices into
// that Vec. A removed slot goes on a free list and is reused later. This is
// the same linked-list code, with `Option<usize>` where C had a pointer
// that may be NULL, and no unsafe code.
//
// Parts of this file:  1. data structures   2. buckets   3. hash table lookup
//                      4. the cache API     5. demo + self-test (main)

/* ---------------------------------------------------------------- 1. data */

#[derive(Clone, Copy, PartialEq)]
enum Policy {
    Lru,
    Lfu,
}

struct Entry {
    key: String,
    value: String,
    chain: Option<usize>, // next entry in the same hash slot
    bucket: usize,        // the bucket this entry is in
    newer: Option<usize>, // neighbours inside that bucket
    older: Option<usize>,
}

struct Bucket {
    freq: u32, // how many times its entries were used
    newest: Option<usize>,
    oldest: Option<usize>,
    lower: Option<usize>, // neighbouring buckets, sorted by freq
    higher: Option<usize>,
}

struct Cache {
    policy: Policy,
    capacity: usize,
    size: usize,
    slots: Vec<Option<usize>>, // hash table: the first entry of each chain
    nslots: usize,             // fixed: 2 x capacity, so chains stay short
    lowest: Option<usize>,     // bucket with the smallest freq
    hits: u64,
    misses: u64,
    evictions: u64,
    // The arenas: all entries and buckets live here, links are indices.
    entries: Vec<Entry>,
    free_entries: Vec<usize>, // slots in `entries` that are not in use
    buckets: Vec<Bucket>,
    free_buckets: Vec<usize>,
}

/* ---------------------------------------------------------------- 2. buckets */

impl Cache {
    /// Put e at the front (newest end) of bucket b.
    fn bucket_push(&mut self, b: usize, e: usize) {
        let old_newest = self.buckets[b].newest;
        self.entries[e].bucket = b;
        self.entries[e].newer = None;
        self.entries[e].older = old_newest;
        match old_newest {
            Some(n) => self.entries[n].newer = Some(e),
            None => self.buckets[b].oldest = Some(e),
        }
        self.buckets[b].newest = Some(e);
    }

    /// Take e out of its bucket.
    fn entry_unlink(&mut self, e: usize) {
        let b = self.entries[e].bucket;
        let (newer, older) = (self.entries[e].newer, self.entries[e].older);
        match newer {
            Some(n) => self.entries[n].older = older,
            None => self.buckets[b].newest = older,
        }
        match older {
            Some(o) => self.entries[o].newer = newer,
            None => self.buckets[b].oldest = newer,
        }
    }

    /// Remove a bucket that has become empty (no entries left).
    fn bucket_drop_if_empty(&mut self, b: usize) {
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
        self.free_buckets.push(b); // C calls free(b): here the slot is reused later
    }

    /// The bucket for `freq` that sits right after `after` (None = at the
    /// bottom). It is created if it does not exist yet.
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

        let fresh = Bucket {
            freq,
            newest: None,
            oldest: None,
            lower: after,
            higher: next,
        };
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

    /// An entry was just used. THIS is where LRU and LFU differ.
    fn touch(&mut self, e: usize) {
        let old = self.entries[e].bucket;
        let mut dest = old; // LRU: stay in the same bucket ...
        if self.policy == Policy::Lfu {
            let next_freq = self.buckets[old].freq + 1;
            dest = self.bucket_after(Some(old), next_freq); // LFU: move up one bucket
        }
        self.entry_unlink(e);
        self.bucket_push(dest, e); // ... at the newest end
        if dest != old {
            self.bucket_drop_if_empty(old);
        }
    }

    /* ------------------------------------------------------------ 3. hash table */

    /// djb2 string hash, then "which slot".
    fn slot_of(&self, key: &str) -> usize {
        let mut h: usize = 5381;
        for byte in key.bytes() {
            h = h.wrapping_mul(33).wrapping_add(byte as usize);
        }
        h % self.nslots
    }

    fn find(&self, key: &str) -> Option<usize> {
        let mut cur = self.slots[self.slot_of(key)];
        while let Some(e) = cur {
            if self.entries[e].key == key {
                return Some(e);
            }
            cur = self.entries[e].chain;
        }
        None
    }

    /// Remove e from the hash table, its bucket, and memory.
    fn destroy_entry(&mut self, e: usize) {
        // Cut e out of its hash chain.
        let slot = self.slot_of(&self.entries[e].key);
        let after_e = self.entries[e].chain;
        if self.slots[slot] == Some(e) {
            self.slots[slot] = after_e;
        } else {
            let mut prev = self.slots[slot];
            while let Some(p) = prev {
                if self.entries[p].chain == Some(e) {
                    self.entries[p].chain = after_e;
                    break;
                }
                prev = self.entries[p].chain;
            }
        }

        let b = self.entries[e].bucket;
        self.entry_unlink(e);
        self.bucket_drop_if_empty(b);
        self.entries[e].key = String::new(); // C calls free(): drop the text
        self.entries[e].value = String::new();
        self.free_entries.push(e);
        self.size -= 1;
    }

    /* ------------------------------------------------------------ 4. the cache API */

    fn new(capacity: usize, policy: Policy) -> Option<Cache> {
        if capacity == 0 {
            return None;
        }
        Some(Cache {
            policy,
            capacity,
            size: 0,
            slots: vec![None; capacity * 2],
            nslots: capacity * 2,
            lowest: None,
            hits: 0,
            misses: 0,
            evictions: 0,
            entries: Vec::new(),
            free_entries: Vec::new(),
            buckets: Vec::new(),
            free_buckets: Vec::new(),
        })
    }

    /// The key that would be evicted next, or None if the cache is empty.
    fn victim(&self) -> Option<&str> {
        let oldest = self.buckets[self.lowest?].oldest?;
        Some(&self.entries[oldest].key)
    }

    /// Read a key. Returns its value, or None on a miss. A hit counts as a use.
    fn get(&mut self, key: &str) -> Option<&str> {
        let Some(e) = self.find(key) else {
            self.misses += 1;
            return None;
        };
        self.hits += 1;
        self.touch(e);
        Some(&self.entries[e].value)
    }

    /// Store a key. A new key on a full cache evicts the victim first.
    /// An existing key gets its value replaced and counts as a use.
    fn set(&mut self, key: &str, value: &str) {
        if let Some(e) = self.find(key) {
            // update
            self.entries[e].value = value.to_string();
            self.touch(e);
            return;
        }

        if self.size == self.capacity {
            // full: evict the victim
            if let Some(victim) = self.lowest.and_then(|b| self.buckets[b].oldest) {
                self.destroy_entry(victim);
                self.evictions += 1;
            }
        }

        let first = self.bucket_after(None, 1); // a new key has been used once
        let fresh = Entry {
            key: key.to_string(),
            value: value.to_string(),
            chain: None,
            bucket: first,
            newer: None,
            older: None,
        };
        let e = match self.free_entries.pop() {
            Some(i) => {
                self.entries[i] = fresh;
                i
            }
            None => {
                self.entries.push(fresh);
                self.entries.len() - 1
            }
        };
        self.bucket_push(first, e);
        let slot = self.slot_of(key);
        self.entries[e].chain = self.slots[slot];
        self.slots[slot] = Some(e);
        self.size += 1;
    }

    /// Remove a key. Returns true if it was there, false if not.
    fn delete(&mut self, key: &str) -> bool {
        match self.find(key) {
            Some(e) => {
                self.destroy_entry(e);
                true
            }
            None => false,
        }
    }

    /// Print "[A x2] [B x1] ..." with the next victim first.
    fn print(&self) {
        let mut b = self.lowest;
        while let Some(bi) = b {
            let mut e = self.buckets[bi].oldest;
            while let Some(ei) = e {
                if self.policy == Policy::Lfu {
                    print!(" [{} x{}]", self.entries[ei].key, self.buckets[bi].freq);
                } else {
                    print!(" [{}]", self.entries[ei].key);
                }
                e = self.entries[ei].newer;
            }
            b = self.buckets[bi].higher;
        }
        println!();
    }
}

/* ---------------------------------------------------------------- 5. demo + self-test */

/// One request, the way a real program uses a cache: ask the cache,
/// and on a miss fetch from the slow source and store the result.
fn request(c: &mut Cache, key: &str) {
    print!("  GET {:<2} ", key);
    if c.get(key).is_some() {
        print!("HIT   ");
    } else {
        if c.size == c.capacity {
            print!("MISS  evict {:<2} ", c.victim().unwrap_or(""));
        } else {
            print!("MISS  ");
        }
        c.set(key, "value-from-slow-source");
    }
    c.print();
}

fn main() {
    // The same requests on both policies. Capacity 3.
    // A is used twice, then B and C once, then a NEW key D forces an eviction.
    let requests = ["A", "A", "B", "C", "D", "A"];
    let names = ["LRU", "LFU"];
    let policies = [Policy::Lru, Policy::Lfu];
    let mut caches: Vec<Cache> = Vec::new();

    for p in 0..2 {
        println!("{} (capacity 3)   [next victim first]", names[p]);
        let mut cache = Cache::new(3, policies[p]).unwrap();
        for key in requests {
            request(&mut cache, key);
        }
        println!(
            "  hits {}, misses {}, evictions {}\n",
            cache.hits, cache.misses, cache.evictions
        );
        caches.push(cache);
    }
    print!(
        "When D arrived, LRU threw out A (A was used longest ago),\n\
         but LFU threw out B (A had been used twice, B only once).\n\
         So the last request for A is a miss for LRU and a hit for LFU.\n\n"
    );

    // Self-test: check the story above and the edge cases.
    assert!(caches[0].hits == 1 && caches[0].misses == 5); // LRU
    assert!(caches[1].hits == 2 && caches[1].misses == 4); // LFU
    drop(caches);

    let mut c = Cache::new(2, Policy::Lru).unwrap(); // update does not evict
    c.set("a", "1");
    c.set("b", "2");
    c.set("a", "one"); // a is now the newest
    assert!(c.get("a") == Some("one") && c.evictions == 0);
    c.set("c", "3"); // evicts b, not a
    assert!(c.get("b").is_none() && c.get("a").is_some());
    assert!(c.delete("a") && !c.delete("a"));
    assert!(c.size == 1 && c.victim() == Some("c"));

    let mut c = Cache::new(1, Policy::Lfu).unwrap(); // capacity 1 always replaces
    c.set("x", "1");
    c.set("y", "2");
    assert!(c.get("x").is_none() && c.get("y").is_some() && c.evictions == 1);

    assert!(Cache::new(0, Policy::Lru).is_none()); // capacity 0 is refused
    println!("self-test: OK");
}
