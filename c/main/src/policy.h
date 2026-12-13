/* policy.h - the interface every eviction policy (LRU, LFU, ...) implements.
 *
 * The cache does not know HOW a policy decides. It only calls these functions:
 *   - tell the policy when a key is inserted / used / removed,
 *   - ask the policy which key it would evict next.
 * This is the C way of doing "polymorphism": a struct of function pointers.
 *
 * Each policy keeps one "node" per cached key. The cache stores the node
 * pointer (as void*) next to the key and hands it back on access / removal,
 * so the policy never has to search for the key.
 */
#ifndef POLICY_H
#define POLICY_H

typedef struct Policy Policy;

/* Used by `dump`: called once per key. freq is the use count for LFU, 0 for LRU. */
typedef void (*DumpFn)(const char *key, unsigned freq, void *ctx);

struct Policy {
    const char *name;                                /* "lru" or "lfu" */

    void       *(*on_insert)(Policy *p, const char *key);  /* returns the new node (NULL if out of memory) */
    void        (*on_access)(Policy *p, void *node);       /* key was read or updated */
    void        (*on_remove)(Policy *p, void *node);       /* key leaves the cache; frees the node */
    const char *(*peek_victim)(Policy *p);                 /* key to evict next, or NULL if empty */
    void        (*dump)(Policy *p, DumpFn fn, void *ctx);  /* all keys, next victim first */
    void        (*destroy)(Policy *p);                     /* frees the policy and any remaining nodes */

    void *state;                                     /* the policy's private data */
};

Policy *policy_lru_create(void);
Policy *policy_lfu_create(void);

/* Pick a policy by name ("lru" / "lfu"). Returns NULL for an unknown name. */
Policy *policy_create(const char *name);

#endif
