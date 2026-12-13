/* test_hashtable.c - unit tests for the hash table. */
#include "hashtable.h"

#include <assert.h>
#include <stdio.h>
#include <stdlib.h>

static void count_visit(const char *key, void *value, void *ctx)
{
    (void)key; (void)value;
    (*(int *)ctx)++;
}

int main(void)
{
    HashTable *ht = ht_create();
    int a = 1, b = 2;

    /* put / get */
    assert(ht_put(ht, "a", &a) == 0);
    assert(ht_get(ht, "a") == &a);
    assert(ht_get(ht, "missing") == NULL);

    /* replacing a key keeps the count at 1 */
    assert(ht_put(ht, "a", &b) == 0);
    assert(ht_get(ht, "a") == &b);
    assert(ht_count(ht) == 1);

    /* remove returns the value, then the key is gone */
    assert(ht_remove(ht, "a") == &b);
    assert(ht_get(ht, "a") == NULL);
    assert(ht_remove(ht, "a") == NULL);
    assert(ht_count(ht) == 0);

    /* 1000 keys: forces the table to grow several times */
    static int values[1000];
    char key[32];
    for (int i = 0; i < 1000; i++) {
        snprintf(key, sizeof key, "key%d", i);
        values[i] = i;
        assert(ht_put(ht, key, &values[i]) == 0);
    }
    assert(ht_count(ht) == 1000);
    for (int i = 0; i < 1000; i++) {
        snprintf(key, sizeof key, "key%d", i);
        assert(ht_get(ht, key) == &values[i]);
    }

    /* foreach visits every pair exactly once */
    int visited = 0;
    ht_foreach(ht, count_visit, &visited);
    assert(visited == 1000);

    ht_destroy(ht);
    printf("test_hashtable: OK\n");
    return 0;
}
