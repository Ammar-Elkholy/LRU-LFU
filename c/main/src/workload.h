/* workload.h - a repeatable stream of "which key is requested next".
 *
 * This is traffic-generator code: it is used by loadgen and by the viewer,
 * and it is NOT part of the daemon or the cache.
 *
 * Patterns:
 *   uniform - any key, equally likely.
 *   zipf    - a few "hot" keys get most of the traffic (like real websites).
 *   scan    - key0, key1, key2, ... then wrap around (a sequential sweep).
 *   shift   - zipf, but every `shift_every` requests the hot keys move to a
 *             different part of the key range (and back again, and so on).
 */
#ifndef WORKLOAD_H
#define WORKLOAD_H

#include <stdint.h>

typedef enum { PAT_UNIFORM, PAT_ZIPF, PAT_SCAN, PAT_SHIFT } Pattern;

const char *pattern_name(Pattern p);
int         pattern_from_name(const char *name, Pattern *out);   /* 0 = ok, -1 = unknown */

typedef struct Workload Workload;

/* keys >= 1. The same seed always gives the same sequence. NULL on failure. */
Workload *workload_create(Pattern pattern, long keys, uint64_t seed, long shift_every);
void      workload_destroy(Workload *w);

/* The next key NUMBER, in [0, keys). The caller turns it into "key<N>". */
long      workload_next(Workload *w);

#endif
