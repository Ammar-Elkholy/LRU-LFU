//! The bridge: a protocol client that drives two cache daemons (LRU and LFU)
//! with one workload. Same behaviour as go/weblab/bridge.go.
//!
//! All shared state lives in `Inner`, behind one mutex in `Bridge`. Threads:
//!   driver    sends one workload request per interval while running
//!   ticker    broadcasts the full state to SSE listeners every 500 ms
//!   listener  one per daemon connection: reads "EVT type key" lines

use super::json::{self, Json};
use crate::cache::Cache;
use crate::server::Server;
use crate::workload::{Pattern, Workload};
use std::io::{BufRead, BufReader, Write};
use std::os::unix::fs::DirBuilderExt;
use std::os::unix::net::UnixStream;
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::mpsc::{sync_channel, Receiver, SyncSender, TrySendError};
use std::sync::{Arc, Condvar, Mutex, MutexGuard};
use std::thread::JoinHandle;
use std::time::{Duration, Instant};

const DEFAULT_SEED: u64 = 42;
const SHIFT_EVERY: usize = 100; // requests per phase of the "shift" pattern
const IO_TIMEOUT: Duration = Duration::from_secs(2);
const TICK: Duration = Duration::from_millis(500);
const SUB_QUEUE: usize = 256; // events a slow SSE client may fall behind by

/// How to build a Bridge.
#[derive(Clone, Debug)]
pub struct Options {
    pub lru_socket: String, // both sockets empty = spawn in-process daemons
    pub lfu_socket: String,
    pub capacity: usize, // spawn mode only
    pub keys: usize,
    pub rate: f64,
    pub pattern: String,
    pub seed: u64,           // 0 = the default (42)
    pub index: &'static str, // served at GET /
}

/// A rejected request: the HTTP status and the message for the JSON body.
#[derive(Debug, PartialEq)]
pub struct ConfigError {
    pub status: u16,
    pub msg: String,
}

fn bad(msg: &str) -> ConfigError {
    ConfigError { status: 400, msg: msg.to_string() }
}

/// Take a lock even if another thread panicked while holding it: one bad
/// connection must not take the whole bridge down.
fn lock<T>(m: &Mutex<T>) -> MutexGuard<'_, T> {
    m.lock().unwrap_or_else(|e| e.into_inner())
}

// ------------------------------------------------------------ one daemon

/// A daemon started inside this process (spawn mode).
struct Daemon {
    stop: Arc<AtomicBool>,
    thread: JoinHandle<()>,
}

/// The newest event on one side, shown as "last" in the state.
struct LastEvent {
    kind: String,
    key: String,
}

/// The bridge's view of one daemon: a command connection (request/reply) and
/// a subscribe connection (events only, owned by a listener thread).
struct Side {
    name: &'static str,
    path: String,
    cmd: Option<BufReader<UnixStream>>,
    sub: Option<UnixStream>, // a handle to the listener's socket, so we can close it
    dead: Arc<AtomicBool>,   // set when this side is replaced or closed
    base: [i64; 3],          // hits/misses/evictions at the last reset
    raw: [i64; 3],           // latest raw counters from the daemon
    hits: i64,
    misses: i64,
    evictions: i64,
    size: i64,
    capacity: i64,
    policy: String,
    dump: Vec<(String, i64)>,
    last: Option<LastEvent>,
    daemon: Option<Daemon>,
}

fn dial(path: &str) -> std::io::Result<UnixStream> {
    let s = UnixStream::connect(path)?;
    s.set_read_timeout(Some(IO_TIMEOUT))?;
    s.set_write_timeout(Some(IO_TIMEOUT))?;
    Ok(s)
}

impl Side {
    fn new(name: &'static str, path: String, daemon: Option<Daemon>) -> Side {
        Side {
            name,
            path,
            cmd: None,
            sub: None,
            dead: Arc::new(AtomicBool::new(false)),
            base: [0; 3],
            raw: [0; 3],
            hits: 0,
            misses: 0,
            evictions: 0,
            size: 0,
            capacity: 0,
            policy: String::new(),
            dump: Vec::new(),
            last: None,
            daemon,
        }
    }

