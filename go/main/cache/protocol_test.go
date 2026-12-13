package cache

import (
	"strings"
	"testing"
)

func TestParseGood(t *testing.T) {
	cases := []struct {
		line string
		want Command
	}{
		{"GET user1", Command{Type: CmdGet, Key: "user1"}},
		{"get user1", Command{Type: CmdGet, Key: "user1"}}, // case-insensitive
		{"SET k hello world", Command{Type: CmdSet, Key: "k", Value: "hello world"}},
		{"DEL k\r", Command{Type: CmdDel, Key: "k"}}, // trailing \r is ignored
		{"  \tGet   k  \t\r\n", Command{Type: CmdGet, Key: "k"}},
		{"STATS", Command{Type: CmdStats}},
		{"DUMP", Command{Type: CmdDump}},
		{"subscribe", Command{Type: CmdSubscribe}},
		{"QUIT", Command{Type: CmdQuit}},
	}
	for _, c := range cases {
		if got := Parse(c.line); got != c.want {
			t.Errorf("Parse(%q) = %+v, want %+v", c.line, got, c.want)
		}
	}
}

func TestParseBad(t *testing.T) {
	cases := []struct{ line, why string }{
		{"", "empty command"},
		{"   ", "empty command"},
		{"FLY away", "unknown command"},
		{"xx", "unknown command"},
		{"GET", "missing key"},
		{"SET onlykey", "missing value"},
		{"GET a b", "too many arguments"},
		{"DEL a b", "too many arguments"},
		{"STATS now", "this command takes no arguments"},
		{"GET " + strings.Repeat("k", 65), "key too long (max 64)"},
		{"SET k " + strings.Repeat("v", 1025), "value too long (max 1024)"},
		{strings.Repeat("a", 1999), "line too long"},
	}
	for _, c := range cases {
		if got := Parse(c.line); got.Type != CmdBad || got.Err != c.why {
			t.Errorf("Parse(%.30q) = %+v, want error %q", c.line, got, c.why)
		}
	}
}

func TestParseLimits(t *testing.T) {
	if got := Parse("GET " + strings.Repeat("k", 64)); got.Type != CmdGet {
		t.Errorf("64-char key rejected: %+v", got)
	}
	if got := Parse("SET k " + strings.Repeat("v", 1024)); got.Type != CmdSet {
		t.Errorf("1024-char value rejected: %+v", got)
	}
	// longest accepted trimmed line is 64+1024+64-1 = 1151 bytes
	long := "SET k " + strings.Repeat("v", 1151-6)
	if got := Parse(long); got.Err != "value too long (max 1024)" {
		t.Errorf("1151-byte line: %+v", got)
	}
	if got := Parse(long + "v"); got.Err != "line too long" {
		t.Errorf("1152-byte line: %+v", got)
	}
}
