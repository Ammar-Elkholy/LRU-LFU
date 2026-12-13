//! Number parsing for command lines, with C's forgiving rules:
//! garbage gives 0 and trailing junk is ignored ("12abc" is 12).

/// Like C's atol.
pub fn atol(text: &str) -> i64 {
    let text = text.trim_start();
    let (negative, digits) = match text.strip_prefix('-') {
        Some(rest) => (true, rest),
        None => (false, text.strip_prefix('+').unwrap_or(text)),
    };
    let mut n: i64 = 0;
    for b in digits.bytes().take_while(u8::is_ascii_digit) {
        n = n.saturating_mul(10).saturating_add((b - b'0') as i64);
    }
    if negative {
        -n
    } else {
        n
    }
}

/// Like C's strtoull(text, NULL, 10).
pub fn strtoull(text: &str) -> u64 {
    let text = text.trim_start();
    let mut n: u64 = 0;
    for b in text.strip_prefix('+').unwrap_or(text).bytes().take_while(u8::is_ascii_digit) {
        n = n.saturating_mul(10).saturating_add((b - b'0') as u64);
    }
    n
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn atol_like_c() {
        assert_eq!(atol("5"), 5);
        assert_eq!(atol("  12abc"), 12);
        assert_eq!(atol("abc"), 0);
        assert_eq!(atol("-3"), -3);
        assert_eq!(atol(""), 0);
        assert_eq!(strtoull("42"), 42);
        assert_eq!(strtoull("x"), 0);
    }
}
