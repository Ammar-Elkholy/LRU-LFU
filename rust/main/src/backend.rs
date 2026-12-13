//! The pretend slow data source.

/// The pretend delay of the slow data source, in milliseconds.
pub const BACKEND_LATENCY_MS: u64 = 50;

/// The value of a key is "value-of-<key>".
pub fn fetch(key: &str) -> String {
    format!("value-of-{key}")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn fetch_makes_value_of_key() {
        assert_eq!(fetch("k"), "value-of-k");
        assert_eq!(BACKEND_LATENCY_MS, 50);
    }
}
