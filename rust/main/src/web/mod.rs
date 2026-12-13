//! The web bridge ("weblab"): drives an LRU and an LFU daemon with one
//! workload and serves a browser GUI over HTTP + Server-Sent Events.
//! Same behaviour as the Go weblab package.
//!
//!   json    a tiny JSON writer and parser
//!   bridge  the two daemon connections, the workload, config rules
//!   http    the hand-written HTTP/1.1 server and the routes

pub mod bridge;
pub mod http;
pub mod json;

// @snippet embed
/// The GUI page served at GET / (copy of rust/gui/lab.html).
pub const INDEX_HTML: &str = include_str!("../index.html");
// @end
