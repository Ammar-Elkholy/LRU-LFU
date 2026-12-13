//! The classic "become a daemon" recipe (same as src/daemonize.c):
//!   1. fork()   - the parent exits, so the shell gets its prompt back.
//!   2. setsid() - new session: no terminal, Ctrl-C can no longer reach us.
//!   3. point stdin/stdout/stderr at /dev/null (log lines go to the log file).
//! No chdir("/"): a relative --socket path keeps meaning what the user typed.

use crate::sys;
use std::fs::OpenOptions;
use std::os::unix::io::AsRawFd;

/// Detach from the terminal. Only the child returns (Ok); the parent exits.
// @snippet recipe
pub fn daemonize() -> Result<(), String> {
    let pid = sys::fork_process();
    if pid < 0 {
        return Err("fork failed".to_string());
    }
    if pid > 0 {
        sys::exit_now(0); // parent: leave without running cleanup code
    }
    if !sys::new_session() {
        return Err("setsid failed".to_string());
    }
    // @end
    let devnull = OpenOptions::new()
        .read(true)
        .write(true)
        .open("/dev/null")
        .map_err(|e| format!("cannot open /dev/null: {e}"))?;
    for std_fd in 0..=2 {
        sys::copy_fd(devnull.as_raw_fd(), std_fd);
    }
    if devnull.as_raw_fd() <= 2 {
        std::mem::forget(devnull); // it IS one of the standard fds: keep it open
    }
    Ok(())
}
