//! loadgen: sends a repeatable stream of GET requests to one or more daemons
//! (same as src/loadgen.c).
//!
//!   loadgen --socket PATH [--socket PATH2 ...] [--pattern uniform|zipf|scan|shift]
//!           [--keys N] [--requests N] [--delay-ms N] [--seed N]
//!
//! Every request goes to EVERY socket, so you can point it at an LRU daemon and
//! an LFU daemon and compare them on exactly the same traffic.

use lrulfu::cli::{atol, strtoull};
use lrulfu::workload::{Pattern, Workload};
use std::io::{BufRead, BufReader, Write};
use std::os::unix::net::UnixStream;
use std::process::exit;
use std::time::Duration;

const MAX_SOCKETS: usize = 4;

/// One daemon connection: we write requests and read one-line replies.
struct Conn {
    stream: UnixStream,
    reader: BufReader<UnixStream>,
}

impl Conn {
    fn open(path: &str) -> Option<Conn> {
        let stream = UnixStream::connect(path).ok()?;
        let reader = BufReader::new(stream.try_clone().ok()?);
        Some(Conn { stream, reader })
    }

    /// Send one line and return the reply line (without its newline).
    fn ask(&mut self, line: &str) -> Option<String> {
        self.stream.write_all(line.as_bytes()).ok()?;
        let mut reply = String::new();
        if self.reader.read_line(&mut reply).ok()? == 0 {
            return None; // the daemon closed the connection
        }
        Some(reply.trim_end_matches('\n').to_string())
    }
}

fn usage() -> ! {
    eprintln!(
        "usage: loadgen --socket PATH [--socket PATH2] [--pattern uniform|zipf|scan|shift]\n\
         \x20              [--keys N] [--requests N] [--delay-ms N] [--seed N]"
    );
    exit(1);
}

fn main() {
    let mut paths: Vec<String> = Vec::new();
    let mut pattern = Pattern::Zipf;
    let (mut keys, mut requests, mut delay_ms) = (100_i64, 1000_i64, 0_i64);
    let mut seed: u64 = 42;

    let args: Vec<String> = std::env::args().skip(1).collect();
    let mut i = 0;
    while i < args.len() {
        let Some(v) = args.get(i + 1) else { usage() };
        match args[i].as_str() {
            "--socket" if paths.len() < MAX_SOCKETS => paths.push(v.clone()),
            "--pattern" => match Pattern::from_name(v) {
                Some(p) => pattern = p,
                None => {
                    eprintln!("unknown pattern: {v}");
                    exit(1);
                }
            },
            "--keys" => keys = atol(v),
            "--requests" => requests = atol(v),
            "--delay-ms" => delay_ms = atol(v),
            "--seed" => seed = strtoull(v),
            _ => usage(),
        }
        i += 2;
    }
    if paths.is_empty() || keys < 1 || requests < 0 {
        eprintln!("need at least one --socket, and --keys >= 1");
        exit(1);
    }

    let mut conns: Vec<Conn> = Vec::new();
    for path in &paths {
        match Conn::open(path) {
            Some(conn) => conns.push(conn),
            None => {
                eprintln!("cannot connect to {path}");
                exit(1);
            }
        }
    }

    // For "shift", the hot keys move once, halfway through the run.
    let mut work = Workload::new(pattern, keys as usize, seed, (requests / 2) as usize)
        .expect("keys is at least 1");

    for _ in 0..requests {
        let line = format!("GET key{}\n", work.next_key());
        for (conn, path) in conns.iter_mut().zip(&paths) {
            if conn.ask(&line).is_none() {
                eprintln!("lost connection to {path}");
                exit(1);
            }
        }
        if delay_ms > 0 {
            std::thread::sleep(Duration::from_millis(delay_ms as u64));
        }
    }

    for (conn, path) in conns.iter_mut().zip(&paths) {
        if let Some(reply) = conn.ask("STATS\n") {
            println!("{path}: {reply}");
        }
    }
}
