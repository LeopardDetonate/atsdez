/* Offline development archives. Locators are local storage policy, never
 * consensus commitments, finality or authentication of a remote publisher. */
#ifndef CONSTELLA_COLD_STORE_H
#define CONSTELLA_COLD_STORE_H
#include <stddef.h>
#include <stdint.h>
#define COLD_REF_BYTES 80
#define COLD_KEY_MAX 33
#define COLD_VALUE_MAX 65536
#define COLD_ROOT_BYTES 8192
typedef struct cold_writer cold_writer;
typedef int (*cold_replace)(void *, unsigned, const void *, size_t,
                            const uint8_t[COLD_REF_BYTES]);
void cold_identity(uint8_t out[40]);
/* Distinct private filesystems are required unless explicitly running QA. */
cold_writer *cold_begin(const char *a, const char *b,
                        const uint8_t identity[40], int same_filesystem_qa,
                        uint64_t byte_budget);
int cold_append(cold_writer *, unsigned space, const void *key, size_t keylen,
                const void *value, size_t length);
/* Publishes/verifies BOTH copies before invoking any database replacement. */
int cold_publish(cold_writer *, cold_replace, void *context);
void cold_close(cold_writer *);
int cold_reference(const void *value, size_t length);
/* Roots are a checked private local configuration, never part of public
 * exports. */
int cold_roots(uint8_t out[COLD_ROOT_BYTES], const char *, const char *,
               const uint8_t identity[40], size_t *length);
/* 1 success; -2 caller buffer too small; -3 recoverable archive availability.
 * Every returned record is bound to its namespace/key and original hash. */
int cold_read(const uint8_t *, size_t rootslen, const uint8_t identity[40],
              unsigned space, const void *key, size_t keylen,
              const uint8_t ref[COLD_REF_BYTES], void *out, size_t *length);
#endif
