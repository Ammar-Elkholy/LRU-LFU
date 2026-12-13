/* policy_lru.c - Least Recently Used eviction.
 *
 * Idea: the key that was used longest ago is the first to go.
 *
 * We keep all keys in a doubly linked list ordered by recency:
 *
 *   head.next (most recently used) <-> ... <-> head.prev (least recently used)
 *
 * Every operation just relinks a few pointers, so it is O(1).
 * The list is circular and starts at a "sentinel" (the `head` field below),
 * a dummy node that means we never have to special-case an empty list.
 */
#include "policy.h"

#include <stdlib.h>
#include <string.h>

typedef struct LruNode {
    char           *key;
    struct LruNode *prev;
    struct LruNode *next;
} LruNode;

typedef struct {
    LruNode head;          /* sentinel: head.next = newest, head.prev = victim */
} LruState;

/* --- small list helpers ------------------------------------------------- */

static void list_unlink(LruNode *n)
{
    n->prev->next = n->next;
    n->next->prev = n->prev;
}

static void list_push_front(LruState *s, LruNode *n)    /* make n the newest */
{
    n->next = s->head.next;
    n->prev = &s->head;
    s->head.next->prev = n;
    s->head.next = n;
}

/* --- the Policy interface ------------------------------------------------ */

static void *lru_on_insert(Policy *p, const char *key)
{
    LruState *s = p->state;
    LruNode *n = malloc(sizeof *n);
    if (!n)
        return NULL;
    n->key = strdup(key);
    if (!n->key) {
        free(n);
        return NULL;
    }
    list_push_front(s, n);
    return n;
}

static void lru_on_access(Policy *p, void *node)
{
    LruState *s = p->state;
    LruNode *n = node;
    list_unlink(n);              /* take it out of its place ... */
    list_push_front(s, n);       /* ... and make it the newest */
}

static void lru_on_remove(Policy *p, void *node)
{
    (void)p;
    LruNode *n = node;
    list_unlink(n);
    free(n->key);
    free(n);
}

static const char *lru_peek_victim(Policy *p)
{
    LruState *s = p->state;
    if (s->head.prev == &s->head)      /* list is empty */
        return NULL;
    return s->head.prev->key;          /* the oldest */
}

static void lru_dump(Policy *p, DumpFn fn, void *ctx)
{
    LruState *s = p->state;
    for (LruNode *n = s->head.prev; n != &s->head; n = n->prev)   /* oldest first */
        fn(n->key, 0, ctx);
}

static void lru_destroy(Policy *p)
{
    LruState *s = p->state;
    LruNode *n = s->head.next;
    while (n != &s->head) {
        LruNode *next = n->next;
        free(n->key);
        free(n);
        n = next;
    }
    free(s);
    free(p);
}

Policy *policy_lru_create(void)
{
    Policy *p = malloc(sizeof *p);
    LruState *s = malloc(sizeof *s);
    if (!p || !s) {
        free(p);
        free(s);
        return NULL;
    }
    s->head.key = NULL;
    s->head.prev = s->head.next = &s->head;     /* empty circular list */

    p->name = "lru";
    p->on_insert = lru_on_insert;
    p->on_access = lru_on_access;
    p->on_remove = lru_on_remove;
    p->peek_victim = lru_peek_victim;
    p->dump = lru_dump;
    p->destroy = lru_destroy;
    p->state = s;
    return p;
}
