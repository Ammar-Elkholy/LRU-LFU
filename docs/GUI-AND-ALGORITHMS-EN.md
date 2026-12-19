# The GUI and the algorithms, explained like you're 6

## 1. What is a cache? (the toy box story)
You love your toys. Your **big toy room** is far away — a long walk (50 ms for the computer, which feels like forever). So you keep a **small toy box** next to your bed. It only fits 16 toys (that's the *capacity*).

- You ask for a toy and it's in the box → **hit** 🎉 (fast!).
- It's not in the box → **miss** 😕. You walk to the big room, grab it, and put it in the box.
- The box is full? You must take one toy **out** first (an **eviction**).

**The only question: which toy do we take out?** Each algorithm answers it differently.

## 2. The five ways to choose

### LRU — "Least Recently Used": the one you forgot about
Toys sit in a line. Played with a toy? Move it to the front. When the box is full, throw out the toy at the **very back** — the one you haven't touched for the longest.
*Good:* simple and fair. *Bad:* if a friend dumps 100 new toys on you for one minute (a **scan**), all your favourites get thrown out.

### LFU — "Least Frequently Used": the boring toy
Keep a **tally** next to each toy: how many times you played. Throw out the toy with the **fewest** tallies (oldest one if tied).
*Good:* your favourites are safe. *Bad:* last year's favourite has 500 tallies and stays forever even if you stopped playing with it.

### LRFU — "Recent AND Frequent": tallies that fade
Like LFU, but every tally slowly **fades** like ink in the sun. A toy played a lot *recently* has a strong score; one played a lot *long ago* has faded. Throw out the lowest score. It's LRU and LFU holding hands. (The fade speed is called lambda, 0.1.)

### 2Q — "Two Queues": the waiting room
New toys first sit in a small **waiting room** (`in`). If you don't ask for them again, they leave quickly. If you ask again, they move to the real **VIP box** (`main`). There's also a notebook (**ghost list**) with the names of toys kicked out of the waiting room — if one of those comes back, it skips straight to VIP.
*Good:* a scan of 100 one-time toys only ever messes up the waiting room.

### ARC — "Adaptive": the box that learns
Two boxes: **T1** (toys seen once) and **T2** (toys seen many times), plus two name-notebooks **B1** and **B2** about toys kicked out of each. If a kicked-out T1 toy gets asked for again, ARC thinks "I need a bigger T1!"; if a T2 one, "bigger T2!". A dial called `target` moves by itself. Nobody has to tune it.

## 3. Quick table
| Name | Throws out | Good at | Bad at |
|---|---|---|---|
| LRU | longest untouched | everyday | scans |
| LFU | fewest plays | popular toys | taste changes |
| LRFU | lowest fading score | in-between | — |
| 2Q | waiting room first | scans | — |
| ARC | whatever `target` says | adapts | more memory |

## 4. How the lab (GUI) works
Open the page (`go run . web 127.0.0.1:8081 -page ../../web/index.html` → http://127.0.0.1:8081). **All five caches get exactly the same requests at the same time**, so you can see who is smartest.

- **Score cards** — one per algorithm: hits, misses, evictions, hit-rate %, and "saved ms" (every hit saves 50 ms).
- **Panels** — the actual box contents, in the order the algorithm sees them. The small **badge** on each key: LFU = `xN` plays; LRFU = score; 2Q = `in`/`main`; ARC = `T1`/`T2`; LRU = none.
- **Hit-rate chart** — a line per algorithm over time.
- **Ticker** — a scrolling list of events (hit, miss, insert, evict) as they happen.
- **Policy toggles** — show/hide any algorithm (remembered in your browser).
- **Leaderboard** — who's winning right now.
- **Workload pattern** — *uniform* (random), *zipf* (a few superstar keys), *scan* (always a new key), *shift* (superstars change over time).
- **Capacity / keys / rate** — box size, how many different keys exist, requests per second. Play/pause too.
- **Scenarios** — one click: reset, then 1000 requests of a pattern.
- **Bursts** — +10 / +100 / +1000 / +5000 requests instantly.
- **Replay box** — type your own key list (`a b c a a d`) and send it to all or one algorithm.
- **Target selector** — send manual commands to one cache or all.

## 5. Two modes
- **Live Go bridge** (when you run `go run . web`): the page talks to Go through `/api/state`, `/api/config`, `/api/step`, `/api/cmd`, `/api/reset`, and listens to `/api/events` (SSE = the server pushes updates, the page doesn't have to keep asking).
- **Demo** (opening the HTML file directly, or if `/api/health` fails): the page runs the same five algorithms in JavaScript. The numbers are identical (tested).

## 6. Try this
1. Scenario **scan** → everybody 0%. (No toy ever repeats!)
2. Scenario **zipf** → LFU/2Q/ARC beat LRU.
3. Scenario **shift** → LFU drops, ARC/LRFU/2Q adapt.
4. Replay `a b c d e a a a` with small capacity and watch the badges change.
