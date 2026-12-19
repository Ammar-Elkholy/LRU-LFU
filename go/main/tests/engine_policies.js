// Checks the in-browser demo engine (inside go/web/index.html) against the Go caches.
// usage: node tests/engine_policies.js
// The golden numbers are the ones in go/cache/golden_test.go: 2000 requests, keys 60,
// capacity 16, seed 42. If a policy is changed in Go, change its port in index.html too.
const fs = require("fs");
const path = require("path");
const html = fs.readFileSync(path.join(__dirname, "..", "web", "index.html"), "utf8");
const src = html.split("<script>").map(s => s.split("</script>")[0]).find(s => /var Engine\s*=/.test(s));
if (!src) { console.error("engine script not found in index.html"); process.exit(1); }
const Engine = new Function(src + "; return Engine;")();

const golden = {
  zipf:    { lru: 1239, lfu: 1397, lrfu: 1269, "2q": 1290, arc: 1291 },
  scan:    { lru: 0, lfu: 0, lrfu: 0, "2q": 0, arc: 0 },
  shift:   { lru: 1228, lfu: 1123, lrfu: 1246, "2q": 1249, arc: 1246 },
  uniform: { lru: 538, lfu: 535, lrfu: 541, "2q": 548, arc: 537 },
};
let fails = 0;
const check = (name, ok, extra) => { console.log((ok ? "  ok   " : "  FAIL ") + name + (ok ? "" : "  " + extra)); if (!ok) fails++; };

for (const [pattern, want] of Object.entries(golden)) {
  for (const policy of Object.keys(want)) {
    const d = Engine.createDaemon(policy, 16), w = Engine.createWorkload(pattern, 60, 42, 300);
    for (let i = 0; i < 2000; i++) d.handle("GET key" + w.next());
    const s = d.cache.stats();
    check(`${pattern}/${policy} hits == Go`, s.hits === want[policy] && s.hits + s.misses === 2000, `got ${s.hits}, want ${want[policy]}`);
  }
}

// invariants under random SET/GET/DEL
for (const policy of ["lru", "lfu", "lrfu", "2q", "arc"]) {
  const d = Engine.createDaemon(policy, 5);
  let seed = 7, bad = "";
  const rnd = n => (seed = (seed * 1103515245 + 12345) & 0x7fffffff) % n;
  for (let i = 0; i < 3000 && !bad; i++) {
    const k = "k" + rnd(12), op = rnd(3);
    d.handle(op === 0 ? `SET ${k} v` : op === 1 ? `GET ${k}` : `DEL ${k}`);
    const dump = d.cache.dump(), keys = dump.map(e => e.key), st = d.cache.stats();
    if (st.size > 5) bad = "size > capacity at op " + i;
    else if (keys.length !== st.size) bad = "dump length != size at op " + i;
    else if (new Set(keys).size !== keys.length) bad = "duplicate key in dump at op " + i;
  }
  check(`${policy} invariants`, !bad, bad);
}
console.log(fails ? `${fails} FAILED` : "ENGINE TESTS PASSED");
process.exit(fails ? 1 : 0);
