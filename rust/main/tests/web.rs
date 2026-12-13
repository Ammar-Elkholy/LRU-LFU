//! Web bridge tests: a real bridge with in-process daemons, a real HTTP
//! server on an ephemeral port, and plain TcpStream clients.

use lrulfu::web::bridge::{Bridge, Options};
use lrulfu::web::http::HttpServer;
use lrulfu::web::json::{self, Json};
use std::io::{BufRead, BufReader, Read, Write};
use std::net::{SocketAddr, TcpStream};
use std::sync::Arc;
use std::time::Duration;

/// A bridge plus its HTTP server. Dropping it closes the bridge.
struct Lab {
    bridge: Arc<Bridge>,
    addr: SocketAddr,
}

impl Drop for Lab {
    fn drop(&mut self) {
        self.bridge.close();
    }
}

fn lab() -> Lab {
    let o = Options {
        lru_socket: String::new(),
        lfu_socket: String::new(),
        capacity: 4,
        keys: 20,
        rate: 0.5, // slow: the tests drive the workload with /api/step
        pattern: "zipf".to_string(),
        seed: 42,
        index: "<html>test page</html>",
    };
    let bridge = Bridge::new(o).unwrap();
    let server = HttpServer::bind("127.0.0.1:0", bridge.clone()).unwrap();
    Lab { bridge, addr: server.local_addr() }
}

/// Send one request and read the whole reply: (status, body).
fn http(addr: SocketAddr, method: &str, path: &str, body: &str) -> (u16, String) {
    let mut s = TcpStream::connect(addr).unwrap();
    s.set_read_timeout(Some(Duration::from_secs(5))).unwrap();
    let req = format!(
        "{method} {path} HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{body}",
        body.len()
    );
    s.write_all(req.as_bytes()).unwrap();
    let mut raw = Vec::new();
    let _ = s.read_to_end(&mut raw);
    let text = String::from_utf8_lossy(&raw).into_owned();
    let status = text.split(' ').nth(1).and_then(|c| c.parse().ok()).unwrap_or(0);
    let body = text.split_once("\r\n\r\n").map(|(_, b)| b.to_string()).unwrap_or_default();
    (status, body)
}

fn json_of(body: &str) -> Json {
    json::parse(body).unwrap_or_else(|e| panic!("bad JSON {body:?}: {e}"))
}

/// Look up a path like ["lru", "hits"] in a JSON object.
fn field<'a>(v: &'a Json, path: &[&str]) -> &'a Json {
    let mut cur = v;
    for k in path {
        let Json::Obj(pairs) = cur else { panic!("not an object at {k}") };
        cur = &pairs.iter().find(|(name, _)| name == k).unwrap_or_else(|| panic!("no {k}")).1;
    }
    cur
}

fn num(v: &Json, path: &[&str]) -> f64 {
    match field(v, path) {
        Json::Num(n) => *n,
        other => panic!("not a number: {other:?}"),
    }
}

