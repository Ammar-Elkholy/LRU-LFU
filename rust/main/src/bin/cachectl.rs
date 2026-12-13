//! cachectl: command-line client for the daemon (same as src/cachectl.c).
//!
//!   cachectl [--socket PATH] get KEY | set KEY VALUE | del KEY | stats | dump
//!
//! Joins its arguments into one line, sends it, prints the one-line reply.
//! Exit status: 0 on success, 1 if the daemon answered ERR or is unreachable.

use std::io::{Read, Write};
use std::os::unix::net::UnixStream;
use std::process::exit;

const LINE_MAX: usize = 2048;
const REPLY_MAX: usize = 8192;

fn fail(message: &str) -> ! {
    eprintln!("{message}");
    exit(1);
}

fn main() {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let mut socket_path = "/tmp/cached-rs.sock".to_string();
    let mut first = 0;
    if args.len() >= 2 && args[0] == "--socket" {
        socket_path = args[1].clone();
        first = 2;
    }
    if first >= args.len() {
        fail("usage: cachectl [--socket PATH] get KEY | set KEY VALUE | del KEY | stats | dump");
    }

    // Build "WORD WORD WORD\n" from the remaining arguments.
    let mut line = args[first..].join(" ");
    if line.len() + 2 >= LINE_MAX {
        fail("command too long");
    }
    line.push('\n');

    let mut stream = match UnixStream::connect(&socket_path) {
        Ok(stream) => stream,
        Err(_) => fail(&format!("cannot connect to {socket_path} (is cached running?)")),
    };
    if let Err(e) = stream.write_all(line.as_bytes()) {
        fail(&format!("write: {e}"));
    }

    // Read until the reply's newline.
    let mut reply = Vec::new();
    let mut chunk = [0u8; 1024];
    while reply.len() < REPLY_MAX - 1 {
        match stream.read(&mut chunk) {
            Ok(n) if n > 0 => reply.extend_from_slice(&chunk[..n]),
            _ => break,
        }
        if reply.contains(&b'\n') {
            break;
        }
    }

    let text = String::from_utf8_lossy(&reply);
    print!("{text}");
    if !text.ends_with('\n') {
        println!();
    }
    if text.starts_with("ERR") {
        exit(1);
    }
}
