//! The server: one thread, one poll() loop, up to 64 clients. Same behaviour as
//! src/server.c.
//!
//! Reading order: Server::run -> client_read -> process_buffer -> handle_line.

use crate::backend::{self, BACKEND_LATENCY_MS};
use crate::cache::{Cache, EventType};
use crate::protocol::{self, CmdType};
use crate::{log, sys};
use std::io::{Read, Write};
use std::os::unix::io::AsRawFd;
use std::os::unix::net::{UnixListener, UnixStream};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};

pub const MAX_CLIENTS: usize = 64;
const LINE_BUF_SIZE: usize = 2048; // longest line we accept from a client
const POLL_MS: i32 = 500; // wake up this often to look at the stop flag
const SEND_TRIES: u32 = 5; // a client that does not read gets 5 waits ...
const SEND_WAIT_MS: i32 = 100; // ... of 100 ms each, then it is dropped

// @snippet signals
/// Set by the signal handlers (SIGTERM/SIGINT and SIGUSR1). Only atomics are
/// safe to touch inside a signal handler, so that is all the handlers do.
pub static STOP_SIGNAL: AtomicBool = AtomicBool::new(false);
pub static STATS_SIGNAL: AtomicBool = AtomicBool::new(false);

extern "C" fn on_stop_signal(_sig: i32) {
    STOP_SIGNAL.store(true, Ordering::SeqCst);
}

extern "C" fn on_stats_signal(_sig: i32) {
    STATS_SIGNAL.store(true, Ordering::SeqCst);
}

/// What the daemon program calls once at startup.
pub fn install_signal_handlers() {
    sys::on_signal(sys::SIGINT, on_stop_signal);
    sys::on_signal(sys::SIGTERM, on_stop_signal);
    sys::on_signal(sys::SIGUSR1, on_stats_signal);
    sys::ignore_signal(sys::SIGHUP);
    sys::ignore_signal(sys::SIGPIPE); // a client vanishing must not kill the daemon
}
// @end

struct Client {
    stream: UnixStream,
    buf: Vec<u8>,     // bytes received but not yet a full line
    subscribed: bool, // true = also receives "EVT ..." lines
    open: bool,       // false = close it as soon as we are done with it
}

/// Cache events wait here until the server sends them (the cache cannot send
/// them itself: the server owns the cache, so the cache cannot reach back).
type EventQueue = Arc<Mutex<Vec<(EventType, String)>>>;

pub struct Server {
    listener: UnixListener,
    path: String,
    cache: Cache,
    clients: Vec<Option<Client>>, // MAX_CLIENTS slots, None = free
    events: EventQueue,
    stop: Arc<AtomicBool>,
}

// ---------------------------------------------------------------- sending

/// Send all of `data`. Sockets are non-blocking, so if the client is not
/// reading we wait a little, then give up. False = failed (drop the client).
// @snippet send_all
fn send_all(mut stream: &UnixStream, data: &[u8]) -> bool {
    let mut sent = 0;
    let mut tries = 0;
    while sent < data.len() {
        match stream.write(&data[sent..]) {
            Ok(0) => return false,
            Ok(n) => sent += n,
            Err(e) if e.kind() == std::io::ErrorKind::Interrupted => {}
            Err(e) if e.kind() == std::io::ErrorKind::WouldBlock && tries < SEND_TRIES => {
                tries += 1;
                sys::wait_writable(stream.as_raw_fd(), SEND_WAIT_MS);
            }
            Err(_) => return false,
        }
    }
    true
}
// @end

/// Send one line (a '\n' is added). If it cannot be sent, mark the client closed.
fn reply(c: &mut Client, text: &str) {
    if !send_all(&c.stream, format!("{text}\n").as_bytes()) {
        c.open = false;
    }
}

// ----------------------------------------------------------------- server