#[test]
fn health_index_and_errors() {
    let lab = lab();
    let (st, body) = http(lab.addr, "GET", "/api/health", "");
    assert_eq!((st, body.trim()), (200, r#"{"ok":true,"impl":"rust"}"#));
    let (st, body) = http(lab.addr, "GET", "/", "");
    assert_eq!((st, body.as_str()), (200, "<html>test page</html>"));
    let (st, body) = http(lab.addr, "GET", "/api/nope", "");
    assert_eq!(st, 404);
    assert!(body.contains("\"error\""));
    let (st, _) = http(lab.addr, "POST", "/api/state", "");
    assert_eq!(st, 405);
    let (st, _) = http(lab.addr, "GET", "/api/step", "");
    assert_eq!(st, 405);
    // Garbage on the wire gets a 400 and does not hurt the bridge.
    let mut s = TcpStream::connect(lab.addr).unwrap();
    s.write_all(b"\x00\xff nonsense\r\n\r\n").unwrap();
    let mut out = String::new();
    let _ = s.read_to_string(&mut out);
    assert!(out.starts_with("HTTP/1.1 400"), "{out}");
    assert_eq!(http(lab.addr, "GET", "/api/health", "").0, 200);
}

#[test]
fn step_cmd_config_and_reset_round_trip() {
    let lab = lab();
    let a = lab.addr;
    let (st, _) = http(a, "POST", "/api/config", r#"{"running":false}"#);
    assert_eq!(st, 200);
    std::thread::sleep(Duration::from_millis(300)); // let a step in flight finish
    http(a, "POST", "/api/reset", ""); // the driver may already have sent one request

    // The state has every field.
    let (st, body) = http(a, "GET", "/api/state", "");
    assert_eq!(st, 200);
    let state = json_of(&body);
    for k in ["impl", "running", "pattern", "keys", "rate", "capacity", "seq", "sent", "lru", "lfu"]
    {
        field(&state, &[k]);
    }
    assert_eq!(field(&state, &["lru", "policy"]), &Json::str("lru"));
    assert_eq!(field(&state, &["lfu", "policy"]), &Json::str("lfu"));

    // One step = sent + 1, and one miss on each side.
    let before = num(&state, &["sent"]);
    let (st, body) = http(a, "POST", "/api/step", "");
    assert_eq!(st, 200);
    let after = json_of(&body);
    assert_eq!(num(&after, &["sent"]), before + 1.0);
    assert_eq!(num(&after, &["lru", "misses"]), 1.0);
    assert_eq!(num(&after, &["lfu", "misses"]), 1.0);

    // Commands: SET then GET on one side only.
    let (st, body) = http(a, "POST", "/api/cmd", r#"{"line":"SET color blue","target":"lru"}"#);
    assert_eq!(st, 200);
    let r = json_of(&body);
    assert_eq!(field(&r, &["lru"]), &Json::str("OK"));
    assert!(matches!(&r, Json::Obj(p) if p.len() == 1));
    let (_, body) = http(a, "POST", "/api/cmd", r#"{"line":"GET color"}"#);
    let r = json_of(&body);
    assert_eq!(field(&r, &["lru"]), &Json::str("HIT blue"));
    assert!(matches!(field(&r, &["lfu"]), Json::Str(s) if s.starts_with("MISS")));

    // Rejected commands.
    for bad in [
        "garbage{",
        r#"{"line":""}"#,
        r#"{"line":"QUIT"}"#,
        r#"{"line":"subscribe"}"#,
        r#"{"line":"GET a","target":"x"}"#,
    ] {
        assert_eq!(http(a, "POST", "/api/cmd", bad).0, 400, "{bad}");
    }

    // Config validation and effects.
    assert_eq!(http(a, "POST", "/api/config", "garbage{").0, 400);
    assert_eq!(http(a, "POST", "/api/config", r#"{"nope":1}"#).0, 400);
    assert_eq!(http(a, "POST", "/api/config", r#"{"rate":1000}"#).0, 400);
    let (st, body) = http(a, "POST", "/api/config", r#"{"pattern":"shift","rate":2.5}"#);
    assert_eq!(st, 200);
    let s = json_of(&body);
    assert_eq!(field(&s, &["pattern"]), &Json::str("shift"));
    assert_eq!(num(&s, &["rate"]), 2.5);

    // Spawn mode: a capacity change gives new caches with the new capacity.
    let (st, body) = http(a, "POST", "/api/config", r#"{"capacity":7}"#);
    assert_eq!(st, 200);
    let s = json_of(&body);
    assert_eq!(num(&s, &["capacity"]), 7.0);
    assert_eq!(num(&s, &["lru", "capacity"]), 7.0);
    assert_eq!(num(&s, &["sent"]), 0.0);
    assert_eq!(field(&s, &["lru", "size"]), &Json::num(0));

    // Reset zeroes everything.
    http(a, "POST", "/api/step", "");
    let (st, body) = http(a, "POST", "/api/reset", "");
    assert_eq!(st, 200);
    let s = json_of(&body);
    assert_eq!(num(&s, &["sent"]), 0.0);
    assert_eq!(num(&s, &["lru", "misses"]) + num(&s, &["lfu", "misses"]), 0.0);
}

#[test]
fn body_limit_gives_413_and_bridge_survives() {
    let lab = lab();
    let big = format!(r#"{{"line":"{}"}}"#, "x".repeat(10_000));
    assert_eq!(http(lab.addr, "POST", "/api/cmd", &big).0, 413);
    assert_eq!(http(lab.addr, "POST", "/api/config", &big).0, 413);
    // Exactly at the limit is still read (and then rejected as bad JSON, not 413).
    let at_limit = " ".repeat(4096);
    assert_eq!(http(lab.addr, "POST", "/api/config", &at_limit).0, 200);
    assert_eq!(http(lab.addr, "GET", "/api/health", "").0, 200);
}

#[test]
fn sse_sends_state_then_events() {
    let lab = lab();
    let mut s = TcpStream::connect(lab.addr).unwrap();
    s.set_read_timeout(Some(Duration::from_secs(5))).unwrap();
    s.write_all(b"GET /api/events HTTP/1.1\r\nHost: x\r\n\r\n").unwrap();
    let mut r = BufReader::new(s);
    let mut line = String::new();
    r.read_line(&mut line).unwrap();
    assert!(line.starts_with("HTTP/1.1 200"), "{line}");
    http(lab.addr, "POST", "/api/step", "");
    // Read until both kinds have shown up (or the read times out).
    let (mut saw_state, mut saw_evt) = (false, false);
    for _ in 0..200 {
        line.clear();
        if r.read_line(&mut line).unwrap_or(0) == 0 {
            break;
        }
        saw_state |= line.starts_with("event: state");
        saw_evt |= line.starts_with("event: evt");
        if saw_state && saw_evt {
            break;
        }
    }
    assert!(saw_state && saw_evt, "state={saw_state} evt={saw_evt}");
}
