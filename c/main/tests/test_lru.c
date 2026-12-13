/* test_lru.c - unit tests for the LRU policy. */
#include "policy.h"

#include <assert.h>
#include <stdio.h>
#include <string.h>

static void collect(const char *key, unsigned freq, void *ctx)
{
    (void)freq;
    char *out = ctx;
    strcat(out, key);
}

static void dump_to(Policy *p, char *out)
{
    out[0] = '\0';
    p->dump(p, collect, out);
}

int main(void)
{
    Policy *p = policy_create("lru");
    assert(p && strcmp(p->name, "lru") == 0);
    assert(p->peek_victim(p) == NULL);               /* empty */

    void *a = p->on_insert(p, "a");
    void *b = p->on_insert(p, "b");
    void *c = p->on_insert(p, "c");
    assert(strcmp(p->peek_victim(p), "a") == 0);     /* oldest */

    p->on_access(p, a);                              /* a is now the newest */
    assert(strcmp(p->peek_victim(p), "b") == 0);

    char order[16];
    dump_to(p, order);
    assert(strcmp(order, "bca") == 0);               /* victim first */

    p->on_remove(p, b);
    assert(strcmp(p->peek_victim(p), "c") == 0);
    p->on_remove(p, c);
    p->on_remove(p, a);
    assert(p->peek_victim(p) == NULL);

    p->on_insert(p, "left-over");                    /* destroy must free this */
    p->destroy(p);

    assert(policy_create("nope") == NULL);
    printf("test_lru: OK\n");
    return 0;
}
