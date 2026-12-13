/* hashtable.c - hash table using "separate chaining".
 *
 * The table is an array of buckets. Each bucket is a linked list of nodes.
 * A key is hashed to pick a bucket, then we walk that (short) list.
 * When the table gets crowded we double the number of buckets.
 */
#include "hashtable.h"

#include <stdlib.h>
#include <string.h>

#define INITIAL_BUCKETS 16

typedef struct Node {
    char        *key;      /* our private copy of the key */
    void        *value;    /* not owned by us */
    struct Node *next;     /* next node in the same bucket */
} Node;

struct HashTable {
    Node  **buckets;       /* array of list heads */
    size_t  nbuckets;
    size_t  count;         /* how many pairs are stored */
};

/* djb2: a simple, well-known string hash. */
static size_t hash_string(const char *s)
{
    size_t h = 5381;
    for (; *s; s++)
        h = h * 33 + (unsigned char)*s;
    return h;
}

HashTable *ht_create(void)
{
    HashTable *ht = malloc(sizeof *ht);
    if (!ht)
        return NULL;
    ht->buckets = calloc(INITIAL_BUCKETS, sizeof *ht->buckets);
    if (!ht->buckets) {
        free(ht);
        return NULL;
    }
    ht->nbuckets = INITIAL_BUCKETS;
    ht->count = 0;
    return ht;
}

void ht_destroy(HashTable *ht)
{
    if (!ht)
        return;
    for (size_t i = 0; i < ht->nbuckets; i++) {
        Node *n = ht->buckets[i];
        while (n) {
            Node *next = n->next;
            free(n->key);
            free(n);
            n = next;
        }
    }
    free(ht->buckets);
    free(ht);
}

/* Find the node for key, or NULL. */
static Node *find_node(const HashTable *ht, const char *key)
{
    size_t i = hash_string(key) % ht->nbuckets;
    for (Node *n = ht->buckets[i]; n; n = n->next)
        if (strcmp(n->key, key) == 0)
            return n;
    return NULL;
}

/* Double the bucket array and re-file every node.
 * If memory runs out we simply keep the old table: it still works, only slower. */
static void grow(HashTable *ht)
{
    size_t new_size = ht->nbuckets * 2;
    Node **new_buckets = calloc(new_size, sizeof *new_buckets);
    if (!new_buckets)
        return;

    for (size_t i = 0; i < ht->nbuckets; i++) {
        Node *n = ht->buckets[i];
        while (n) {
            Node *next = n->next;
            size_t j = hash_string(n->key) % new_size;
            n->next = new_buckets[j];      /* push on the front of the new list */
            new_buckets[j] = n;
            n = next;
        }
    }
    free(ht->buckets);
    ht->buckets = new_buckets;
    ht->nbuckets = new_size;
}

int ht_put(HashTable *ht, const char *key, void *value)
{
    Node *existing = find_node(ht, key);
    if (existing) {                         /* same key: just replace the value */
        existing->value = value;
        return 0;
    }

    Node *n = malloc(sizeof *n);
    if (!n)
        return -1;
    n->key = strdup(key);
    if (!n->key) {
        free(n);
        return -1;
    }
    n->value = value;

    size_t i = hash_string(key) % ht->nbuckets;
    n->next = ht->buckets[i];               /* push on the front of the list */
    ht->buckets[i] = n;
    ht->count++;

    if (ht->count * 4 > ht->nbuckets * 3)   /* load factor above 0.75 */
        grow(ht);
    return 0;
}

void *ht_get(const HashTable *ht, const char *key)
{
    Node *n = find_node(ht, key);
    return n ? n->value : NULL;
}

void *ht_remove(HashTable *ht, const char *key)
{
    size_t i = hash_string(key) % ht->nbuckets;
    Node **link = &ht->buckets[i];          /* pointer to the pointer that points at n */
    while (*link) {
        Node *n = *link;
        if (strcmp(n->key, key) == 0) {
            *link = n->next;                /* unlink n from the list */
            void *value = n->value;
            free(n->key);
            free(n);
            ht->count--;
            return value;
        }
        link = &n->next;
    }
    return NULL;
}

size_t ht_count(const HashTable *ht)
{
    return ht->count;
}

void ht_foreach(const HashTable *ht, HtVisitFn fn, void *ctx)
{
    for (size_t i = 0; i < ht->nbuckets; i++)
        for (Node *n = ht->buckets[i]; n; n = n->next)
            fn(n->key, n->value, ctx);
}