    /// Send one line, read one reply line. A failed exchange drops the
    /// connection so the next call redials.
    fn call(&mut self, line: &str) -> Result<String, String> {
        if self.cmd.is_none() {
            let s = dial(&self.path).map_err(|e| e.to_string())?;
            self.cmd = Some(BufReader::new(s));
        }
        let r = self.cmd.as_mut().expect("just connected");
        let mut reply = String::new();
        let ok = r.get_mut().write_all(format!("{line}\n").as_bytes()).is_ok()
            && matches!(r.read_line(&mut reply), Ok(n) if n > 0);
        if !ok {
            self.cmd = None;
            return Err("connection to the daemon failed".to_string());
        }
        Ok(reply.trim_end_matches(['\r', '\n']).to_string())
    }

    /// Read STATS and DUMP into the fields above.
    fn refresh(&mut self) {
        if let Ok(r) = self.call("STATS") {
            self.parse_stats(&r);
        }
        if let Ok(r) = self.call("DUMP") {
            if !r.starts_with("ERR") {
                self.dump = parse_dump(&r);
            }
        }
    }

    /// "hits=N misses=N evictions=N size=S/C policy=P ..."
    fn parse_stats(&mut self, reply: &str) {
        let mut raw = [0i64; 3];
        for field in reply.split_whitespace() {
            let Some((k, v)) = field.split_once('=') else { continue };
            match k {
                "hits" => raw[0] = v.parse().unwrap_or(0),
                "misses" => raw[1] = v.parse().unwrap_or(0),
                "evictions" => raw[2] = v.parse().unwrap_or(0),
                "size" => {
                    let (a, b) = v.split_once('/').unwrap_or((v, ""));
                    self.size = a.parse().unwrap_or(0);
                    self.capacity = b.parse().unwrap_or(0);
                }
                "policy" => self.policy = v.to_string(),
                _ => {}
            }
        }
        // Report counters relative to the last reset (daemons cannot zero them).
        self.hits = raw[0] - self.base[0];
        self.misses = raw[1] - self.base[1];
        self.evictions = raw[2] - self.base[2];
        self.raw = raw;
    }

    fn to_json(&self) -> Json {
        let dump = self
            .dump
            .iter()
            .map(|(k, f)| Json::obj(vec![("key", Json::str(k)), ("freq", Json::num(*f as f64))]))
            .collect();
        let last = match &self.last {
            Some(e) => Json::obj(vec![("type", Json::str(&e.kind)), ("key", Json::str(&e.key))]),
            None => Json::Null,
        };
        Json::obj(vec![
            ("hits", Json::num(self.hits as f64)),
            ("misses", Json::num(self.misses as f64)),
            ("evictions", Json::num(self.evictions as f64)),
            ("size", Json::num(self.size as f64)),
            ("capacity", Json::num(self.capacity as f64)),
            ("policy", Json::str(&self.policy)),
            ("saved_ms", Json::num((self.hits * 50) as f64)), // a hit saves one 50 ms backend trip
            ("dump", Json::Arr(dump)),
            ("last", last),
        ])
    }

    /// Close the connections and ask a spawned daemon to stop. Returns its
    /// thread so the caller can join it later (the daemon notices within 500 ms).
    fn stop(&mut self) -> Option<JoinHandle<()>> {
        self.dead.store(true, Ordering::SeqCst);
        self.cmd = None;
        if let Some(s) = self.sub.take() {
            let _ = s.shutdown(std::net::Shutdown::Both); // wakes the listener
        }
        self.daemon.take().map(|d| {
            d.stop.store(true, Ordering::SeqCst);
            d.thread
        })
    }
}

/// "key3:0 key9:2" -> [("key3",0), ("key9",2)]
fn parse_dump(reply: &str) -> Vec<(String, i64)> {
    reply
        .split_whitespace()
        .filter_map(|f| {
            let i = f.rfind(':')?;
            Some((f[..i].to_string(), f[i + 1..].parse().unwrap_or(0)))
        })
        .collect()
}

// ------------------------------------------------------------ the bridge

