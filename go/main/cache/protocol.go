package cache

import "strings"

// Limits of the wire protocol (same as the C daemon).
const (
	MaxKeyLen   = 64
	MaxValueLen = 1024
	maxLineLen  = MaxKeyLen + MaxValueLen + 64 // a trimmed line must be shorter than this
)

// CmdType is the kind of command in a line.
type CmdType string

const (
	CmdGet       CmdType = "GET"
	CmdSet       CmdType = "SET"
	CmdDel       CmdType = "DEL"
	CmdStats     CmdType = "STATS"
	CmdDump      CmdType = "DUMP"
	CmdSubscribe CmdType = "SUBSCRIBE"
	CmdQuit      CmdType = "QUIT"
	CmdBad       CmdType = "BAD" // Err says why
)

// Command is one parsed line.
type Command struct {
	Type       CmdType
	Key, Value string
	Err        string
}

func bad(why string) Command { return Command{Type: CmdBad, Err: why} }

// isSpace matches C isspace: space, \t, \n, \v, \f, \r.
func isSpace(b byte) bool { return b == ' ' || (b >= '\t' && b <= '\r') }

// skipSpaces drops leading spaces and tabs.
func skipSpaces(s string) string { return strings.TrimLeft(s, " \t") }

// wordLen is the length of the word at the start of s (up to the next space/tab/end).
func wordLen(s string) int {
	n := 0
	for n < len(s) && s[n] != ' ' && s[n] != '\t' {
		n++
	}
	return n
}

// Parse turns one line of text into a Command.
func Parse(line string) Command {
	// Ignore trailing whitespace (including a stray '\r').
	end := len(line)
	for end > 0 && isSpace(line[end-1]) {
		end--
	}
	line = skipSpaces(line[:end])
	if line == "" {
		return bad("empty command")
	}
	if len(line) >= maxLineLen {
		return bad("line too long")
	}

	// @snippet parse
	verbLen := wordLen(line)
	verb := strings.ToUpper(line[:verbLen])
	rest := skipSpaces(line[verbLen:]) // everything after the verb

	// Commands with no arguments.
	switch CmdType(verb) {
	case CmdStats, CmdDump, CmdSubscribe, CmdQuit:
		if rest != "" {
			return bad("this command takes no arguments")
		}
		return Command{Type: CmdType(verb)}
	}

	// Commands that need a key: GET, SET, DEL.
	typ := CmdType(verb)
	if typ != CmdGet && typ != CmdSet && typ != CmdDel {
		return bad("unknown command")
	}
	if rest == "" {
		return bad("missing key")
	}
	keyLen := wordLen(rest)
	if keyLen > MaxKeyLen {
		return bad("key too long (max 64)")
	}
	cmd := Command{Type: typ, Key: rest[:keyLen]}
	// @end

	value := skipSpaces(rest[keyLen:])
	if typ == CmdSet {
		if value == "" {
			return bad("missing value")
		}
		if len(value) > MaxValueLen {
			return bad("value too long (max 1024)")
		}
		cmd.Value = value
	} else if value != "" {
		return bad("too many arguments")
	}
	return cmd
}
