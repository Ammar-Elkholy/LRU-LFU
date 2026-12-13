/* test_cache.c - unit tests for the cache core (both policies). */
#include "cache.h"

#include <assert.h>
#include <stdio.h>
#include <string.h>

/* A listener that records events as text like "miss:a insert:a evict:b ". */
static void record(EventType type, const char *key, void *ctx)
{
    static const char *names[] = { "hit", "miss", "insert", "update", "evict", "delete" };
    char tmp[96];
    snprintf(tmp, sizeof tmp, "%s:%s ", names[type], key);
    strcat(ctx, tmp);
}

static void collect(const char *key, unsigned freq, void *ctx)
{
    (void)freq;
    strcat(ctx, key);
}

int main(void)
{
    /* --- bad arguments --- */
    assert(cache_create(0, "lru") == NULL);
    assert(cache_create(4, "nope") == NULL);

    /* --- LRU, capacity 2 --- */
    Cache *c = cache_create(2, "lru");
    char log[512] = "";
    cache_set_listener(c, record, log);

    assert(cache_get(c, "a") == NULL);                 /* miss */
    assert(cache_set(c, "a", "1") == 0);
    assert(cache_set(c, "b", "2") == 0);
    assert(strcmp(log, "miss:a insert:a insert:b ") == 0);

    log[0] = '\0';
    assert(strcmp(cache_get(c, "a"), "1") == 0);       /* a becomes newest, b is the victim */
    assert(cache_set(c, "c", "3") == 0);               /* full: evicts b */
    assert(strcmp(log, "hit:a evict:b insert:c ") == 0);
    assert(cache_get(c, "b") == NULL);
    assert(cache_size(c) == 2);

    /* setting an existing key updates it and never evicts */
    log[0] = '\0';
    assert(cache_set(c, "a", "new") == 0);
    assert(strcmp(log, "update:a ") == 0);
    assert(strcmp(cache_get(c, "a"), "new") == 0);
    assert(cache_size(c) == 2);

    /* delete */
    assert(cache_delete(c, "a") == 1);
    assert(cache_delete(c, "a") == 0);
    assert(cache_size(c) == 1);

    CacheStats s = cache_stats(c);
    assert(s.evictions == 1 && s.inserts == 3);
    cache_destroy(c);

    /* --- capacity 1 --- */
    c = cache_create(1, "lru");
    cache_set(c, "x", "1");
    cache_set(c, "y", "2");
    assert(cache_get(c, "x") == NULL);
    assert(strcmp(cache_get(c, "y"), "2") == 0);
    cache_destroy(c);

    /* --- LFU: same script, a different victim --- */
    c = cache_create(2, "lfu");
    cache_set(c, "a", "1");
    cache_set(c, "b", "2");
    cache_get(c, "a");
    cache_get(c, "a");                                 /* a is used more than b */
    assert(strcmp(cache_peek_victim(c), "b") == 0);
    cache_set(c, "c", "3");                            /* evicts b (least frequent) */
    assert(cache_get(c, "b") == NULL);
    assert(cache_get(c, "a") != NULL);

    char order[64] = "";
    cache_dump(c, collect, order);
    assert(strcmp(order, "ca") == 0);                  /* c (freq 1) is the next victim */
    assert(strcmp(cache_policy_name(c), "lfu") == 0);
    cache_destroy(c);

    printf("test_cache: OK\n");
    return 0;
}
