//! weblab: the web bridge between a browser GUI and the LRU/LFU daemons.
//!
//!   weblab [--addr HOST:PORT] [--lru-socket P --lfu-socket P | --spawn]
//!          [--capacity N] [--keys N] [--rate R] [--pattern NAME] [--seed N]
//!
//! With no socket flags it starts its own daemons inside this process, on
//! private temporary sockets that are removed on exit.

use lrulfu::server::{self, STOP_SIGNAL};
use lrulfu::web::bridge::{Bridge, Options};
use lrulfu::web::http::HttpServer;
use lrulfu::web::INDEX_HTML;
use std::process::exit;
use std::sync::atomic::Ordering;
use std::time::Duration;

fn fail(msg: &str) -> ! {
    eprintln!("weblab: {msg}");
    exit(1);
}

fn usage() -> ! {
    eprintln!(
        "usage: weblab [--addr HOST:PORT] [--lru-socket P --lfu-socket P | --spawn]\n\
         \x20             [--capacity N] [--keys N] [--rate R] [--pattern NAME] [--seed N]"
    );
    exit(2);
}

/// Parse a numeric flag value or give up with a clear message.
fn num<T: std::str::FromStr>(flag: &str, v: &str) -> T {
    v.parse().unwrap_or_else(|_| fail(&format!("bad value for {flag}: {v}")))
}

fn main() {
    let mut addr = "127.0.0.1:8082".to_string();
    let mut o = Options {
        lru_socket: String::new(),
        lfu_socket: String::new(),
        capacity: 16,
        keys: 60,
        rate: 10.0,
        pattern: "zipf".to_string(),
        seed: 42,
        index: INDEX_HTML,
    };
    let mut spawn = false;

    // Accepts "--flag value" and "--flag=value".
    let args: Vec<String> = std::env::args().skip(1).collect();
    let mut i = 0;
    while i < args.len() {
        let (flag, inline) = match args[i].split_once('=') {
            Some((f, v)) => (f.to_string(), Some(v.to_string())),
            None => (args[i].clone(), None),
        };
        i += 1;
        if flag == "--spawn" {
            spawn = true;
            continue;
        }
        let value = match inline {
            Some(v) => v,
            None if i < args.len() => {
                i += 1;
                args[i - 1].clone()
            }
            None => usage(),
        };
        match flag.as_str() {
            "--addr" => addr = value,
            "--lru-socket" => o.lru_socket = value,
            "--lfu-socket" => o.lfu_socket = value,
            "--capacity" => o.capacity = num(&flag, &value),
            "--keys" => o.keys = num(&flag, &value),
            "--rate" => o.rate = num(&flag, &value),
            "--pattern" => o.pattern = value,
            "--seed" => o.seed = num(&flag, &value),
            _ => usage(),
        }
    }
    if o.lru_socket.is_empty() != o.lfu_socket.is_empty() {
        fail("give both --lru-socket and --lfu-socket, or neither");
    }
    if spawn && !o.lru_socket.is_empty() {
        fail("--spawn cannot be combined with socket flags");
    }

    // SIGINT/SIGTERM set STOP_SIGNAL; SIGPIPE is ignored (a browser can vanish mid-write).
    server::install_signal_handlers();

    let bridge = Bridge::new(o).unwrap_or_else(|e| fail(&e));
    if let Err(e) = HttpServer::bind(addr.as_str(), bridge.clone()) {
        bridge.close();
        fail(&format!("cannot listen on {addr}: {e}"));
    }
    println!("weblab listening on http://{addr}");

    while !STOP_SIGNAL.load(Ordering::SeqCst) {
        std::thread::sleep(Duration::from_millis(100));
    }
    bridge.close(); // ends SSE streams, stops spawned daemons, removes their sockets
}
