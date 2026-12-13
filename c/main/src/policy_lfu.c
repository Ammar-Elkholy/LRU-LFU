/* policy_lfu.c - Least Frequently Used eviction, in O(1).
 *
 * Idea: the key used the FEWEST times is the first to go.
 * If several keys are tied, the one that has waited longest goes first.
 *
 * Layout ("frequency buckets"):
 *
 *   lowest -> [freq 1] <-> [freq 3] <-> [freq 7] ...      (buckets, sorted)
 *               |            |            |
 *             nodes        nodes        nodes              (keys with that count)
 *
 * Inside a bucket, nodes are ordered newest -> oldest.
 * The victim is the OLDEST node of the LOWEST bucket.
 *
 * When a key is used, it moves from its bucket (freq n) to the bucket for
 * freq n+1, which sits right next to it. So an access is just a few pointer
 * moves: O(1). No searching, no sorting.
 */
#include "policy.h"

#include <stdlib.h>
#include <string.h>

struct LfuBucket;

typedef struct LfuNode {
    char             *key;
    struct LfuBucket *bucket;       /* which bucket we are in */
    struct LfuNode   *newer;        /* neighbours inside the bucket */
    struct LfuNode   *older;
} LfuNode;

typedef struct LfuBucket {
    unsigned          freq;         /* every node here has been used this many times */
    LfuNode          *newest;
    LfuNode          *oldest;
    struct LfuBucket *smaller;      /* neighbours in the bucket list */
    struct LfuBucket *larger;
} LfuBucket;

typedef struct {
    LfuBucket *lowest;              /* bucket with the smallest freq, NULL if empty */
} LfuState;

/* --- node list helpers (inside one bucket) ------------------------------ */

static void bucket_push_newest(LfuBucket *b, LfuNode *n)
{
    n->bucket = b;
    n->newer = NULL;
    n->older = b->newest;
    if (b->newest)
        b->newest->newer = n;
    else
        b->oldest = n;              /* bucket was empty */
    b->newest = n;
}

static void bucket_unlink_node(LfuNode *n)
{
    LfuBucket *b = n->bucket;
    if (n->newer) n->newer->older = n->older; else b->newest = n->older;
    if (n->older) n->older->newer = n->newer; else b->oldest = n->newer;
    n->newer = n->older = NULL;
}

/* --- bucket list helpers ------------------------------------------------ */

/* Create an empty bucket for `freq` and link it right after `after`.
 * If `after` is NULL the new bucket becomes the lowest one. */
static LfuBucket *bucket_create_after(LfuState *s, LfuBucket *after, unsigned freq)
{
    LfuBucket *b = calloc(1, sizeof *b);
    if (!b)
        return NULL;
    b->freq = freq;

    b->smaller = after;
    b->larger = after ? after->larger : s->lowest;
    if (b->larger)
        b->larger->smaller = b;
    if (after)
        after->larger = b;
    else
        s->lowest = b;
    return b;
}

static void bucket_delete_if_empty(LfuState *s, LfuBucket *b)
{
    if (b->newest)
        return;                     /* still has nodes */
    if (b->smaller) b->smaller->larger = b->larger; else s->lowest = b->larger;
    if (b->larger)  b->larger->smaller = b->smaller;
    free(b);
}

/* --- the Policy interface ------------------------------------------------ */

static void *lfu_on_insert(Policy *p, const char *key)
{
    LfuState *s = p->state;
    LfuNode *n = calloc(1, sizeof *n);
    if (!n)
        return NULL;
    n->key = strdup(key);
    if (!n->key) {
        free(n);
        return NULL;
    }

    /* A new key has been used once, so it belongs in the freq-1 bucket. */
    LfuBucket *b = s->lowest;
    if (!b || b->freq != 1) {
        b = bucket_create_after(s, NULL, 1);
        if (!b) {
            free(n->key);
            free(n);
            return NULL;
        }
    }
    bucket_push_newest(b, n);
    return n;
}

static void lfu_on_access(Policy *p, void *node)
{
    LfuState *s = p->state;
    LfuNode *n = node;
    LfuBucket *old = n->bucket;

    /* Find (or make) the bucket for freq + 1. It would be right after `old`. */
    LfuBucket *target = old->larger;
    if (!target || target->freq != old->freq + 1) {
        target = bucket_create_after(s, old, old->freq + 1);
        if (!target)
            return;                 /* out of memory: skip the count bump, nothing breaks */
    }

    bucket_unlink_node(n);
    bucket_push_newest(target, n);
    bucket_delete_if_empty(s, old);
}

static void lfu_on_remove(Policy *p, void *node)
{
    LfuState *s = p->state;
    LfuNode *n = node;
    LfuBucket *b = n->bucket;
    bucket_unlink_node(n);
    bucket_delete_if_empty(s, b);
    free(n->key);
    free(n);
}

static const char *lfu_peek_victim(Policy *p)
{
    LfuState *s = p->state;
    if (!s->lowest)
        return NULL;
    return s->lowest->oldest->key;
}

static void lfu_dump(Policy *p, DumpFn fn, void *ctx)
{
    LfuState *s = p->state;
    for (LfuBucket *b = s->lowest; b; b = b->larger)          /* lowest freq first */
        for (LfuNode *n = b->oldest; n; n = n->newer)         /* oldest first */
            fn(n->key, b->freq, ctx);
}

static void lfu_destroy(Policy *p)
{
    LfuState *s = p->state;
    LfuBucket *b = s->lowest;
    while (b) {
        LfuNode *n = b->oldest;
        while (n) {
            LfuNode *next = n->newer;
            free(n->key);
            free(n);
            n = next;
        }
        LfuBucket *next_bucket = b->larger;
        free(b);
        b = next_bucket;
    }
    free(s);
    free(p);
}

Policy *policy_lfu_create(void)
{
    Policy *p = malloc(sizeof *p);
    LfuState *s = calloc(1, sizeof *s);
    if (!p || !s) {
        free(p);
        free(s);
        return NULL;
    }
    p->name = "lfu";
    p->on_insert = lfu_on_insert;
    p->on_access = lfu_on_access;
    p->on_remove = lfu_on_remove;
    p->peek_victim = lfu_peek_victim;
    p->dump = lfu_dump;
    p->destroy = lfu_destroy;
    p->state = s;
    return p;
}