struct Inner {
    spawn: bool,
    tmpdir: Option<PathBuf>,
    gen: u32, // spawn generation: makes socket names unique
    lru: Side,
    lfu: Side,
    running: bool,
    pattern: Pattern,
    keys: usize,
    rate: f64,
    capacity: usize, // wanted capacity (spawn mode)
    wl: Workload,
    sent: i64,
    seq: i64,
    last_step: Option<Instant>,
    subs: Vec<(u64, SyncSender<String>)>, // SSE listeners
    next_sub: u64,
    retired: Vec<JoinHandle<()>>, // stopped daemons, joined at close
}

pub struct Bridge {
    inner: Mutex<Inner>,
    wake: Condvar, // wakes the driver when the config changes
    closed: AtomicBool,
    seed: u64,
    pub index: &'static str,
    threads: Mutex<Vec<JoinHandle<()>>>,
}

/// An SSE listener's queue. Dropping it unregisters the listener.
pub struct Subscription {
    bridge: Arc<Bridge>,
    id: u64,
    pub rx: Receiver<String>,
}

impl Drop for Subscription {
    fn drop(&mut self) {
        lock(&self.bridge.inner).subs.retain(|(id, _)| *id != self.id);
    }
}

fn make_workload(p: Pattern, keys: usize, seed: u64) -> Workload {
    Workload::new(p, keys, seed, SHIFT_EVERY).expect("keys >= 1 is checked before")
}

/// Start one in-process daemon on `path` and return its handle.
fn start_daemon(path: &str, policy: &str, capacity: usize) -> Result<Daemon, String> {
    let cache = Cache::new(capacity, policy)?;
    let mut server = Server::new(path, cache)?;
    let stop = server.stop_flag();
    let thread = std::thread::spawn(move || server.run());
    Ok(Daemon { stop, thread })
}

/// Make a private temp directory (mode 0700). Under /tmp on purpose: socket
/// paths are limited to about 100 bytes and macOS temp dirs are long.
fn make_tmpdir() -> std::io::Result<PathBuf> {
    let mut last = None;
    for n in 0..20u32 {
        let nanos = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map(|d| d.subsec_nanos())
            .unwrap_or(0);
        let dir = PathBuf::from(format!("/tmp/weblab-{}-{}-{}", std::process::id(), nanos, n));
        match std::fs::DirBuilder::new().mode(0o700).create(&dir) {
            Ok(()) => return Ok(dir),
            Err(e) => last = Some(e),
        }
    }
    Err(last.expect("the loop ran"))
}

impl Bridge {
    /// Connect to (or spawn) the daemons and start the background threads.
    pub fn new(o: Options) -> Result<Arc<Bridge>, String> {
        let seed = if o.seed == 0 { DEFAULT_SEED } else { o.seed };
        let capacity = if o.capacity < 1 { 16 } else { o.capacity };
        let pattern = Pattern::from_name(&o.pattern).ok_or("bad pattern, keys or rate")?;
        if o.keys < 1 || !(o.rate > 0.0) || !o.rate.is_finite() {
            return Err("bad pattern, keys or rate".to_string());
        }
        let spawn = o.lru_socket.is_empty() && o.lfu_socket.is_empty();
        if o.lru_socket.is_empty() != o.lfu_socket.is_empty() {
            return Err("give both daemon sockets, or neither".to_string());
        }
        let tmpdir = if spawn {
            Some(make_tmpdir().map_err(|e| format!("cannot make a temp directory: {e}"))?)
        } else {
            None
        };
        // Placeholder sides; `connect` below fills in the real ones.
        let inner = Inner {
            spawn,
            tmpdir,
            gen: 0,
            lru: Side::new("lru", o.lru_socket.clone(), None),
            lfu: Side::new("lfu", o.lfu_socket.clone(), None),
            running: true,
            pattern,
            keys: o.keys,
            rate: o.rate,
            capacity,
            wl: make_workload(pattern, o.keys, seed),
            sent: 0,
            seq: 0,
            last_step: None,
            subs: Vec::new(),
            next_sub: 0,
            retired: Vec::new(),
        };
        let b = Arc::new(Bridge {
            inner: Mutex::new(inner),
            wake: Condvar::new(),
            closed: AtomicBool::new(false),
            seed,
            index: o.index,
            threads: Mutex::new(Vec::new()),
        });
        {
            let mut g = lock(&b.inner);
            match b.connect(&mut g) {
                Ok((l, f)) => {
                    g.lru = l;
                    g.lfu = f;
                }
                Err(e) => {
                    drop(g);
                    b.close();
                    return Err(e);
                }
            }
        }
        let (b1, b2) = (Arc::clone(&b), Arc::clone(&b));
        let mut t = lock(&b.threads);
        t.push(std::thread::spawn(move || b1.drive()));
        t.push(std::thread::spawn(move || b2.tick()));
        drop(t);
        Ok(b)
    }

