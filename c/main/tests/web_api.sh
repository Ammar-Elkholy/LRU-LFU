#!/bin/sh
# Black-box test of the weblab HTTP API (Go or Rust bridge).
# usage: sh tests/web_api.sh [BASE_URL]      (default http://127.0.0.1:8081)
BASE=${1:-http://127.0.0.1:8081}
FAILS=0
TMP=$(mktemp -d) || exit 1
trap 'rm -rf "$TMP"' EXIT

ok()   { printf '  ok   %s\n' "$1"; }
fail() { printf '  FAIL %s\n' "$1"; FAILS=$((FAILS + 1)); }
# check NAME CONDITION-EXIT-CODE
check() { if [ "$2" -eq 0 ]; then ok "$1"; else fail "$1"; fi; }

# get PATH / post PATH BODY -> body in $TMP/out, status in $CODE
get()  { CODE=$(curl -s -o "$TMP/out" -w '%{http_code}' "$BASE$1"); }
post() { CODE=$(curl -s -o "$TMP/out" -w '%{http_code}' -X POST -H 'Content-Type: application/json' -d "$2" "$BASE$1"); }
# jget EXPR : evaluate a JS expression on the JSON in $TMP/out as variable j
jget() { node -e 'const j=JSON.parse(require("fs").readFileSync(process.argv[1],"utf8"));const sd=j.sides||[j.lru,j.lfu].filter(Boolean);const v=eval(process.argv[2]);console.log(typeof v==="object"?JSON.stringify(v):v)' "$TMP/out" "$1" 2>/dev/null; }
has()  { grep -q "$1" "$TMP/out"; }

echo "weblab API test against $BASE"

# health
get /api/health
[ "$CODE" = 200 ] && [ "$(jget 'j.ok')" = true ] && [ -n "$(jget 'j.impl')" ]
check "health ok with impl ($(jget 'j.impl'))" $?

# stop the workload so counters only move when we say so
post /api/config '{"running":false}'
check "config running=false" $([ "$CODE" = 200 ] && echo 0 || echo 1)
sleep 1

# state shape
get /api/state
SHAPE=$(jget '["impl","running","pattern","keys","rate","capacity","seq","sent"].every(k=>k in j) && sd.length>=2 && sd.every(s=>["hits","misses","evictions","size","capacity","policy","saved_ms","dump","last"].every(k=>k in s) && Array.isArray(s.dump))')
[ "$CODE" = 200 ] && [ "$SHAPE" = true ]
check "state has all fields" $?
[ "$(jget 'sd[0].policy+"/"+sd[1].policy')" = "lru/lfu" ]
check "policies start with lru/lfu ($(jget 'sd.length') sides)" $?

# step increases sent by exactly 1
S0=$(jget 'j.sent')
post /api/step ''
S1=$(jget 'j.sent')
[ "$CODE" = 200 ] && [ "$S1" = $((S0 + 1)) ]
check "step: sent $S0 -> $S1" $?

# cmd SET then GET on lru
KEY=t$$
post /api/cmd "{\"line\":\"SET $KEY 1\",\"target\":\"lru\"}"
[ "$CODE" = 200 ] && [ "$(jget 'j.lru')" = OK ] && [ "$(jget '"lfu" in j')" = false ] && [ "$(jget 'Object.keys(j).length')" = 1 ]
check "cmd SET -> OK (lru only)" $?
post /api/cmd "{\"line\":\"GET $KEY\",\"target\":\"lru\"}"
[ "$(jget 'j.lru')" = "HIT 1" ]
check "cmd GET -> HIT 1" $?
post /api/cmd '{"line":"GET zz1","target":"both"}'
[ "$(jget '"lru" in j && "lfu" in j && Object.keys(j).length>=2')" = true ]
check "cmd target both replies from every policy ($(jget 'Object.keys(j).join(",")'))" $?
post /api/cmd '{"line":"","target":"both"}'
[ "$CODE" = 400 ]
check "cmd empty line -> 400" $?

# config validation
post /api/config '{"pattern":"bogus"}'
[ "$CODE" = 400 ] && has '"error"'
check "config bad pattern -> 400 with error" $?
post /api/config '{"keys":0}'
[ "$CODE" = 400 ]
check "config keys=0 -> 400" $?
post /api/config '{"rate":1000}'
[ "$CODE" = 400 ]
check "config rate=1000 -> 400" $?
post /api/config '{"pattern":"shift"}'
[ "$CODE" = 200 ] && [ "$(jget 'j.pattern')" = shift ]
check "config pattern=shift" $?
post /api/config '{"pattern":"zipf"}'
# capacity may be fixed (409) when daemons are external: only 200 or 409 allowed
post /api/config '{"capacity":16}'
[ "$CODE" = 200 ] || [ "$CODE" = 409 ]
check "config capacity -> 200 or 409 ($CODE)" $?

# reset zeroes counters
post /api/step ''
post /api/reset ''
[ "$CODE" = 200 ] && [ "$(jget 'sd.reduce((a,x)=>a+x.hits+x.misses,0)+j.sent')" = 0 ]
check "reset zeroes hits/misses/sent" $?

# unknown route
get /api/nope
[ "$CODE" = 404 ] && has '"error"'
check "unknown route -> 404 JSON" $?

# SSE: state on connect, evt after a step issued during the stream
curl -s -N --max-time 3 "$BASE/api/events" >"$TMP/sse" 2>/dev/null &
SSE=$!
sleep 1
post /api/step ''
post /api/step ''
wait $SSE 2>/dev/null
grep -q '^event: state' "$TMP/sse"
check "SSE has event: state" $?
grep -q '^event: evt' "$TMP/sse"
check "SSE has event: evt after step" $?

if [ "$FAILS" -eq 0 ]; then
    echo "WEB API TESTS PASSED"
else
    echo "WEB API TESTS FAILED ($FAILS)"
    exit 1
fi
