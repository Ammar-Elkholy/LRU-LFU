//! The same request stream on every machine: a xorshift64 random number
//! generator plus four key patterns. Bit-for-bit port of src/workload.c.

/// The shape of the request stream.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Pattern {
    Uniform,
    Zipf,
    Scan,
    Shift,
}

const NAMES: [&str; 4] = ["uniform", "zipf", "scan", "shift"];

impl Pattern {
    pub fn name(self) -> &'static str {
        NAMES[self as usize]
    }

    /// Find a pattern by name.
    pub fn from_name(name: &str) -> Option<Pattern> {
        match name {
            "uniform" => Some(Pattern::Uniform),
            "zipf" => Some(Pattern::Zipf),
            "scan" => Some(Pattern::Scan),
            "shift" => Some(Pattern::Shift),
            _ => None,
        }
    }
}

/// Gives out key numbers 0..keys-1.
pub struct Workload {
    pattern: Pattern,
    keys: usize,
    shift_every: usize,
    made: usize,
    rng: u64,             // xorshift64 state: same seed -> same numbers, on every machine
    cumulative: Vec<f64>, // zipf running totals, see zipf_pick
}

impl Workload {
    /// Make a workload. `keys` must be at least 1 (otherwise None).
    pub fn new(pattern: Pattern, keys: usize, seed: u64, shift_every: usize) -> Option<Workload> {
        if keys < 1 {
            return None;
        }
        let mut cumulative = Vec::with_capacity(keys);
        let mut total = 0.0_f64;
        for i in 0..keys {
            total += 1.0 / (i + 1) as f64;
            cumulative.push(total);
        }
        Some(Workload {
            pattern,
            keys,
            shift_every: shift_every.max(1),
            made: 0,
            rng: if seed == 0 { 1 } else { seed }, // xorshift must not start at 0
            cumulative,
        })
    }

    /// The small random number generator (xorshift64).
    fn next_random(&mut self) -> u64 {
        let mut x = self.rng;
        x ^= x << 13;
        x ^= x >> 7;
        x ^= x << 17;
        self.rng = x;
        x
    }

    /// A uniform number in [0, 1).
    fn unit(&mut self) -> f64 {
        (self.next_random() >> 11) as f64 / 9007199254740992.0
    }

    /// Zipf: key i is chosen with weight 1/(i+1). Binary search on the running totals.
    fn zipf_pick(&mut self) -> usize {
        let target = self.unit() * self.cumulative[self.keys - 1];
        let (mut lo, mut hi) = (0, self.keys - 1);
        while lo < hi {
            // first index whose total >= target
            let mid = (lo + hi) / 2;
            if self.cumulative[mid] >= target {
                hi = mid;
            } else {
                lo = mid + 1;
            }
        }
        lo
    }

    /// The next key number.
    pub fn next_key(&mut self) -> usize {
        let n = self.made;
        self.made += 1;
        match self.pattern {
            Pattern::Uniform => (self.next_random() % self.keys as u64) as usize,
            Pattern::Scan => n % self.keys,
            Pattern::Shift => {
                let key = self.zipf_pick();
                if (n / self.shift_every) % 2 == 1 {
                    // odd phase: the hot keys have moved
                    (key + self.keys / 2) % self.keys
                } else {
                    key
                }
            }
            Pattern::Zipf => self.zipf_pick(),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::path::PathBuf;

    /// Find c/main/tests/workload_ref.txt. `make -C rust/main test` runs from rust/main, so
    /// "../../c/main" is first; the others cover running from the project root or
    /// under cargo (CARGO_MANIFEST_DIR is read at run time, not compile time).
    fn fixture_path() -> PathBuf {
        let mut tries = vec![
            PathBuf::from("../../c/main/tests/workload_ref.txt"),
            PathBuf::from("c/main/tests/workload_ref.txt"),
        ];
        if let Ok(dir) = std::env::var("CARGO_MANIFEST_DIR") {
            tries.push(PathBuf::from(dir).join("../../c/main/tests/workload_ref.txt"));
        }
        for p in &tries {
            if p.exists() {
                return p.clone();
            }
        }
        panic!("c/main/tests/workload_ref.txt not found (run from rust/main or the repo root)");
    }

    /// Reproduces c/main/tests/workload_ref.txt (made by the C code) exactly.
    // @snippet fixture
    #[test]
    fn fixture_matches_c_reference() {
        let data = std::fs::read_to_string(fixture_path()).unwrap();
        let lines: Vec<&str> = data.trim().lines().collect();
        assert_eq!(lines.len(), 4);
        for line in lines {
            let name = line.split(':').next().unwrap();
            let pattern = Pattern::from_name(name).expect("unknown pattern in fixture");
            let mut w = Workload::new(pattern, 60, 42, 20).unwrap();
            let got: Vec<String> = (0..100).map(|_| w.next_key().to_string()).collect();
            let want = format!("{}: {}", name, got.join(" "));
            assert_eq!(line, want, "{name} differs");
        }
    }
    // @end

    #[test]
    fn names_and_edges() {
        assert_eq!(Pattern::from_name("zipf"), Some(Pattern::Zipf));
        assert_eq!(Pattern::from_name("bogus"), None);
        assert_eq!(Pattern::Shift.name(), "shift");
        assert!(Workload::new(Pattern::Zipf, 0, 1, 1).is_none());
        // seed 0 must not get stuck at 0
        let mut w = Workload::new(Pattern::Uniform, 10, 0, 1).unwrap();
        assert!((0..50).any(|_| w.next_key() != 0));
    }

    #[test]
    fn scan_wraps_around() {
        let mut w = Workload::new(Pattern::Scan, 3, 1, 10).unwrap();
        let got: Vec<usize> = (0..5).map(|_| w.next_key()).collect();
        assert_eq!(got, [0, 1, 2, 0, 1]);
    }

    #[test]
    fn same_seed_same_sequence() {
        let mut a = Workload::new(Pattern::Zipf, 50, 7, 10).unwrap();
        let mut b = Workload::new(Pattern::Zipf, 50, 7, 10).unwrap();
        let mut c = Workload::new(Pattern::Zipf, 50, 8, 10).unwrap();
        let mut differs = false;
        for _ in 0..100 {
            let (x, y, z) = (a.next_key(), b.next_key(), c.next_key());
            assert_eq!(x, y);
            assert!(x < 50);
            differs |= x != z;
        }
        assert!(differs);
    }

    fn hottest(w: &mut Workload, keys: usize, n: usize) -> (usize, Vec<usize>) {
        let mut counts = vec![0; keys];
        for _ in 0..n {
            counts[w.next_key()] += 1;
        }
        let best = (0..keys).fold(0, |b, k| if counts[k] > counts[b] { k } else { b });
        (best, counts)
    }

    #[test]
    fn zipf_is_skewed_and_uniform_is_flat() {
        let mut w = Workload::new(Pattern::Zipf, 20, 3, 10).unwrap();
        let (best, counts) = hottest(&mut w, 20, 5000);
        assert!(best == 0 && counts[0] > 3 * counts[19]);

        let mut w = Workload::new(Pattern::Uniform, 20, 3, 10).unwrap();
        let (_, counts) = hottest(&mut w, 20, 5000);
        assert!(counts.iter().all(|&c| c > 150 && c < 350)); // expected 250 each
    }

    #[test]
    fn shift_moves_the_hot_key() {
        let mut w = Workload::new(Pattern::Shift, 20, 3, 2000).unwrap();
        assert_eq!(hottest(&mut w, 20, 2000).0, 0);
        assert_eq!(hottest(&mut w, 20, 2000).0, 10);
    }
}
