//! A tiny timestamped logger: `[YYYY-MM-DD HH:MM:SS] message`.
//! Goes to the log file if `open` was called, otherwise to stdout.

use crate::sys;
use std::fs::{File, OpenOptions};
use std::io::Write;
use std::sync::Mutex;

static LOG_FILE: Mutex<Option<File>> = Mutex::new(None);

/// Append to this file from now on.
pub fn open(path: &str) -> std::io::Result<()> {
    let file = OpenOptions::new().create(true).append(true).open(path)?;
    *LOG_FILE.lock().unwrap() = Some(file);
    Ok(())
}

/// Write one line. Every line is written out at once, so it survives a crash.
pub fn msg(text: &str) {
    let (y, mo, d, h, mi, s) = sys::local_time();
    let line = format!("[{y:04}-{mo:02}-{d:02} {h:02}:{mi:02}:{s:02}] {text}\n");
    match LOG_FILE.lock().unwrap().as_mut() {
        Some(file) => {
            let _ = file.write_all(line.as_bytes());
        }
        None => {
            let mut out = std::io::stdout();
            let _ = out.write_all(line.as_bytes());
            let _ = out.flush();
        }
    }
}
