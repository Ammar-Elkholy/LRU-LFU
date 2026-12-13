/* policy.c - creates a policy from its name. */
#include "policy.h"

#include <string.h>

Policy *policy_create(const char *name)
{
    if (strcmp(name, "lru") == 0)
        return policy_lru_create();
    if (strcmp(name, "lfu") == 0)
        return policy_lfu_create();
    return NULL;
}
