#!/bin/sh
# integration.sh - starts a real daemon and drives it with cachectl.
# Run with:  make integration (in c/main)   (needs bin/cached and bin/cachectl built)
#   CACHED=../../go/main/bin/cached sh tests/integration.sh   (same test against the Go or Rust daemon, run from c/main)
cd "$(dirname "$0")/.." || exit 1

SOCK=/tmp/cached-itest-$$.sock
LOG=/tmp/cached-itest-$$.log
CTL="bin/cachectl --socket $SOCK"
FAILS=0
CACHED=${CACHED:-bin/cached}      # daemon under test: C by default, or the Go / Rust build

check() {      # check "description" "expected" "actual"
    if [ "$2" = "$3" ]; then echo "  ok   $1"
    else echo "  FAIL $1 (expected '$2', got '$3')"; FAILS=$((FAILS + 1)); fi
}

$CACHED --policy lru --capacity 3 --socket $SOCK --daemon --log $LOG
sleep 0.5
PID=$(lsof -t "$SOCK" 2>/dev/null | head -1)

check "set"                        "OK"             "$($CTL set a 1)"
check "get hit"                    "HIT 1"          "$($CTL get a)"
check "get unknown key is a miss"  "MISS value-of-b" "$($CTL get b)"
check "...and then a hit"          "HIT value-of-b" "$($CTL get b)"
$CTL get c >/dev/null
check "dump (victim first)"        "a:0 b:0 c:0"    "$($CTL dump)"
$CTL get d >/dev/null                                   # 4th key: evicts a
check "oldest key evicted"         "b:0 c:0 d:0"    "$($CTL dump)"
check "del"                        "OK"             "$($CTL del b)"
check "del again"                  "NOTFOUND"       "$($CTL del b)"
check "value with spaces"          "OK"             "$($CTL set s hello big world)"
check "value with spaces back"     "HIT hello big world" "$($CTL get s)"

echo "  -- bad input"
check "garbage command"            "ERR unknown command" "$($CTL xx)"
LONGKEY=$(printf 'k%.0s' $(seq 1 70))
check "key too long"               "ERR key too long (max 64)" "$($CTL get $LONGKEY)"
check "daemon still alive"         "OK"             "$($CTL set z 1)"
NC=/usr/bin/nc
if [ -x $NC ] && $NC -h 2>&1 | grep -q -- "-U"; then
    HUGE=$(head -c 5000 /dev/zero | tr '\0' a)
    R=$(printf '%s' "$HUGE" | $NC -U -w 1 $SOCK)
    check "5000-byte line rejected"  "ERR line too long" "$R"
    check "daemon still alive (2)"   "OK"             "$($CTL set z 2)"
fi

echo "  -- startup errors"
$CACHED --capacity 0 --socket /tmp/never.sock 2>/dev/null; check "capacity 0 refused"    "1" "$?"
$CACHED --policy fifo --socket /tmp/never.sock 2>/dev/null; check "unknown policy refused" "1" "$?"
$CACHED --socket $SOCK 2>/dev/null;                       check "second daemon refused"  "1" "$?"

echo "  -- shutdown"
kill -USR1 "$PID"; sleep 0.7
check "SIGUSR1 logs stats"         "1"              "$(grep -c ' stats hits=' $LOG)"
kill -TERM "$PID"; sleep 1
[ -e $SOCK ] && GONE=no || GONE=yes
check "socket file removed"        "yes"            "$GONE"
check "log says stopping"          "1"              "$(grep -c 'cached stopping' $LOG)"

rm -f $LOG
if [ $FAILS -eq 0 ]; then echo "INTEGRATION TESTS PASSED"; else echo "$FAILS FAILED"; exit 1; fi