impl Server {
    /// Listen on `socket_path` and serve `cache`. Errors are ready to print.
    pub fn new(socket_path: &str, mut cache: Cache) -> Result<Server, String> {
        // If a daemon already answers on this path, refuse to start.
        if UnixStream::connect(socket_path).is_ok() {
            return Err(format!("another daemon is already listening on {socket_path}"));
        }
        let _ = std::fs::remove_file(socket_path); // stale file from a crashed daemon
        let listener = UnixListener::bind(socket_path)
            .map_err(|e| format!("cannot listen on {socket_path}: {e}"))?;
        listener.set_nonblocking(true).map_err(|e| format!("cannot listen: {e}"))?;

        // The cache reports events into a queue; we send them after each command.
        let events: EventQueue = Arc::new(Mutex::new(Vec::new()));
        let queue = Arc::clone(&events);
        cache.set_listener(Box::new(move |ev, key| {
            queue.lock().unwrap().push((ev, key.to_string()));
        }));

        Ok(Server {
            listener,
            path: socket_path.to_string(),
            cache,
            clients: (0..MAX_CLIENTS).map(|_| None).collect(),
            events,
            stop: Arc::new(AtomicBool::new(false)),
        })
    }

    /// Ask `run` to return (it notices within half a second).
    pub fn stop(&self) {
        self.stop.store(true, Ordering::SeqCst);
    }

    /// A handle that can stop the server from another thread after `run` has
    /// taken the server away (store true into it).
    pub fn stop_flag(&self) -> Arc<AtomicBool> {
        Arc::clone(&self.stop)
    }

    /// Serve until stopped.
    pub fn run(&mut self) {
        while !self.stop.load(Ordering::SeqCst) && !STOP_SIGNAL.load(Ordering::SeqCst) {
            if STATS_SIGNAL.swap(false, Ordering::SeqCst) {
                self.log_stats();
            }

            // @snippet poll_loop
            // Entry 0 is the listening socket; the rest are connected clients.
            let mut fds = vec![sys::PollFd {
                fd: self.listener.as_raw_fd(),
                events: sys::POLLIN,
                revents: 0,
            }];
            let mut owner: Vec<Option<usize>> = vec![None]; // which client each entry is
            for (i, slot) in self.clients.iter().enumerate() {
                if let Some(c) = slot {
                    fds.push(sys::PollFd {
                        fd: c.stream.as_raw_fd(),
                        events: sys::POLLIN,
                        revents: 0,
                    });
                    owner.push(Some(i));
                }
            }

            // Wake up at least twice a second so we notice the stop flag.
            if sys::poll_fds(&mut fds, POLL_MS) <= 0 {
                continue; // timeout or signal: loop and re-check the flags
            }
            // @end

            for (k, p) in fds.iter().enumerate() {
                if p.revents == 0 {
                    continue;
                }
                match owner[k] {
                    None => self.accept_client(),
                    Some(i) => {
                        // Skip it if it was closed (or replaced) meanwhile.
                        let same =
                            matches!(&self.clients[i], Some(c) if c.stream.as_raw_fd() == p.fd);
                        if same {
                            self.client_read(i);
                        }
                    }
                }
            }
        }
    }

    fn log_stats(&self) {
        let st = self.cache.stats();
        log::msg(&format!(
            "stats hits={} misses={} evictions={} size={}/{} policy={}",
            st.hits,
            st.misses,
            st.evictions,
            self.cache.size(),
            self.cache.capacity(),
            self.cache.policy_name()
        ));
    }

    fn accept_client(&mut self) {
        let Ok((stream, _)) = self.listener.accept() else { return };
        let _ = stream.set_nonblocking(true);
        match self.clients.iter_mut().find(|slot| slot.is_none()) {
            Some(slot) => {
                *slot = Some(Client { stream, buf: Vec::new(), subscribed: false, open: true });
            }
            None => {
                // No free slot: tell the client why, then drop it.
                let _ = send_all(&stream, b"ERR too many clients\n");
            }
        }
    }

    // ---------------------------------------------------------- reading

