/* backend.h - a pretend slow data source (think: a database).
 *
 * When the cache misses, the daemon asks the backend for the value.
 * The backend never actually sleeps. It only *reports* how slow it would be,
 * so the daemon can show "time saved by cache hits" without blocking.
 */
#ifndef BACKEND_H
#define BACKEND_H

#include <stddef.h>

#define BACKEND_LATENCY_MS 50     /* virtual cost of one backend fetch */

/* Writes the value for `key` into out ("value-of-<key>") and returns out. */
const char *backend_fetch(const char *key, char *out, size_t out_size);

#endif
