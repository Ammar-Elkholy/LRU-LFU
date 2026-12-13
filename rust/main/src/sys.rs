//! The ONLY file with `unsafe`. The standard library has no poll(), no signals,
//! no fork() and no local-time conversion, so we declare the few C functions we
//! need and wrap each one in a small safe function. The cache never sees this.

use std::os::raw::{c_char, c_int, c_long};

// ---- signal numbers (SIGUSR1 differs between macOS and Linux) ----------------
pub const SIGHUP: i32 = 1;
pub const SIGINT: i32 = 2;
pub const SIGPIPE: i32 = 13;
pub const SIGTERM: i32 = 15;
#[cfg(target_os = "macos")]
pub const SIGUSR1: i32 = 30;
#[cfg(not(target_os = "macos"))]
pub const SIGUSR1: i32 = 10;

pub const POLLIN: i16 = 0x1;
pub const POLLOUT: i16 = 0x4;

/// Same layout as C's `struct pollfd`.
#[repr(C)]
pub struct PollFd {
    pub fd: c_int,
    pub events: i16,
    pub revents: i16,
}

/// C's `struct tm` (the fields we do not read are still needed for the layout).
#[repr(C)]
struct Tm {
    sec: c_int,
    min: c_int,
    hour: c_int,
    mday: c_int,
    mon: c_int,
    year: c_int,
    wday: c_int,
    yday: c_int,
    isdst: c_int,
    gmtoff: c_long,
    zone: *const c_char,
}

#[cfg(target_os = "macos")]
type NfdsT = u32;
#[cfg(not(target_os = "macos"))]
type NfdsT = std::os::raw::c_ulong;

// @snippet extern_c
extern "C" {
    fn poll(fds: *mut PollFd, nfds: NfdsT, timeout: c_int) -> c_int;
    fn signal(sig: c_int, handler: usize) -> usize;
    fn fork() -> c_int;
    fn setsid() -> c_int;
    fn dup2(old: c_int, new: c_int) -> c_int;
    fn _exit(code: c_int) -> !;
    fn time(out: *mut i64) -> i64;
    fn localtime_r(t: *const i64, out: *mut Tm) -> *mut Tm;
}
// @end

// @snippet safe_wrapper
/// Wait until one of `fds` is ready or `timeout_ms` passes. Returns how many
/// are ready (0 = timeout, negative = error such as "a signal arrived").
pub fn poll_fds(fds: &mut [PollFd], timeout_ms: i32) -> i32 {
    // SAFETY: the pointer and length come from one valid slice.
    unsafe { poll(fds.as_mut_ptr(), fds.len() as NfdsT, timeout_ms) }
}
// @end

/// Wait up to `timeout_ms` until `fd` can take more data.
pub fn wait_writable(fd: i32, timeout_ms: i32) {
    let mut one = [PollFd { fd, events: POLLOUT, revents: 0 }];
    poll_fds(&mut one, timeout_ms);
}

/// Run `handler` when `sig` arrives. The handler may only touch atomics.
pub fn on_signal(sig: i32, handler: extern "C" fn(i32)) {
    // SAFETY: signal() with a valid extern "C" function pointer.
    unsafe { signal(sig, handler as usize) };
}

/// Ignore `sig` completely (SIG_IGN is the value 1).
pub fn ignore_signal(sig: i32) {
    // SAFETY: signal() with SIG_IGN.
    unsafe { signal(sig, 1) };
}

// @snippet fork_wrapper
/// Split into two processes. Returns the child's pid in the parent, 0 in the
/// child, negative on error. Only call this while the program has one thread.
pub fn fork_process() -> i32 {
    // SAFETY: plain fork(); the caller promises there are no other threads.
    unsafe { fork() }
}
// @end

/// Start a new session (detach from the terminal). True on success.
pub fn new_session() -> bool {
    // SAFETY: setsid() takes no arguments.
    unsafe { setsid() >= 0 }
}

/// Make file descriptor `new` a copy of `old`.
pub fn copy_fd(old: i32, new: i32) {
    // SAFETY: dup2() on plain integers.
    unsafe { dup2(old, new) };
}

/// Leave at once without running destructors (the forked parent uses this).
pub fn exit_now(code: i32) -> ! {
    // SAFETY: _exit() never returns.
    unsafe { _exit(code) }
}

/// The current local date and time: (year, month, day, hour, minute, second).
pub fn local_time() -> (i32, i32, i32, i32, i32, i32) {
    // SAFETY: time() and localtime_r() only write into the values we pass.
    unsafe {
        let now = time(std::ptr::null_mut());
        let mut tm = Tm {
            sec: 0,
            min: 0,
            hour: 0,
            mday: 0,
            mon: 0,
            year: 0,
            wday: 0,
            yday: 0,
            isdst: 0,
            gmtoff: 0,
            zone: std::ptr::null(),
        };
        localtime_r(&now, &mut tm);
        (tm.year + 1900, tm.mon + 1, tm.mday, tm.hour, tm.min, tm.sec)
    }
}