    /// Read what client `i` has sent and act on it.
    fn client_read(&mut self, i: usize) {
        // Take the client out of its slot while we work on it: handling a line
        // needs the cache and the other clients too.
        let Some(mut c) = self.clients[i].take() else { return };
        let mut chunk = [0u8; LINE_BUF_SIZE];
        let room = LINE_BUF_SIZE - c.buf.len();
        match (&c.stream).read(&mut chunk[..room]) {
            Ok(0) => c.open = false, // client hung up
            Ok(n) => {
                c.buf.extend_from_slice(&chunk[..n]);
                self.process_buffer(&mut c);
            }
            Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {}
            Err(e) if e.kind() == std::io::ErrorKind::Interrupted => {}
            Err(_) => c.open = false,
        }
        if c.open {
            self.clients[i] = Some(c); // a closed client is simply dropped here
        }
    }

    /// Pull complete lines out of the client's buffer and handle each one.
    fn process_buffer(&mut self, c: &mut Client) {
        while let Some(end) = c.buf.iter().position(|&b| b == b'\n') {
            let line = String::from_utf8_lossy(&c.buf[..end]).into_owned();
            c.buf.drain(..=end);
            self.handle_line(c, &line);
            if !c.open {
                return; // the handler closed the client
            }
        }
        if c.buf.len() == LINE_BUF_SIZE {
            // Buffer full and still no newline.
            reply(c, "ERR line too long");
            c.open = false;
        }
    }

    // --------------------------------------------------------- commands

    fn handle_line(&mut self, c: &mut Client, line: &str) {
        let cmd = protocol::parse(line);
        let mut close_after = false; // QUIT: answer first, then close
        let answer = match cmd.kind {
            CmdType::Get => match self.cache.get(&cmd.key) {
                Some(value) => format!("HIT {value}"),
                None => {
                    // Miss: read-through. Fetch from the (pretend) backend and remember it.
                    let fetched = backend::fetch(&cmd.key);
                    self.cache.set(&cmd.key, &fetched);
                    format!("MISS {fetched}")
                }
            },
            CmdType::Set => {
                self.cache.set(&cmd.key, &cmd.value);
                "OK".to_string()
            }
            CmdType::Del => if self.cache.delete(&cmd.key) { "OK" } else { "NOTFOUND" }.to_string(),
            CmdType::Stats => {
                let st = self.cache.stats();
                format!(
                    "hits={} misses={} evictions={} size={}/{} policy={} saved_ms={}",
                    st.hits,
                    st.misses,
                    st.evictions,
                    self.cache.size(),
                    self.cache.capacity(),
                    self.cache.policy_name(),
                    st.hits * BACKEND_LATENCY_MS
                )
            }
            CmdType::Dump => {
                let items: Vec<String> =
                    self.cache.dump().iter().map(|e| format!("{}:{}", e.key, e.freq)).collect();
                items.join(" ")
            }
            CmdType::Subscribe => {
                c.subscribed = true;
                "OK".to_string()
            }
            CmdType::Quit => {
                close_after = true;
                "OK".to_string()
            }
            CmdType::Bad => format!("ERR {}", cmd.err),
        };
        // Events come before the reply, like in C (a subscriber sees them first).
        self.send_events(c);
        reply(c, &answer);
        if close_after {
            c.open = false;
        }
    }

    /// Send the queued cache events to every subscriber. `current` is the client
    /// being served: it is not in `self.clients` right now, so it is done by hand.
    fn send_events(&mut self, current: &mut Client) {
        let events = std::mem::take(&mut *self.events.lock().unwrap());
        for (ev, key) in events {
            let line = format!("EVT {} {key}\n", ev.as_str());
            for slot in self.clients.iter_mut() {
                let failed = matches!(slot, Some(o) if o.subscribed && !send_all(&o.stream, line.as_bytes()));
                if failed {
                    *slot = None; // could not reach it: drop it, never stall the cache
                }
            }
            if current.subscribed && current.open && !send_all(&current.stream, line.as_bytes()) {
                current.open = false;
            }
        }
    }
}

impl Drop for Server {
    /// Remove the socket file, so the next start does not find a stale one.
    fn drop(&mut self) {
        let _ = std::fs::remove_file(&self.path);
    }
}
