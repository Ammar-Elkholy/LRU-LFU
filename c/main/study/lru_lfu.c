/* lru_lfu.c - LRU and LFU caching in ONE file, to read and discuss top to bottom.
 *
 *   cc -std=c11 -Wall -Wextra -o lru_lfu study/lru_lfu.c && ./lru_lfu
 *
 * A cache is a small, fast store in front of a slow source. It holds only
 * `capacity` items. When it is FULL and a new item arrives, one old item must
 * be EVICTED (thrown out). The eviction policy decides which one:
 *
 *   LRU  Least Recently Used     the item nobody touched for the longest time
 *   LFU  Least Frequently Used   the item used the fewest times
 *                                (tie: the one that has waited longest)
 *
 * THE ONE IDEA THIS FILE IS BUILT ON
 * Keep every item in "buckets". A bucket holds the items that have been used
 * the same number of times, ordered newest -> oldest:
 *
 *   lowest -> [used 1x: D C] <-> [used 2x: A] <-> [used 5x: B] ...
 *
 * The victim is ALWAYS the oldest item of the lowest bucket. Both policies
 * differ in one line only: what happens to an item when it is used.
 *   LRU: it goes to the front (newest) of the SAME bucket.   (one bucket total)
 *   LFU: it moves to the NEXT bucket (used n -> n+1 times).
 * Every step only moves a few pointers, so each operation is O(1).
 *
 * Parts of this file:  1. data structures   2. buckets   3. hash table lookup
 *                      4. the cache API     5. demo + self-test (main)
 */
#include <assert.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

/* ---------------------------------------------------------------- 1. data */

typedef enum { LRU, LFU } Policy;

typedef struct Bucket Bucket;

typedef struct Entry {
    char         *key, *value;
    struct Entry *chain;            /* next entry in the same hash slot */
    Bucket       *bucket;           /* the bucket this entry is in */
    struct Entry *newer, *older;    /* neighbours inside that bucket */
} Entry;

struct Bucket {
    unsigned freq;                  /* how many times its entries were used */
    Entry   *newest, *oldest;
    Bucket  *lower, *higher;        /* neighbouring buckets, sorted by freq */
};

typedef struct {
    Policy         policy;
    size_t         capacity, size;
    Entry        **slots;           /* hash table: array of chains */
    size_t         nslots;          /* fixed: 2 x capacity, so chains stay short */
    Bucket        *lowest;          /* bucket with the smallest freq */
    unsigned long  hits, misses, evictions;
} Cache;

/* ---------------------------------------------------------------- 2. buckets */

/* Put e at the front (newest end) of bucket b. */
static void bucket_push(Bucket *b, Entry *e)
{
    e->bucket = b;
    e->newer = NULL;
    e->older = b->newest;
    if (b->newest) b->newest->newer = e; else b->oldest = e;
    b->newest = e;
}

/* Take e out of its bucket. */
static void entry_unlink(Entry *e)
{
    Bucket *b = e->bucket;
    if (e->newer) e->newer->older = e->older; else b->newest = e->older;
    if (e->older) e->older->newer = e->newer; else b->oldest = e->newer;
}

/* Remove a bucket that has become empty (no entries left). */
static void bucket_drop_if_empty(Cache *c, Bucket *b)
{
    if (b->newest)
        return;
    if (b->lower)  b->lower->higher = b->higher; else c->lowest = b->higher;
    if (b->higher) b->higher->lower = b->lower;
    free(b);
}

/* The bucket for `freq` that sits right after `after` (NULL = at the bottom).
 * It is created if it does not exist yet. NULL if out of memory. */
static Bucket *bucket_after(Cache *c, Bucket *after, unsigned freq)
{
    Bucket *next = after ? after->higher : c->lowest;
    if (next && next->freq == freq)
        return next;

    Bucket *b = calloc(1, sizeof *b);
    if (!b)
        return NULL;
    b->freq = freq;
    b->lower = after;
    b->higher = next;
    if (next) next->lower = b;
    if (after) after->higher = b; else c->lowest = b;
    return b;
}

/* An entry was just used. THIS is where LRU and LFU differ. */
static void touch(Cache *c, Entry *e)
{
    Bucket *old = e->bucket;
    Bucket *dest = old;                              /* LRU: stay in the same bucket ... */
    if (c->policy == LFU) {
        dest = bucket_after(c, old, old->freq + 1);  /* LFU: move up one bucket */
        if (!dest)
            return;                                  /* out of memory: skip the count */
    }
    entry_unlink(e);
    bucket_push(dest, e);                            /* ... at the newest end */
    if (dest != old)
        bucket_drop_if_empty(c, old);
}

/* ---------------------------------------------------------------- 3. hash table */

static size_t slot_of(const Cache *c, const char *key)   /* djb2 string hash */
{
    size_t h = 5381;
    for (; *key; key++)
        h = h * 33 + (unsigned char)*key;
    return h % c->nslots;
}

static Entry *find(const Cache *c, const char *key)
{
    for (Entry *e = c->slots[slot_of(c, key)]; e; e = e->chain)
        if (strcmp(e->key, key) == 0)
            return e;
    return NULL;
}

/* Remove e from the hash table, its bucket, and memory. */
static void destroy_entry(Cache *c, Entry *e)
{
    Entry **link = &c->slots[slot_of(c, e->key)];
    while (*link != e)
        link = &(*link)->chain;
    *link = e->chain;

    Bucket *b = e->bucket;
    entry_unlink(e);
    bucket_drop_if_empty(c, b);
    free(e->key);
    free(e->value);
    free(e);
    c->size--;
}

/* ---------------------------------------------------------------- 4. the cache API */

