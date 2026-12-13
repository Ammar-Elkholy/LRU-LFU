/* workload.c - see workload.h. */
#include "workload.h"

#include <stdlib.h>
#include <string.h>

struct Workload {
    Pattern  pattern;
    long     keys;
    long     shift_every;
    long     requests_made;
    uint64_t rng;                 /* xorshift64 state: same seed -> same numbers, on every machine */
    double  *cumulative;          /* zipf running totals, see zipf_pick */
};

static const char *NAMES[] = { "uniform", "zipf", "scan", "shift" };

const char *pattern_name(Pattern p) { return NAMES[p]; }

int pattern_from_name(const char *name, Pattern *out)
{
    for (int i = 0; i < 4; i++)
        if (strcmp(name, NAMES[i]) == 0) {
            *out = (Pattern)i;
            return 0;
        }
    return -1;
}

/* Small random number generator (xorshift64). */
static uint64_t rng_next(Workload *w)
{
    uint64_t x = w->rng;
    x ^= x << 13;
    x ^= x >> 7;
    x ^= x << 17;
    return w->rng = x;
}

static double rng_unit(Workload *w)          /* uniform number in [0, 1) */
{
    return (double)(rng_next(w) >> 11) / 9007199254740992.0;
}

/* Zipf: key i is chosen with weight 1/(i+1). We precompute running totals
 * and pick by binary search on a random number. */
static long zipf_pick(Workload *w)
{
    double target = rng_unit(w) * w->cumulative[w->keys - 1];
    long lo = 0, hi = w->keys - 1;
    while (lo < hi) {                        /* first index whose total >= target */
        long mid = (lo + hi) / 2;
        if (w->cumulative[mid] >= target) hi = mid;
        else lo = mid + 1;
    }
    return lo;
}

Workload *workload_create(Pattern pattern, long keys, uint64_t seed, long shift_every)
{
    if (keys < 1)
        return NULL;
    Workload *w = calloc(1, sizeof *w);
    if (!w)
        return NULL;
    w->pattern = pattern;
    w->keys = keys;
    w->shift_every = shift_every < 1 ? 1 : shift_every;
    w->rng = seed ? seed : 1;                /* xorshift must not start at 0 */

    w->cumulative = malloc((size_t)keys * sizeof *w->cumulative);
    if (!w->cumulative) {
        free(w);
        return NULL;
    }
    double total = 0;
    for (long i = 0; i < keys; i++) {
        total += 1.0 / (double)(i + 1);
        w->cumulative[i] = total;
    }
    return w;
}

void workload_destroy(Workload *w)
{
    if (!w)
        return;
    free(w->cumulative);
    free(w);
}

long workload_next(Workload *w)
{
    long n = w->requests_made++;
    switch (w->pattern) {
    case PAT_UNIFORM:
        return (long)(rng_next(w) % (uint64_t)w->keys);
    case PAT_SCAN:
        return n % w->keys;
    case PAT_SHIFT: {
        long key = zipf_pick(w);
        if ((n / w->shift_every) % 2 == 1)   /* odd phase: the hot keys have moved */
            key = (key + w->keys / 2) % w->keys;
        return key;
    }
    case PAT_ZIPF:
    default:
        return zipf_pick(w);
    }
}
