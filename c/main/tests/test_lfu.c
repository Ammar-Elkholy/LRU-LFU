/* test_lfu.c - unit tests for the LFU policy. */
#include "policy.h"

#include <assert.h>
#include <stdio.h>
#include <string.h>

static void collect(const char *key, unsigned freq, void *ctx)
{
    char tmp[32];
    snprintf(tmp, sizeof tmp, "%s%u ", key, freq);
    strcat(ctx, tmp);
}

static void dump_to(Policy *p, char *out)
{
    out[0] = '\0';
    p->dump(p, collect, out);
}

int main(void)
{
    Policy *p = policy_create("lfu");
    assert(p && strcmp(p->name, "lfu") == 0);
    assert(p->peek_victim(p) == NULL);

    void *a = p->on_insert(p, "a");
    void *b = p->on_insert(p, "b");
    void *c = p->on_insert(p, "c");

    /* all freq 1: tie, so the OLDEST (a) is the victim */
    assert(strcmp(p->peek_victim(p), "a") == 0);

    p->on_access(p, a);
    p->on_access(p, a);          /* a: freq 3 */
    p->on_access(p, b);          /* b: freq 2, c: freq 1 */
    assert(strcmp(p->peek_victim(p), "c") == 0);

    char out[128];
    dump_to(p, out);
    assert(strcmp(out, "c1 b2 a3 ") == 0);           /* victim first */

    p->on_access(p, c);
    p->on_access(p, c);
    p->on_access(p, c);          /* c: freq 4 */
    assert(strcmp(p->peek_victim(p), "b") == 0);     /* b is now the lowest */

    /* tie inside a bucket: two keys at freq 2, the one that got there first loses */
    p->on_access(p, b);          /* b: freq 3, joins a at freq 3 (a arrived first) */
    assert(strcmp(p->peek_victim(p), "a") == 0);

    p->on_remove(p, a);
    assert(strcmp(p->peek_victim(p), "b") == 0);
    p->on_remove(p, b);
    p->on_remove(p, c);
    assert(p->peek_victim(p) == NULL);

    p->on_insert(p, "left-over");
    p->destroy(p);
    printf("test_lfu: OK\n");
    return 0;
}
