// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
#ifndef CONSTELLA_RECOVERY_H
#define CONSTELLA_RECOVERY_H
#include <stddef.h>
#include <stdint.h>

#ifndef CONSTELLA_RECOVERY
#define CONSTELLA_RECOVERY 0
#endif

enum { REC_META, REC_ENTRIES, REC_IDS, REC_CANONICAL, REC_ACCOUNTS, REC_UNDO, REC_DATABASES };

#if CONSTELLA_RECOVERY
int recovery_open(const char *directory);
void recovery_close(void);
int recovery_enabled(void);
int recovery_failed(void);
int recovery_begin(void);
int recovery_commit(void);
void recovery_abort(void);
/* 1 = found, 0 = absent, -1 = storage failure, -2 = output too small.
 * Returned bytes are caller-owned, never borrowed LMDB mmap pointers. */
int recovery_get(int database, const void *key, size_t keylen, void *out, size_t *length);
int recovery_put(int database, const void *key, size_t keylen, const void *value, size_t length, int unique);
int recovery_delete(int database, const void *key, size_t keylen);
int recovery_each(int database, int (*visit)(const void *, size_t, const void *, size_t, void *), void *context);
int recovery_count(int database, size_t *count);
void recovery_checksum(uint8_t out[32], const void *value, size_t length);
void recovery_fail(const char *operation);
#if CONSTELLA_STATE_LEDGER
int recovery_archive_unavailable(void);
void recovery_archive_retry(void);
int recovery_archive_before(uint32_t height,const char *a,const char *b,int qa,uint64_t byte_budget);
#else
static inline int recovery_archive_unavailable(void){return 0;}
static inline void recovery_archive_retry(void){}
#endif
#else
static inline int recovery_enabled(void) { return 0; }
static inline int recovery_failed(void) { return 0; }
static inline void recovery_close(void) {}
#endif

static inline void recovery_key(uint8_t out[4], uint32_t n) {
    for (int i = 0; i < 4; i++) out[i] = (uint8_t)(n >> (24 - 8 * i));
}
static inline uint32_t recovery_key_read(const uint8_t in[4]) {
    return (uint32_t)in[0] << 24 | (uint32_t)in[1] << 16 | (uint32_t)in[2] << 8 | in[3];
}
static inline void recovery_put64(uint8_t out[8], uint64_t n) {
    for (int i = 0; i < 8; i++) out[i] = (uint8_t)(n >> (8 * i));
}
static inline uint64_t recovery_read64(const uint8_t in[8]) {
    uint64_t n = 0;
    for (int i = 0; i < 8; i++) n |= (uint64_t)in[i] << (8 * i);
    return n;
}
#endif