    /// Build both sides (spawning daemons in spawn mode) and start their
    /// listener threads. On error nothing is left running.
    fn connect(self: &Arc<Self>, g: &mut Inner) -> Result<(Side, Side), String> {
        g.gen += 1;
        let (mut lp, mut fp) = (g.lru.path.clone(), g.lfu.path.clone());
        let (mut ld, mut fd) = (None, None);
        if g.spawn {
            let dir = g.tmpdir.clone().expect("spawn mode has a temp dir");
            lp = dir.join(format!("lru{}.sock", g.gen)).to_string_lossy().into_owned();
            fp = dir.join(format!("lfu{}.sock", g.gen)).to_string_lossy().into_owned();
            ld = Some(start_daemon(&lp, "lru", g.capacity)?);
            match start_daemon(&fp, "lfu", g.capacity) {
                Ok(d) => fd = Some(d),
                Err(e) => {
                    let d = ld.take().expect("just started");
                    d.stop.store(true, Ordering::SeqCst);
                    let _ = d.thread.join();
                    return Err(e);
                }
            }
        }
        let mut sides = [Side::new("lru", lp, ld), Side::new("lfu", fp, fd)];
        for s in sides.iter_mut() {
            if let Err(e) = s.call("STATS") {
                let msg = format!("cannot reach {} daemon at {}: {}", s.name, s.path, e);
                for t in sides.iter_mut() {
                    if let Some(h) = t.stop() {
                        let _ = h.join();
                    }
                }
                return Err(msg);
            }
        }
        let mut handles = lock(&self.threads);
        for s in sides.iter() {
            let (me, name, path, dead) = (Arc::clone(self), s.name, s.path.clone(), s.dead.clone());
            handles.push(std::thread::spawn(move || me.listen(name, path, dead)));
        }
        let [l, f] = sides;
        Ok((l, f))
    }

    /// Sleep up to `ms`, in small slices. False = the bridge or side was stopped.
    fn nap(&self, ms: u64, dead: &AtomicBool) -> bool {
        let end = Instant::now() + Duration::from_millis(ms);
        while Instant::now() < end {
            if self.closed.load(Ordering::SeqCst) || dead.load(Ordering::SeqCst) {
                return false;
            }
            std::thread::sleep(Duration::from_millis(50));
        }
        true
    }

    /// The event reader for one side: SUBSCRIBE, then "EVT type key" lines.
    /// Redials every second if the daemon goes away, until the side is dead.
    fn listen(self: Arc<Self>, name: &'static str, path: String, dead: Arc<AtomicBool>) {
        loop {
            if dead.load(Ordering::SeqCst) || self.closed.load(Ordering::SeqCst) {
                return;
            }
            // @snippet handshake
            if let Ok(mut c) = dial(&path) {
                if let Ok(reader_half) = c.try_clone() {
                    let mut r = BufReader::new(reader_half);
                    let mut ack = String::new();
                    let acked = c.write_all(b"SUBSCRIBE\n").is_ok()
                        && r.read_line(&mut ack).is_ok()
                        && ack.starts_with("OK");
                    // @end
                    if acked {
                        {
                            let mut guard = lock(&self.inner);
                            let g = &mut *guard;
                            if dead.load(Ordering::SeqCst) {
                                return;
                            }
                            for s in [&mut g.lru, &mut g.lfu] {
                                if Arc::ptr_eq(&s.dead, &dead) {
                                    s.sub = c.try_clone().ok();
                                }
                            }
                        }
                        let _ = c.set_read_timeout(None); // events can be far apart
                        let mut line = String::new();
                        loop {
                            line.clear();
                            match r.read_line(&mut line) {
                                Ok(n) if n > 0 => self.on_event(name, &dead, line.trim()),
                                _ => break,
                            }
                        }
                    }
                }
            }
            if !self.nap(1000, &dead) {
                return;
            }
        }
    }

