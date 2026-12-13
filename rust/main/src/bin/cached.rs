//! cached: the caching daemon (same as src/cached.c).
//!
//!   cached [--policy lru|lfu] [--capacity N] [--socket PATH] [--daemon --log FILE]
//!
//! Startup order matters: we build the cache and the server FIRST, so any error
//! (bad capacity, socket in use) is printed to the terminal. Only then do we
//! detach into the background.

use lrulfu::cache::Cache;
use lrulfu::cli::atol;
use lrulfu::server::{self, Server};
use lrulfu::{daemonize, log};
use std::process::exit;

fn usage() -> ! {
    eprintln!(
        "usage: cached [--policy lru|lfu] [--capacity N] [--socket PATH]\n\
         \x20             [--daemon --log FILE]"
    );
    exit(1);
}

fn fail(message: &str) -> ! {
    eprintln!("{message}");
    exit(1);
}

fn main() {
    let mut policy = "lru".to_string();
    let mut socket_path = "/tmp/cached-rs.sock".to_string();
    let mut log_path: Option<String> = None;
    let mut capacity: i64 = 5;
    let mut run_as_daemon = false;

    let args: Vec<String> = std::env::args().skip(1).collect();
    let mut i = 0;
    while i < args.len() {
        let value = args.get(i + 1); // None when the flag is the last word
        match (args[i].as_str(), value) {
            ("--policy", Some(v)) => policy = v.clone(),
            ("--capacity", Some(v)) => capacity = atol(v),
            ("--socket", Some(v)) => socket_path = v.clone(),
            ("--log", Some(v)) => log_path = Some(v.clone()),
            ("--daemon", _) => {
                run_as_daemon = true;
                i += 1;
                continue;
            }
            _ => usage(),
        }
        i += 2;
    }

    if capacity < 1 {
        fail("capacity must be at least 1");
    }
    if run_as_daemon && log_path.is_none() {
        fail("--daemon needs --log FILE (a daemon has no terminal to print to)");
    }

    let cache = match Cache::new(capacity as usize, &policy) {
        Ok(cache) => cache,
        Err(_) => fail("cannot create cache (policy must be lru or lfu)"),
    };
    let mut server = match Server::new(&socket_path, cache) {
        Ok(server) => server,
        Err(message) => fail(&message),
    };
    if let Some(path) = &log_path {
        if let Err(e) = log::open(path) {
            fail(&format!("cannot open log file: {e}"));
        }
    }

    server::install_signal_handlers();

    if run_as_daemon {
        if let Err(e) = daemonize::daemonize() {
            fail(&format!("cannot daemonize: {e}"));
        }
    }

    log::msg(&format!("cached started: policy={policy} capacity={capacity} socket={socket_path}"));
    server.run();
    log::msg("cached stopping");
    // `server` is dropped here, which removes the socket file.
}
