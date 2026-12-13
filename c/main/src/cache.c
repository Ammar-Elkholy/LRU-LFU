/* cache.c - ties the hash table, the eviction policy and the statistics together.
 *
 * Who owns what:
 *   - The hash table maps key -> Entry.
 *   - An Entry owns a copy of the value and remembers the policy's node for the key.
 *   - The policy owns its own nodes (and its own copy of each key).
 */
#include "cache.h"

#include <stdlib.h>
#include <string.h>

#include "hashtable.h"

typedef struct {
    char *value;
    void *policy_node;      /* handle returned by policy->on_insert */
} Entry;

struct Cache {
    HashTable *table;
    Policy    *policy;
    size_t     capacity;
    CacheStats stats;
    EventFn    listener;
    void      *listener_ctx;
};

static void emit(Cache *c, EventType type, const char *key)
{
    if (c->listener)
        c->listener(type, key, c->listener_ctx);
}

static void free_entry(Entry *e)
{
    free(e->value);
    free(e);
}

Cache *cache_create(size_t capacity, const char *policy_name)
{
    if (capacity == 0)
        return NULL;

    Cache *c = calloc(1, sizeof *c);
    if (!c)
        return NULL;
    c->capacity = capacity;
    c->table = ht_create();
    c->policy = policy_create(policy_name);
    if (!c->table || !c->policy) {
        if (c->policy) c->policy->destroy(c->policy);
        if (c->table)  ht_destroy(c->table);
        free(c);
        return NULL;
    }
    return c;
}

static void free_entry_visitor(const char *key, void *value, void *ctx)
{
    (void)key; (void)ctx;
    free_entry(value);
}

void cache_destroy(Cache *c)
{
    if (!c)
        return;
    ht_foreach(c->table, free_entry_visitor, NULL);   /* free every Entry */
    ht_destroy(c->table);
    c->policy->destroy(c->policy);                     /* frees the policy's nodes too */
    free(c);
}

void cache_set_listener(Cache *c, EventFn fn, void *ctx)
{
    c->listener = fn;
    c->listener_ctx = ctx;
}

const char *cache_get(Cache *c, const char *key)
{
    Entry *e = ht_get(c->table, key);
    if (!e) {
        c->stats.misses++;
        emit(c, EV_MISS, key);
        return NULL;
    }
    c->stats.hits++;
    c->policy->on_access(c->policy, e->policy_node);   /* the policy learns the key was used */
    emit(c, EV_HIT, key);
    return e->value;
}

/* Throw out the policy's chosen victim. */
static void evict_one(Cache *c)
{
    const char *victim = c->policy->peek_victim(c->policy);
    if (!victim)
        return;

    emit(c, EV_EVICT, victim);                         /* announce while the key is still valid */
    Entry *e = ht_remove(c->table, victim);            /* `victim` points into the policy node, */
    c->policy->on_remove(c->policy, e->policy_node);   /* so remove from the table FIRST */
    free_entry(e);
    c->stats.evictions++;
}

int cache_set(Cache *c, const char *key, const char *value)
{
    char *value_copy = strdup(value);
    if (!value_copy)
        return -1;

    Entry *existing = ht_get(c->table, key);
    if (existing) {                                    /* update in place, no eviction */
        free(existing->value);
        existing->value = value_copy;
        c->policy->on_access(c->policy, existing->policy_node);
        emit(c, EV_UPDATE, key);
        return 0;
    }

    if (ht_count(c->table) >= c->capacity)
        evict_one(c);

    Entry *e = malloc(sizeof *e);
    if (!e) {
        free(value_copy);
        return -1;
    }
    e->value = value_copy;
    e->policy_node = c->policy->on_insert(c->policy, key);
    if (!e->policy_node || ht_put(c->table, key, e) != 0) {
        if (e->policy_node)
            c->policy->on_remove(c->policy, e->policy_node);
        free_entry(e);
        return -1;
    }
    c->stats.inserts++;
    emit(c, EV_INSERT, key);
    return 0;
}

int cache_delete(Cache *c, const char *key)
{
    Entry *e = ht_remove(c->table, key);
    if (!e)
        return 0;
    c->policy->on_remove(c->policy, e->policy_node);
    free_entry(e);
    emit(c, EV_DELETE, key);
    return 1;
}

size_t cache_size(const Cache *c)            { return ht_count(c->table); }
size_t cache_capacity(const Cache *c)        { return c->capacity; }
CacheStats cache_stats(const Cache *c)       { return c->stats; }
const char *cache_policy_name(const Cache *c){ return c->policy->name; }
const char *cache_peek_victim(Cache *c)      { return c->policy->peek_victim(c->policy); }

void cache_dump(Cache *c, DumpFn fn, void *ctx)
{
    c->policy->dump(c->policy, fn, ctx);
}