    /// Record one "EVT type key" line and tell the SSE listeners.
    fn on_event(&self, name: &str, dead: &Arc<AtomicBool>, line: &str) {
        let f: Vec<&str> = line.split_whitespace().collect();
        if f.len() != 3 || f[0] != "EVT" {
            return;
        }
        let mut guard = lock(&self.inner);
        let g = &mut *guard;
        if dead.load(Ordering::SeqCst) {
            return;
        }
        g.seq += 1;
        let msg = Json::obj(vec![
            ("seq", Json::num(g.seq as f64)),
            ("side", Json::str(name)),
            ("type", Json::str(f[1])),
            ("key", Json::str(f[2])),
        ]);
        for s in [&mut g.lru, &mut g.lfu] {
            if s.name == name {
                s.last = Some(LastEvent { kind: f[1].to_string(), key: f[2].to_string() });
            }
        }
        g.broadcast(format!("event: evt\ndata: {}\n\n", msg.to_text()));
    }

    // ---------------------------------------------------- workload threads

    /// Send one request per interval while running.
    fn drive(self: Arc<Self>) {
        let mut g = lock(&self.inner);
        loop {
            if self.closed.load(Ordering::SeqCst) {
                return;
            }
            let mut wait = Duration::from_millis(100);
            if g.running {
                let interval = Duration::from_secs_f64(1.0 / g.rate);
                let due = match g.last_step {
                    None => true,
                    Some(t) => t.elapsed() >= interval,
                };
                if due {
                    g.step();
                    wait = interval;
                } else if let Some(t) = g.last_step {
                    wait = interval - t.elapsed().min(interval);
                }
            }
            g = match self.wake.wait_timeout(g, wait) {
                Ok((g, _)) => g,
                Err(e) => e.into_inner().0,
            };
        }
    }

    /// Broadcast the full state every 500 ms while anyone listens.
    fn tick(self: Arc<Self>) {
        let none = AtomicBool::new(false);
        while self.nap(TICK.as_millis() as u64, &none) {
            let mut g = lock(&self.inner);
            if !g.subs.is_empty() {
                let msg = state_msg(&g.state());
                g.broadcast(msg);
            }
        }
    }

    // ---------------------------------------------------- public operations

    /// Refresh STATS/DUMP from both daemons and return the state.
    pub fn state(&self) -> Json {
        lock(&self.inner).state()
    }

    /// Send one workload request now.
    pub fn step(&self) -> Json {
        let mut g = lock(&self.inner);
        g.step();
        g.state()
    }

    /// Send a raw line to the chosen side(s). `target` is both|lru|lfu.
    pub fn cmd(&self, line: &str, target: &str) -> Json {
        let mut guard = lock(&self.inner);
        let g = &mut *guard;
        let mut out = Vec::new();
        for s in [&mut g.lru, &mut g.lfu] {
            if target == "both" || target == s.name {
                let r = s.call(line).unwrap_or_else(|e| format!("ERR bridge: {e}"));
                out.push((s.name.to_string(), Json::Str(r)));
            }
        }
        Json::Obj(out)
    }

    /// Clear both caches and the counters; restart the workload.
    pub fn reset(self: &Arc<Self>) -> Json {
        let mut g = lock(&self.inner);
        self.reset_locked(&mut g);
        g.state()
    }

