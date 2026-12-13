/* test_workload.c - unit tests for the traffic patterns. */
#include "workload.h"

#include <assert.h>
#include <stdio.h>
#include <string.h>

/* How often is each key chosen in `n` requests? */
static void count_keys(Workload *w, int n, long *counts)
{
    for (int i = 0; i < n; i++)
        counts[workload_next(w)]++;
}

static long hottest(const long *counts, long keys)
{
    long best = 0;
    for (long k = 1; k < keys; k++)
        if (counts[k] > counts[best])
            best = k;
    return best;
}

int main(void)
{
    Pattern p;
    assert(pattern_from_name("zipf", &p) == 0 && p == PAT_ZIPF);
    assert(pattern_from_name("scan", &p) == 0 && p == PAT_SCAN);
    assert(pattern_from_name("nope", &p) == -1);
    assert(strcmp(pattern_name(PAT_SHIFT), "shift") == 0);
    assert(workload_create(PAT_ZIPF, 0, 1, 10) == NULL);          /* needs at least one key */

    /* scan: key0, key1, ... then wraps around */
    Workload *w = workload_create(PAT_SCAN, 3, 1, 10);
    long expect[] = { 0, 1, 2, 0, 1 };
    for (int i = 0; i < 5; i++)
        assert(workload_next(w) == expect[i]);
    workload_destroy(w);

    /* same seed -> same sequence; different seed -> different one */
    Workload *a = workload_create(PAT_ZIPF, 50, 7, 10);
    Workload *b = workload_create(PAT_ZIPF, 50, 7, 10);
    Workload *c = workload_create(PAT_ZIPF, 50, 8, 10);
    int differs = 0;
    for (int i = 0; i < 100; i++) {
        long x = workload_next(a), y = workload_next(b), z = workload_next(c);
        assert(x == y);
        assert(x >= 0 && x < 50);
        if (x != z) differs = 1;
    }
    assert(differs);
    workload_destroy(a); workload_destroy(b); workload_destroy(c);

    /* zipf: key0 is the hottest. uniform: nobody dominates. */
    long counts[20] = { 0 };
    w = workload_create(PAT_ZIPF, 20, 3, 10);
    count_keys(w, 5000, counts);
    assert(hottest(counts, 20) == 0 && counts[0] > 3 * counts[19]);
    workload_destroy(w);

    memset(counts, 0, sizeof counts);
    w = workload_create(PAT_UNIFORM, 20, 3, 10);
    count_keys(w, 5000, counts);
    for (int k = 0; k < 20; k++)
        assert(counts[k] > 150 && counts[k] < 350);              /* expected 250 each */
    workload_destroy(w);

    /* shift: the hottest key moves half the key range after shift_every requests */
    w = workload_create(PAT_SHIFT, 20, 3, 2000);
    memset(counts, 0, sizeof counts);
    count_keys(w, 2000, counts);
    assert(hottest(counts, 20) == 0);
    memset(counts, 0, sizeof counts);
    count_keys(w, 2000, counts);
    assert(hottest(counts, 20) == 10);
    workload_destroy(w);

    printf("test_workload: OK\n");
    return 0;
}