Cache *cache_create(size_t capacity, Policy policy)
{
    if (capacity == 0)
        return NULL;
    Cache *c = calloc(1, sizeof *c);
    if (!c)
        return NULL;
    c->policy = policy;
    c->capacity = capacity;
    c->nslots = capacity * 2;
    c->slots = calloc(c->nslots, sizeof *c->slots);
    if (!c->slots) {
        free(c);
        return NULL;
    }
    return c;
}

/* The key that would be evicted next, or NULL if the cache is empty. */
const char *cache_victim(const Cache *c)
{
    return c->lowest ? c->lowest->oldest->key : NULL;
}

/* Read a key. Returns its value, or NULL on a miss. A hit counts as a use. */
const char *cache_get(Cache *c, const char *key)
{
    Entry *e = find(c, key);
    if (!e) {
        c->misses++;
        return NULL;
    }
    c->hits++;
    touch(c, e);
    return e->value;
}

/* Store a key. A new key on a full cache evicts the victim first.
 * An existing key gets its value replaced and counts as a use.
 * Returns 0 on success, -1 if out of memory. */
int cache_set(Cache *c, const char *key, const char *value)
{
    char *new_value = strdup(value);
    if (!new_value)
        return -1;

    Entry *e = find(c, key);
    if (e) {                                        /* update */
        free(e->value);
        e->value = new_value;
        touch(c, e);
        return 0;
    }

    if (c->size == c->capacity) {                   /* full: evict the victim */
        destroy_entry(c, c->lowest->oldest);
        c->evictions++;
    }

    Bucket *first = bucket_after(c, NULL, 1);       /* a new key has been used once */
    e = calloc(1, sizeof *e);
    if (e)
        e->key = strdup(key);
    if (!first || !e || !e->key) {
        if (e) free(e->key);
        free(e);
        free(new_value);
        if (first) bucket_drop_if_empty(c, first);  /* only removes it if we just made it */
        return -1;
    }
    e->value = new_value;
    bucket_push(first, e);
    size_t i = slot_of(c, key);
    e->chain = c->slots[i];
    c->slots[i] = e;
    c->size++;
    return 0;
}

/* Remove a key. Returns 1 if it was there, 0 if not. */
int cache_delete(Cache *c, const char *key)
{
    Entry *e = find(c, key);
    if (!e)
        return 0;
    destroy_entry(c, e);
    return 1;
}

void cache_destroy(Cache *c)
{
    if (!c)
        return;
    while (c->lowest)
        destroy_entry(c, c->lowest->oldest);
    free(c->slots);
    free(c);
}

/* Print "[A x2] [B x1] ..." with the next victim first. */
void cache_print(const Cache *c)
{
    for (Bucket *b = c->lowest; b; b = b->higher)
        for (Entry *e = b->oldest; e; e = e->newer)
            if (c->policy == LFU) printf(" [%s x%u]", e->key, b->freq);
            else                  printf(" [%s]", e->key);
    printf("\n");
}

/* ---------------------------------------------------------------- 5. demo + self-test */

/* One request, the way a real program uses a cache: ask the cache,
 * and on a miss fetch from the slow source and store the result. */
static void request(Cache *c, const char *key)
{
    printf("  GET %-2s ", key);
    if (cache_get(c, key)) {
        printf("HIT   ");
    } else {
        if (c->size == c->capacity)
            printf("MISS  evict %-2s ", cache_victim(c));
        else
            printf("MISS  ");
        cache_set(c, key, "value-from-slow-source");
    }
    cache_print(c);
}

int main(void)
{
    /* The same requests on both policies. Capacity 3.
     * A is used twice, then B and C once, then a NEW key D forces an eviction. */
    const char *requests[] = { "A", "A", "B", "C", "D", "A" };
    const char *names[] = { "LRU", "LFU" };
    Policy policies[] = { LRU, LFU };
    Cache *caches[2];

    for (int p = 0; p < 2; p++) {
        printf("%s (capacity 3)   [next victim first]\n", names[p]);
        caches[p] = cache_create(3, policies[p]);
        for (int i = 0; i < 6; i++)
            request(caches[p], requests[i]);
        printf("  hits %lu, misses %lu, evictions %lu\n\n",
               caches[p]->hits, caches[p]->misses, caches[p]->evictions);
    }
    printf("When D arrived, LRU threw out A (A was used longest ago),\n"
           "but LFU threw out B (A had been used twice, B only once).\n"
           "So the last request for A is a miss for LRU and a hit for LFU.\n\n");

    /* Self-test: check the story above and the edge cases. */
    assert(caches[0]->hits == 1 && caches[0]->misses == 5);   /* LRU */
    assert(caches[1]->hits == 2 && caches[1]->misses == 4);   /* LFU */
    cache_destroy(caches[0]);
    cache_destroy(caches[1]);

    Cache *c = cache_create(2, LRU);                          /* update does not evict */
    cache_set(c, "a", "1");
    cache_set(c, "b", "2");
    cache_set(c, "a", "one");                                 /* a is now the newest */
    assert(strcmp(cache_get(c, "a"), "one") == 0 && c->evictions == 0);
    cache_set(c, "c", "3");                                   /* evicts b, not a */
    assert(!cache_get(c, "b") && cache_get(c, "a"));
    assert(cache_delete(c, "a") == 1 && cache_delete(c, "a") == 0);
    assert(c->size == 1 && strcmp(cache_victim(c), "c") == 0);
    cache_destroy(c);

    c = cache_create(1, LFU);                                 /* capacity 1 always replaces */
    cache_set(c, "x", "1");
    cache_set(c, "y", "2");
    assert(!cache_get(c, "x") && cache_get(c, "y") && c->evictions == 1);
    cache_destroy(c);

    assert(cache_create(0, LRU) == NULL);                     /* capacity 0 is refused */
    printf("self-test: OK\n");
    return 0;
}