    fn reset_locked(self: &Arc<Self>, g: &mut Inner) {
        if g.spawn {
            // New caches on new socket names. If that fails, keep the old ones.
            if let Ok((l, f)) = self.connect(g) {
                let mut old = [std::mem::replace(&mut g.lru, l), std::mem::replace(&mut g.lfu, f)];
                for s in old.iter_mut() {
                    if let Some(h) = s.stop() {
                        g.retired.push(h);
                    }
                }
                g.retired.retain(|h| !h.is_finished()); // dropping a finished handle is fine
            }
        } else {
            // External daemons: delete every key, then remember the counters.
            for s in [&mut g.lru, &mut g.lfu] {
                if let Ok(r) = s.call("DUMP") {
                    for (key, _) in parse_dump(&r) {
                        let _ = s.call(&format!("DEL {key}"));
                    }
                }
                s.refresh();
                s.base = s.raw;
                s.hits = 0;
                s.misses = 0;
                s.evictions = 0;
            }
        }
        g.lru.last = None;
        g.lfu.last = None;
        g.sent = 0;
        g.wl = make_workload(g.pattern, g.keys, self.seed);
        g.last_step = Some(Instant::now());
    }

    /// Apply a validated patch and return the new state.
    pub fn configure(self: &Arc<Self>, p: &Patch) -> Result<Json, ConfigError> {
        let mut g = lock(&self.inner);
        if let Some(c) = p.capacity {
            if c != g.capacity && !g.spawn {
                g.lru.refresh();
                if c as i64 != g.lru.capacity {
                    return Err(ConfigError {
                        status: 409,
                        msg: "capacity is fixed by the daemons".to_string(),
                    });
                }
            }
        }
        if let Some(r) = p.running {
            g.running = r;
        }
        if let Some(r) = p.rate {
            g.rate = r;
        }
        if p.pattern.is_some() || p.keys.is_some() {
            if let Some(x) = p.pattern {
                g.pattern = x;
            }
            if let Some(k) = p.keys {
                g.keys = k;
            }
            g.wl = make_workload(g.pattern, g.keys, self.seed);
        }
        if let Some(c) = p.capacity {
            if g.spawn && c != g.capacity {
                g.capacity = c;
                self.reset_locked(&mut g); // new caches with the new capacity
            }
        }
        self.wake.notify_all();
        Ok(g.state())
    }

    /// Register an SSE listener. Returns it with the first state message.
    pub fn subscribe(self: &Arc<Self>) -> (Subscription, String) {
        let (tx, rx) = sync_channel(SUB_QUEUE);
        let mut g = lock(&self.inner);
        let id = g.next_sub;
        g.next_sub += 1;
        g.subs.push((id, tx));
        let first = state_msg(&g.state());
        (Subscription { bridge: Arc::clone(self), id, rx }, first)
    }

    pub fn is_closed(&self) -> bool {
        self.closed.load(Ordering::SeqCst)
    }

    /// Stop the threads, close the connections, stop spawned daemons and
    /// remove their temp directory. Safe to call twice.
    pub fn close(&self) {
        self.closed.store(true, Ordering::SeqCst);
        let mut retired = Vec::new();
        let tmpdir = {
            let mut guard = lock(&self.inner);
            let g = &mut *guard;
            for s in [&mut g.lru, &mut g.lfu] {
                if let Some(h) = s.stop() {
                    retired.push(h);
                }
            }
            retired.append(&mut g.retired);
            g.subs.clear(); // ends the SSE streams
            g.tmpdir.take()
        };
        self.wake.notify_all();
        let threads: Vec<_> = lock(&self.threads).drain(..).collect();
        for h in threads.into_iter().chain(retired) {
            let _ = h.join(); // daemons unlink their sockets when they stop
        }
        if let Some(d) = tmpdir {
            let _ = std::fs::remove_dir_all(d);
        }
    }
}

impl Inner {
    /// Send the next workload GET to both sides.
    fn step(&mut self) {
        let line = format!("GET key{}", self.wl.next_key());
        let _ = self.lru.call(&line);
        let _ = self.lfu.call(&line);
        self.sent += 1;
        self.last_step = Some(Instant::now());
    }

