/* hashtable.h - a map from string keys to void* values.
 *
 * The table copies every key you give it and frees those copies itself.
 * It never touches the VALUES: whoever put a value in is still its owner.
 */
#ifndef HASHTABLE_H
#define HASHTABLE_H

#include <stddef.h>

typedef struct HashTable HashTable;

/* Called once per stored pair by ht_foreach. */
typedef void (*HtVisitFn)(const char *key, void *value, void *ctx);

HashTable *ht_create(void);
void       ht_destroy(HashTable *ht);                  /* frees keys, NOT values */

/* Store value under key. If the key exists its value is replaced.
 * Returns 0 on success, -1 if out of memory. */
int        ht_put(HashTable *ht, const char *key, void *value);

void      *ht_get(const HashTable *ht, const char *key);    /* NULL if absent */
void      *ht_remove(HashTable *ht, const char *key);       /* returns the value, or NULL */
size_t     ht_count(const HashTable *ht);
void       ht_foreach(const HashTable *ht, HtVisitFn fn, void *ctx);

#endif
