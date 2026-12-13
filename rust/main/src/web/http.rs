//! A minimal HTTP/1.1 server on std::net: one thread per connection, one
//! request per connection (`Connection: close`), except Server-Sent Events,
//! which keep the socket open and write events as they come.

use super::bridge::{parse_cmd, parse_patch, Bridge};
use super::json::Json;
use std::io::{Read, Write};
use std::net::{Shutdown, SocketAddr, TcpListener, TcpStream, ToSocketAddrs};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::mpsc::RecvTimeoutError;
use std::sync::Arc;
use std::time::{Duration, Instant};

const MAX_BODY: usize = 4096; // request body limit
const MAX_HEAD: usize = 8192; // request line + headers limit
const MAX_CONNECTIONS: usize = 256; // beyond this we answer 503 and hang up
const READ_TIMEOUT: Duration = Duration::from_secs(5);
const REQUEST_DEADLINE: Duration = Duration::from_secs(10); // whole request, against slow clients
const WRITE_TIMEOUT: Duration = Duration::from_secs(5);
const PING_EVERY: Duration = Duration::from_secs(15);
const SSE_POLL: Duration = Duration::from_millis(500); // how often an SSE thread looks at shutdown

/// A request we could not accept: status and message for the JSON body.
struct HttpError(u16, &'static str);

struct Request {
    method: String,
    path: String,
    body: Vec<u8>,
}

/// A running HTTP server. The accept loop is a background thread.
pub struct HttpServer {
    addr: SocketAddr,
}

impl HttpServer {
    /// Listen on `addr` (e.g. "127.0.0.1:8082", or port 0 for any free port).
    pub fn bind(addr: impl ToSocketAddrs, bridge: Arc<Bridge>) -> std::io::Result<HttpServer> {
        let listener = TcpListener::bind(addr)?;
        let local = listener.local_addr()?;
        let active = Arc::new(AtomicUsize::new(0));
        std::thread::spawn(move || {
            for stream in listener.incoming() {
                let Ok(stream) = stream else { continue };
                if active.fetch_add(1, Ordering::SeqCst) >= MAX_CONNECTIONS {
                    active.fetch_sub(1, Ordering::SeqCst);
                    let mut s = stream;
                    respond_error(&mut s, 503, "too many connections");
                    continue;
                }
                let (b, active) = (Arc::clone(&bridge), Arc::clone(&active));
                std::thread::spawn(move || {
                    // A panic in one connection must not hurt the others.
                    let mut s = stream;
                    let r = std::panic::catch_unwind(std::panic::AssertUnwindSafe(|| {
                        handle_connection(&b, &mut s)
                    }));
                    if r.is_err() {
                        respond_error(&mut s, 500, "internal error");
                    }
                    active.fetch_sub(1, Ordering::SeqCst);
                });
            }
        });
        Ok(HttpServer { addr: local })
    }

    pub fn local_addr(&self) -> SocketAddr {
        self.addr
    }
}

// ------------------------------------------------------------- responses

fn reason(status: u16) -> &'static str {
    match status {
        200 => "OK",
        400 => "Bad Request",
        404 => "Not Found",
        405 => "Method Not Allowed",
        409 => "Conflict",
        413 => "Payload Too Large",
        431 => "Request Header Fields Too Large",
        503 => "Service Unavailable",
        _ => "Internal Server Error",
    }
}

fn write_response(
    s: &mut TcpStream,
    status: u16,
    ctype: &str,
    extra: &str,
    body: &[u8],
    head_only: bool,
) {
    let head = format!(
        "HTTP/1.1 {status} {}\r\nContent-Type: {ctype}\r\nContent-Length: {}\r\nCache-Control: no-store\r\n{extra}Connection: close\r\n\r\n",
        reason(status),
        body.len()
    );
    let _ = s.set_write_timeout(Some(WRITE_TIMEOUT));
    let _ = s.write_all(head.as_bytes());
    if !head_only {
        let _ = s.write_all(body);
    }
    let _ = s.flush();
}

fn respond_json(s: &mut TcpStream, status: u16, v: &Json) {
    let body = v.to_text() + "\n";
    write_response(s, status, "application/json", "", body.as_bytes(), false);
}