    fn state(&mut self) -> Json {
        self.lru.refresh();
        self.lfu.refresh();
        let mut capacity = self.capacity as i64;
        if !self.spawn && self.lru.capacity > 0 {
            capacity = self.lru.capacity; // the daemons decide
        }
        Json::obj(vec![
            ("impl", Json::str("rust")),
            ("running", Json::Bool(self.running)),
            ("pattern", Json::str(self.pattern.name())),
            ("keys", Json::num(self.keys as f64)),
            ("rate", Json::num(self.rate)),
            ("capacity", Json::num(capacity as f64)),
            ("seq", Json::num(self.seq as f64)),
            ("sent", Json::num(self.sent as f64)),
            ("lru", self.lru.to_json()),
            ("lfu", self.lfu.to_json()),
        ])
    }

    /// Never blocks: a listener with a full queue misses the message, and a
    /// listener that has gone away is forgotten.
    fn broadcast(&mut self, msg: String) {
        self.subs.retain(|(_, tx)| {
            !matches!(tx.try_send(msg.clone()), Err(TrySendError::Disconnected(_)))
        });
    }
}

fn state_msg(state: &Json) -> String {
    format!("event: state\ndata: {}\n\n", state.to_text())
}

// ------------------------------------------------------------ config

/// A validated subset of the config; None fields are left alone.
#[derive(Debug, Default, PartialEq)]
pub struct Patch {
    pub running: Option<bool>,
    pub pattern: Option<Pattern>,
    pub keys: Option<usize>,
    pub rate: Option<f64>,
    pub capacity: Option<usize>,
}

/// A whole number from lo to hi, or None.
fn int_in(v: &Json, lo: f64, hi: f64) -> Option<usize> {
    match v {
        Json::Num(n) if n.fract() == 0.0 && *n >= lo && *n <= hi => Some(*n as usize),
        _ => None,
    }
}

/// Validate a /api/config body. Nothing is applied here. Unknown fields are
/// rejected, as are values of the wrong type or out of range.
pub fn parse_patch(body: &str) -> Result<Patch, ConfigError> {
    if body.trim().is_empty() {
        return Ok(Patch::default());
    }
    let Ok(Json::Obj(pairs)) = json::parse(body) else {
        return Err(bad("body must be a JSON object"));
    };
    let mut p = Patch::default();
    for (k, v) in &pairs {
        match k.as_str() {
            "running" => match v {
                Json::Bool(b) => p.running = Some(*b),
                _ => return Err(bad("running must be true or false")),
            },
            "pattern" => match v {
                Json::Str(s) => match Pattern::from_name(s) {
                    Some(x) => p.pattern = Some(x),
                    None => return Err(bad("pattern must be one of uniform, zipf, scan, shift")),
                },
                _ => return Err(bad("pattern must be a string")),
            },
            "keys" => match int_in(v, 1.0, 500.0) {
                Some(x) => p.keys = Some(x),
                None => return Err(bad("keys must be an integer from 1 to 500")),
            },
            "rate" => match v {
                Json::Num(x) if *x >= 0.5 && *x <= 200.0 => p.rate = Some(*x),
                _ => return Err(bad("rate must be a number from 0.5 to 200")),
            },
            "capacity" => match int_in(v, 1.0, 200.0) {
                Some(x) => p.capacity = Some(x),
                None => return Err(bad("capacity must be an integer from 1 to 200")),
            },
            other => return Err(bad(&format!("unknown field {other:?}"))),
        }
    }
    Ok(p)
}

/// A validated /api/cmd request.
#[derive(Debug, PartialEq)]
pub struct CmdRequest {
    pub line: String,
    pub target: String, // both|lru|lfu
}

