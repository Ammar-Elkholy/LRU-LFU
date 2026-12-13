/* cache.h - the cache itself: a hash table + an eviction policy + a capacity.
 *
 * This file knows NOTHING about sockets, files or screens. It only stores
 * strings, evicts when full, counts statistics, and reports what happens
 * through an optional "listener" callback (that is how the visualizer sees it).
 */
#ifndef CACHE_H
#define CACHE_H

#include <stddef.h>
#include "policy.h"

typedef enum {
    EV_HIT,      /* get found the key */
    EV_MISS,     /* get did not find the key */
    EV_INSERT,   /* a new key was stored */
    EV_UPDATE,   /* an existing key got a new value */
    EV_EVICT,    /* a key was thrown out to make room */
    EV_DELETE    /* a key was deleted on request */
} EventType;

typedef void (*EventFn)(EventType type, const char *key, void *ctx);

typedef struct {
    unsigned long hits;
    unsigned long misses;
    unsigned long evictions;
    unsigned long inserts;
} CacheStats;

typedef struct Cache Cache;

/* policy_name is "lru" or "lfu". Returns NULL if capacity is 0, the name is
 * unknown, or memory ran out. */
Cache      *cache_create(size_t capacity, const char *policy_name);
void        cache_destroy(Cache *c);

/* Register a function to be told about every event. Pass NULL to stop. */
void        cache_set_listener(Cache *c, EventFn fn, void *ctx);

/* Look up a key. Returns the value, or NULL if absent (a miss).
 * The returned pointer is valid until the next call that changes the cache. */
const char *cache_get(Cache *c, const char *key);

/* Store key=value. If the cache is full, the policy's victim is evicted first.
 * Setting an existing key replaces its value and never evicts.
 * Returns 0 on success, -1 if out of memory. */
int         cache_set(Cache *c, const char *key, const char *value);

/* Remove a key. Returns 1 if it was there, 0 if not. */
int         cache_delete(Cache *c, const char *key);

size_t      cache_size(const Cache *c);
size_t      cache_capacity(const Cache *c);
CacheStats  cache_stats(const Cache *c);
const char *cache_policy_name(const Cache *c);

/* Visit every key, next victim first. */
void        cache_dump(Cache *c, DumpFn fn, void *ctx);
const char *cache_peek_victim(Cache *c);

#endif