fn respond_error(s: &mut TcpStream, status: u16, msg: &str) {
    respond_json(s, status, &Json::obj(vec![("error", Json::str(msg))]));
}

// -------------------------------------------------------------- requests

/// Read the request line, headers and (if any) body. May answer
/// "100 Continue" itself. Errors are ready to send.
fn read_request(s: &mut TcpStream) -> Result<Request, HttpError> {
    let start = Instant::now();
    let _ = s.set_read_timeout(Some(READ_TIMEOUT));
    let mut buf: Vec<u8> = Vec::new();
    let mut chunk = [0u8; 1024];
    // 1. Everything up to the blank line.
    let head_end = loop {
        if let Some(i) = find(&buf, b"\r\n\r\n") {
            break i;
        }
        if buf.len() > MAX_HEAD {
            return Err(HttpError(431, "request headers too large"));
        }
        if start.elapsed() > REQUEST_DEADLINE {
            return Err(HttpError(400, "request timed out"));
        }
        match s.read(&mut chunk) {
            Ok(0) | Err(_) => return Err(HttpError(400, "incomplete request")),
            Ok(n) => buf.extend_from_slice(&chunk[..n]),
        }
    };
    let head = std::str::from_utf8(&buf[..head_end]).map_err(|_| HttpError(400, "bad request"))?;
    let mut lines = head.split("\r\n");
    let mut parts = lines.next().unwrap_or("").split(' ');
    let (Some(method), Some(target), Some(version), None) =
        (parts.next(), parts.next(), parts.next(), parts.next())
    else {
        return Err(HttpError(400, "bad request line"));
    };
    if !version.starts_with("HTTP/1.") || method.is_empty() || !target.starts_with('/') {
        return Err(HttpError(400, "bad request line"));
    }
    let mut length = 0usize;
    let mut expect_continue = false;
    for line in lines {
        let Some((name, value)) = line.split_once(':') else {
            return Err(HttpError(400, "bad header"));
        };
        let (name, value) = (name.trim().to_ascii_lowercase(), value.trim());
        match name.as_str() {
            "content-length" => {
                length = value.parse().map_err(|_| HttpError(400, "bad content-length"))?
            }
            "transfer-encoding" => return Err(HttpError(400, "chunked bodies are not supported")),
            "expect" => expect_continue = value.eq_ignore_ascii_case("100-continue"),
            _ => {}
        }
    }
    if length > MAX_BODY {
        return Err(HttpError(413, "request body too large (max 4 KB)"));
    }
    // 2. The body. Bytes after the blank line are already in `buf`.
    let mut body = buf[head_end + 4..].to_vec();
    if body.len() < length && expect_continue {
        let _ = s.write_all(b"HTTP/1.1 100 Continue\r\n\r\n");
    }
    while body.len() < length {
        if start.elapsed() > REQUEST_DEADLINE {
            return Err(HttpError(400, "request timed out"));
        }
        match s.read(&mut chunk) {
            Ok(0) | Err(_) => return Err(HttpError(400, "incomplete request body")),
            Ok(n) => body.extend_from_slice(&chunk[..n]),
        }
    }
    body.truncate(length);
    let path = target.split('?').next().unwrap_or("/").to_string();
    Ok(Request { method: method.to_string(), path, body })
}

fn find(hay: &[u8], needle: &[u8]) -> Option<usize> {
    hay.windows(needle.len()).position(|w| w == needle)
}

/// After an early error reply, swallow what the client is still sending
/// (up to a limit): closing with unread data would reset the connection and
/// the client might never see our answer.
fn drain(s: &mut TcpStream) {
    let _ = s.shutdown(Shutdown::Write);
    let _ = s.set_read_timeout(Some(Duration::from_millis(500)));
    let mut sink = [0u8; 4096];
    let mut total = 0;
    while total < 1 << 20 {
        match s.read(&mut sink) {
            Ok(0) | Err(_) => break,
            Ok(n) => total += n,
        }
    }
}

// ---------------------------------------------------------------- routes

