//! lrulfu: the daemon-side library of the LRU/LFU caching daemon.
//! Standard library only. Same design and behaviour as the Go packages.
//!
//!   cache     the LRU/LFU cache (buckets by use count, arena of nodes)
//!   protocol  turns one line of text into a command
//!   backend   the pretend slow data source
//!   workload  the reproducible request stream (xorshift64 + 4 patterns)
//!   server    the poll() loop that serves clients over a Unix socket
//!   log, daemonize, cli  small helpers for the programs in src/bin
//!   web       the web bridge (JSON, HTTP + SSE) used by src/bin/weblab.rs
//!   sys       the only unsafe code (poll, signals, fork, local time)

pub mod backend;
pub mod cache;
pub mod cli;
pub mod daemonize;
pub mod log;
pub mod protocol;
pub mod server;
pub mod sys;
pub mod web;
pub mod workload;
