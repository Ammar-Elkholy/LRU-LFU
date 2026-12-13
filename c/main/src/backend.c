/* backend.c - the pretend slow data source. */
#include "backend.h"

#include <stdio.h>

const char *backend_fetch(const char *key, char *out, size_t out_size)
{
    snprintf(out, out_size, "value-of-%s", key);
    return out;
}
