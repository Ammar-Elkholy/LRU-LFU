//! Server tests: each one starts a real server on a temporary socket, in a
//! thread of this process, and talks to it like a client would.

use lrulfu::cache::Cache;
use lrulfu::server::Server;
use std::io::{BufRead, BufReader, Read, Write};
use std::os::unix::net::UnixStream;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::Arc;
use std::thread::JoinHandle;
use std::time::{Duration, Instant};

/// A running server. Dropping it stops the server and checks the socket is gone.
struct TestServer {
    path: String,
    stop: Arc<AtomicBool>,
    thread: Option<JoinHandle<()>>,
}

fn start(capacity: usize, policy: &str) -> TestServer {
    static COUNTER: AtomicUsize = AtomicUsize::new(0);
    let n = COUNTER.fetch_add(1, Ordering::SeqCst);
    let path = format!("/tmp/lrulfu-test-{}-{}.sock", std::process::id(), n);
    let mut server = Server::new(&path, Cache::new(capacity, policy).unwrap()).unwrap();
    let stop = server.stop_flag();
    let thread = std::thread::spawn(move || server.run());
    TestServer { path, stop, thread: Some(thread) }
}

impl Drop for TestServer {
    fn drop(&mut self) {
        self.stop.store(true, Ordering::SeqCst);
        if let Some(t) = self.thread.take() {
            t.join().unwrap();
        }
        assert!(!std::path::Path::new(&self.path).exists(), "socket file not removed");
    }
}

/// A client connection that reads one line at a time.
struct Client {
    stream: UnixStream,
    reader: BufReader<UnixStream>,
}

impl Client {
    fn connect(path: &str) -> Client {
        let stream = UnixStream::connect(path).unwrap();
        stream.set_read_timeout(Some(Duration::from_secs(10))).unwrap();
        let reader = BufReader::new(stream.try_clone().unwrap());
        Client { stream, reader }
    }

    fn send(&mut self, text: &str) {
        self.stream.write_all(text.as_bytes()).unwrap();
    }

    fn line(&mut self) -> String {
        let mut s = String::new();
        self.reader.read_line(&mut s).unwrap();
        s.trim_end_matches('\n').to_string()
    }

    fn ask(&mut self, command: &str) -> String {
        self.send(&format!("{command}\n"));
        self.line()
    }
}

#[test]
fn set_get_miss_hit_dump_del() {
    let srv = start(3, "lru");
    let mut c = Client::connect(&srv.path);
    assert_eq!(c.ask("SET a 1"), "OK");
    assert_eq!(c.ask("GET a"), "HIT 1");
    assert_eq!(c.ask("GET b"), "MISS value-of-b");
    assert_eq!(c.ask("GET b"), "HIT value-of-b");
    c.ask("GET c");
    assert_eq!(c.ask("DUMP"), "a:0 b:0 c:0");
    c.ask("GET d"); // fourth key: evicts the oldest
    assert_eq!(c.ask("DUMP"), "b:0 c:0 d:0");
    assert_eq!(c.ask("DEL b"), "OK");
    assert_eq!(c.ask("DEL b"), "NOTFOUND");
    assert_eq!(c.ask("SET s hello big world"), "OK");
    assert_eq!(c.ask("GET s"), "HIT hello big world");
    assert_eq!(c.ask("stats"), "hits=3 misses=3 evictions=1 size=3/3 policy=lru saved_ms=150");
}

#[test]
fn error_replies() {
    let srv = start(3, "lru");
    let mut c = Client::connect(&srv.path);
    assert_eq!(c.ask("xx"), "ERR unknown command");
    assert_eq!(c.ask("GET"), "ERR missing key");
    assert_eq!(c.ask("SET k"), "ERR missing value");
    assert_eq!(c.ask("STATS now"), "ERR this command takes no arguments");
    assert_eq!(c.ask(""), "ERR empty command");
    assert_eq!(c.ask(&format!("GET {}", "k".repeat(70))), "ERR key too long (max 64)");
    assert_eq!(c.ask("SET z 1"), "OK"); // still alive
    assert_eq!(c.ask("QUIT"), "OK");
    let mut rest = String::new();
    assert_eq!(c.reader.read_to_string(&mut rest).unwrap(), 0); // closed after QUIT
}

#[test]
fn line_too_long_closes_the_client() {
    let srv = start(3, "lru");
    let mut c = Client::connect(&srv.path);
    c.send(&"a".repeat(3000)); // no newline
    assert_eq!(c.line(), "ERR line too long");
    let mut rest = String::new();
    assert_eq!(c.reader.read_to_string(&mut rest).unwrap(), 0);
    let mut other = Client::connect(&srv.path);
    assert_eq!(other.ask("SET z 1"), "OK"); // the daemon is fine
}

#[test]
fn subscriber_sees_events_in_order() {
    let srv = start(2, "lru");
    let mut sub = Client::connect(&srv.path);
    assert_eq!(sub.ask("SUBSCRIBE"), "OK");
    let mut c = Client::connect(&srv.path);
    c.ask("SET a 1");
    c.ask("SET b 2");
    assert_eq!(sub.line(), "EVT insert a");
    assert_eq!(sub.line(), "EVT insert b");
    assert_eq!(c.ask("GET c"), "MISS value-of-c"); // full cache: miss, evict, insert
    assert_eq!(sub.line(), "EVT miss c");
    assert_eq!(sub.line(), "EVT evict a");
    assert_eq!(sub.line(), "EVT insert c");
    assert_eq!(c.ask("GET c"), "HIT value-of-c");
    assert_eq!(sub.line(), "EVT hit c");
}

#[test]
fn second_daemon_on_same_socket_is_refused() {
    let srv = start(2, "lru");
    let err = Server::new(&srv.path, Cache::new(2, "lru").unwrap()).err().unwrap();
    assert!(err.contains("already listening"), "{err}");
}

#[test]
fn stale_socket_file_is_replaced() {
    let path = format!("/tmp/lrulfu-test-stale-{}.sock", std::process::id());
    drop(std::os::unix::net::UnixListener::bind(&path).unwrap()); // leaves a dead file
    let server = Server::new(&path, Cache::new(2, "lru").unwrap()).unwrap();
    drop(server);
    assert!(!std::path::Path::new(&path).exists());
}

#[test]
fn too_many_clients() {
    let srv = start(2, "lru");
    let mut clients: Vec<Client> = Vec::new();
    for _ in 0..64 {
        let mut c = Client::connect(&srv.path);
        assert_eq!(c.ask("SET a 1"), "OK"); // round trip: it holds a slot now
        clients.push(c);
    }
    let mut extra = Client::connect(&srv.path);
    assert_eq!(extra.line(), "ERR too many clients");
}

#[test]
fn slow_subscriber_does_not_block_others() {
    let srv = start(5, "lru");
    let mut lazy = Client::connect(&srv.path);
    assert_eq!(lazy.ask("SUBSCRIBE"), "OK"); // ... and never reads again
    let mut c = Client::connect(&srv.path);
    let started = Instant::now();
    for i in 0..3000 {
        assert_eq!(c.ask(&format!("GET key{i}")), format!("MISS value-of-key{i}"));
    }
    // The lazy client fills its socket, gets 5 x 100 ms of patience, then is dropped.
    assert!(started.elapsed() < Duration::from_secs(10), "daemon stalled: {:?}", started.elapsed());
    assert_eq!(c.ask("SET z 1"), "OK");
}