fn handle_connection(bridge: &Arc<Bridge>, s: &mut TcpStream) {
    let _ = s.set_nodelay(true);
    match read_request(s) {
        Ok(req) => route(bridge, s, &req),
        Err(HttpError(status, msg)) => {
            respond_error(s, status, msg);
            drain(s);
        }
    }
}

/// Which methods a route takes; None = no such route.
fn allowed(path: &str) -> Option<&'static str> {
    match path {
        "/api/health" | "/api/state" | "/api/events" => Some("GET"),
        "/api/config" | "/api/step" | "/api/cmd" | "/api/reset" => Some("POST"),
        _ => None,
    }
}

fn route(bridge: &Arc<Bridge>, s: &mut TcpStream, req: &Request) {
    let path = req.path.as_str();
    if path == "/" {
        let head = req.method == "HEAD";
        if req.method != "GET" && !head {
            return respond_error(s, 405, "method not allowed");
        }
        let body = bridge.index.as_bytes();
        return write_response(s, 200, "text/html; charset=utf-8", "", body, head);
    }
    let Some(method) = allowed(path) else {
        return respond_error(s, 404, "not found");
    };
    if req.method != method {
        let extra = format!("Allow: {method}\r\n");
        let body = Json::obj(vec![("error", Json::str("method not allowed"))]).to_text() + "\n";
        return write_response(s, 405, "application/json", &extra, body.as_bytes(), false);
    }
    let body = String::from_utf8_lossy(&req.body);
    match path {
        "/api/health" => {
            let v = Json::obj(vec![("ok", Json::Bool(true)), ("impl", Json::str("rust"))]);
            respond_json(s, 200, &v)
        }
        "/api/state" => respond_json(s, 200, &bridge.state()),
        "/api/step" => respond_json(s, 200, &bridge.step()),
        "/api/reset" => respond_json(s, 200, &bridge.reset()),
        "/api/config" => match parse_patch(&body).and_then(|p| bridge.configure(&p)) {
            Ok(state) => respond_json(s, 200, &state),
            Err(e) => respond_error(s, e.status, &e.msg),
        },
        "/api/cmd" => match parse_cmd(&body) {
            Ok(c) => respond_json(s, 200, &bridge.cmd(&c.line, &c.target)),
            Err(msg) => respond_error(s, 400, &msg),
        },
        _ => events(bridge, s),
    }
}

/// Server-Sent Events: "evt" per cache event, "state" every 500 ms (and once
/// on connect), and a ": ping" comment every 15 s. Runs until the client
/// goes away (a failed write) or the bridge closes.
fn events(bridge: &Arc<Bridge>, s: &mut TcpStream) {
    let (sub, first) = bridge.subscribe();
    let head = "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nCache-Control: no-cache\r\nX-Accel-Buffering: no\r\nConnection: close\r\n\r\n";
    let _ = s.set_write_timeout(Some(WRITE_TIMEOUT));
    if s.write_all(head.as_bytes()).is_err() || s.write_all(first.as_bytes()).is_err() {
        return;
    }
    let mut next_ping = Instant::now() + PING_EVERY;
    loop {
        let msg = match sub.rx.recv_timeout(SSE_POLL) {
            Ok(m) => Some(m),
            Err(RecvTimeoutError::Timeout) => None,
            Err(RecvTimeoutError::Disconnected) => return, // bridge closed
        };
        if bridge.is_closed() {
            return;
        }
        if let Some(m) = msg {
            if s.write_all(m.as_bytes()).is_err() {
                return;
            }
        }
        if Instant::now() >= next_ping {
            next_ping += PING_EVERY;
            if s.write_all(b": ping\n\n").is_err() {
                return;
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn finds_blank_line() {
        assert_eq!(find(b"GET / HTTP/1.1\r\n\r\nbody", b"\r\n\r\n"), Some(14));
        assert_eq!(find(b"abc", b"\r\n\r\n"), None);
        assert_eq!(find(b"", b"\r\n\r\n"), None);
    }

    #[test]
    fn route_table() {
        assert_eq!(allowed("/api/state"), Some("GET"));
        assert_eq!(allowed("/api/cmd"), Some("POST"));
        assert_eq!(allowed("/api/nope"), None);
    }
}