/// Validate a /api/cmd body: {"line":"GET key1","target":"both|lru|lfu"}.
/// Unknown fields are ignored (as in the Go bridge); QUIT and SUBSCRIBE are
/// refused because they would break the bridge's own connections.
pub fn parse_cmd(body: &str) -> Result<CmdRequest, String> {
    let Ok(Json::Obj(pairs)) = json::parse(body) else {
        return Err("body must be {\"line\":...,\"target\":...}".to_string());
    };
    let (mut line, mut target) = (String::new(), String::new());
    for (k, v) in pairs {
        let slot = match k.as_str() {
            "line" => &mut line,
            "target" => &mut target,
            _ => continue,
        };
        match v {
            Json::Str(s) => *slot = s,
            Json::Null => {}
            _ => return Err("body must be {\"line\":...,\"target\":...}".to_string()),
        }
    }
    let line = line.trim().to_string();
    if line.is_empty() {
        return Err("line is empty".to_string());
    }
    if line.contains(['\r', '\n']) {
        return Err("line must be a single line".to_string());
    }
    let verb = line.split_whitespace().next().unwrap_or("").to_uppercase();
    if verb == "QUIT" || verb == "SUBSCRIBE" {
        return Err(format!("{verb} is not allowed here"));
    }
    match target.as_str() {
        "" => target = "both".to_string(),
        "both" | "lru" | "lfu" => {}
        _ => return Err("target must be both, lru or lfu".to_string()),
    }
    Ok(CmdRequest { line, target })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn err(body: &str) -> (u16, String) {
        let e = parse_patch(body).unwrap_err();
        (e.status, e.msg)
    }

    #[test]
    fn patch_accepts_valid_subsets() {
        assert_eq!(parse_patch("").unwrap(), Patch::default());
        assert_eq!(parse_patch("  {} ").unwrap(), Patch::default());
        let p = parse_patch(
            r#"{"running":false,"pattern":"shift","keys":500,"rate":0.5,"capacity":200}"#,
        )
        .unwrap();
        assert_eq!(p.running, Some(false));
        assert_eq!(p.pattern, Some(Pattern::Shift));
        assert_eq!(p.keys, Some(500));
        assert_eq!(p.rate, Some(0.5));
        assert_eq!(p.capacity, Some(200));
    }

    #[test]
    fn patch_rejects_bad_values() {
        for body in [
            "garbage{",
            "[1]",
            "null",
            r#"{"pattern":"bogus"}"#,
            r#"{"pattern":3}"#,
            r#"{"keys":0}"#,
            r#"{"keys":501}"#,
            r#"{"keys":1.5}"#,
            r#"{"keys":"7"}"#,
            r#"{"rate":1000}"#,
            r#"{"rate":0.1}"#,
            r#"{"capacity":0}"#,
            r#"{"capacity":201}"#,
            r#"{"running":1}"#,
            r#"{"running":null}"#,
            r#"{"colour":"red"}"#,
        ] {
            assert_eq!(err(body).0, 400, "{body}");
        }
        assert!(err(r#"{"colour":1}"#).1.contains("unknown field"));
    }

    #[test]
    fn cmd_validation() {
        let ok = parse_cmd(r#"{"line":"  GET key1 ","target":"lru"}"#).unwrap();
        assert_eq!(ok, CmdRequest { line: "GET key1".into(), target: "lru".into() });
        assert_eq!(parse_cmd(r#"{"line":"STATS"}"#).unwrap().target, "both");
        assert_eq!(parse_cmd(r#"{"line":"STATS","extra":1}"#).unwrap().target, "both");
        for bad in [
            "x",
            r#"{"line":""}"#,
            r#"{"line":5}"#,
            r#"{"line":"a\nb"}"#,
            r#"{"line":"quit"}"#,
            r#"{"line":"SubScribe now"}"#,
            r#"{"line":"GET a","target":"all"}"#,
        ] {
            assert!(parse_cmd(bad).is_err(), "{bad}");
        }
    }

    #[test]
    fn stats_and_dump_parsing() {
        let mut s = Side::new("lru", String::new(), None);
        s.base = [2, 1, 0];
        s.parse_stats("hits=5 misses=3 evictions=1 size=4/16 policy=lru extra=9");
        assert_eq!((s.hits, s.misses, s.evictions), (3, 2, 1));
        assert_eq!((s.size, s.capacity, s.policy.as_str()), (4, 16, "lru"));
        assert_eq!(parse_dump("key3:0 key9:2 junk"), vec![("key3".into(), 0), ("key9".into(), 2)]);
        assert!(parse_dump("").is_empty());
    }
}
