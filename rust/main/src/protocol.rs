//! Turns one line of text into a Command. Mirrors src/protocol.c exactly:
//! same limits, same error strings.

/// Longest key, longest value (in bytes).
pub const MAX_KEY_LEN: usize = 64;
pub const MAX_VALUE_LEN: usize = 1024;
/// A trimmed line must be SHORTER than this (1152 bytes or more is too long).
const MAX_LINE_LEN: usize = MAX_KEY_LEN + MAX_VALUE_LEN + 64;

/// The kind of command in a line.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum CmdType {
    Get,
    Set,
    Del,
    Stats,
    Dump,
    Subscribe,
    Quit,
    Bad, // `err` says why
}

/// One parsed line. `key`/`value` are empty when not used; `err` is "" unless Bad.
#[derive(Clone, Debug, PartialEq, Eq)]
// @snippet command_struct
pub struct Command {
    pub kind: CmdType,
    pub key: String,
    pub value: String,
    pub err: &'static str,
}
// @end

fn command(kind: CmdType) -> Command {
    Command { kind, key: String::new(), value: String::new(), err: "" }
}

fn bad(why: &'static str) -> Command {
    Command { err: why, ..command(CmdType::Bad) }
}

/// Same as C isspace: space, \t, \n, \v, \f, \r.
fn is_space(b: u8) -> bool {
    b == b' ' || (b'\t'..=b'\r').contains(&b)
}

/// Skip spaces/tabs.
fn skip_spaces(s: &str) -> &str {
    s.trim_start_matches([' ', '\t'])
}

/// Length of the word at the start of s (up to the next space/tab/end).
fn word_len(s: &str) -> usize {
    s.find([' ', '\t']).unwrap_or(s.len())
}

/// Turn one line of text into a Command.
// @snippet parse_head
pub fn parse(line: &str) -> Command {
    // Ignore trailing whitespace (including a stray '\r').
    let mut end = line.len();
    while end > 0 && is_space(line.as_bytes()[end - 1]) {
        end -= 1;
    }
    let line = skip_spaces(&line[..end]);
    if line.is_empty() {
        return bad("empty command");
    }
    if line.len() >= MAX_LINE_LEN {
        return bad("line too long");
    }

    let verb_len = word_len(line);
    let verb = &line[..verb_len];
    let rest = skip_spaces(&line[verb_len..]); // everything after the verb

    // @end
    // Commands with no arguments.
    let no_args = [
        ("STATS", CmdType::Stats),
        ("DUMP", CmdType::Dump),
        ("SUBSCRIBE", CmdType::Subscribe),
        ("QUIT", CmdType::Quit),
    ];
    for (name, kind) in no_args {
        if verb.eq_ignore_ascii_case(name) {
            if !rest.is_empty() {
                return bad("this command takes no arguments");
            }
            return command(kind);
        }
    }

    // Commands that need a key: GET, SET, DEL.
    let kind = if verb.eq_ignore_ascii_case("GET") {
        CmdType::Get
    } else if verb.eq_ignore_ascii_case("SET") {
        CmdType::Set
    } else if verb.eq_ignore_ascii_case("DEL") {
        CmdType::Del
    } else {
        return bad("unknown command");
    };

    if rest.is_empty() {
        return bad("missing key");
    }
    let key_len = word_len(rest);
    if key_len > MAX_KEY_LEN {
        return bad("key too long (max 64)");
    }
    let mut cmd = command(kind);
    cmd.key = rest[..key_len].to_string();

    let value = skip_spaces(&rest[key_len..]);
    if kind == CmdType::Set {
        if value.is_empty() {
            return bad("missing value");
        }
        if value.len() > MAX_VALUE_LEN {
            return bad("value too long (max 1024)");
        }
        cmd.value = value.to_string();
    } else if !value.is_empty() {
        return bad("too many arguments");
    }
    cmd
}

#[cfg(test)]
mod tests {
    use super::*;

    fn ok(kind: CmdType, key: &str, value: &str) -> Command {
        Command { kind, key: key.to_string(), value: value.to_string(), err: "" }
    }

    #[test]
    fn good_lines() {
        let cases = [
            ("GET user1", ok(CmdType::Get, "user1", "")),
            ("get user1", ok(CmdType::Get, "user1", "")), // case-insensitive
            ("SET k hello world", ok(CmdType::Set, "k", "hello world")), // value keeps spaces
            ("DEL k\r", ok(CmdType::Del, "k", "")),       // trailing \r is ignored
            ("  \tGet   k  \t\r\n", ok(CmdType::Get, "k", "")),
            ("STATS", ok(CmdType::Stats, "", "")),
            ("DUMP", ok(CmdType::Dump, "", "")),
            ("subscribe", ok(CmdType::Subscribe, "", "")),
            ("QUIT", ok(CmdType::Quit, "", "")),
        ];
        for (line, want) in cases {
            assert_eq!(parse(line), want, "line {line:?}");
        }
    }

    #[test]
    fn bad_lines() {
        let long_line = "a".repeat(1999);
        let key65 = format!("GET {}", "k".repeat(65));
        let value1025 = format!("SET k {}", "v".repeat(1025));
        let cases = [
            ("", "empty command"),
            ("   ", "empty command"),
            ("FLY away", "unknown command"),
            ("xx", "unknown command"),
            ("GET", "missing key"),
            ("SET onlykey", "missing value"),
            ("GET a b", "too many arguments"),
            ("DEL a b", "too many arguments"),
            ("STATS now", "this command takes no arguments"),
            (key65.as_str(), "key too long (max 64)"),
            (value1025.as_str(), "value too long (max 1024)"),
            (long_line.as_str(), "line too long"),
        ];
        for (line, why) in cases {
            let got = parse(line);
            assert!(got.kind == CmdType::Bad && got.err == why, "{:.30?} gave {:?}", line, got);
        }
    }

    #[test]
    fn limits() {
        assert_eq!(parse(&format!("GET {}", "k".repeat(64))).kind, CmdType::Get);
        assert_eq!(parse(&format!("SET k {}", "v".repeat(1024))).kind, CmdType::Set);
        // the longest accepted trimmed line is 64+1024+64-1 = 1151 bytes
        let long = format!("SET k {}", "v".repeat(1151 - 6));
        assert_eq!(parse(&long).err, "value too long (max 1024)");
        assert_eq!(parse(&format!("{long}v")).err, "line too long");
    }
}
