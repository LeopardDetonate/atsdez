/* Disposable/offline development store, separate from state.lmdb recovery.
 * No network uses this format. One transaction owns every root/node change. */
#ifndef CONSTELLA_STATE_LMDB_H
#define CONSTELLA_STATE_LMDB_H
#include "state_tree.h"
typedef struct { uint64_t balance, nonce, shares; } state_account;
typedef struct state_db state_db;
/* directory must already exist; map_bytes is an explicit address-space limit. */
state_db *state_db_open(const char *directory, size_t map_bytes);
void state_db_close(state_db *db);
int state_db_begin(state_db *db, int writable);
void state_db_abort(state_db *db);
int state_db_commit(state_db *db);
int state_db_set(state_db *db, const uint8_t key[32], const uint8_t value[32]);
int state_db_delete(state_db *db, const uint8_t key[32]);
int state_db_get(state_db *db, const uint8_t key[32], uint8_t value[32], state_proof *proof);
int state_db_root(state_db *db, uint8_t root[32]);
/* Counts physical logical records; N leaves require exactly 2N-1 nodes. */
int state_db_nodes(state_db *db, size_t *nodes);
/* Owned, disk-backed current accounts. No account-cardinality-sized RAM map.
 * Retain zero-balance accounts/nonces; ordinary account removal is absent.
 * Arithmetic, signatures and transition validity remain the ledger's duty. */
int state_db_account_set(state_db *db, const uint8_t address[32], const state_account *account);
int state_db_account_get(state_db *db, const uint8_t address[32], state_account *account, state_proof *proof);
int state_db_account_count(state_db *db, size_t *accounts);
/* Only an authenticated reorg journal may restore prior nonexistence. The
 * caller must verify the complete prior checkpoint root before committing. */
int state_db_account_remove_for_undo(state_db *db, const uint8_t address[32]);
/* Atomic ledger metadata, bounded context preimages and undo journals. These
 * share the current node/account/root transaction. They are not public proofs. */
#define STATE_BLOB_MAX 65536
int state_db_blob_get(state_db *db, const void *key, size_t keylen, void *out, size_t *length);
int state_db_blob_put(state_db *db, const void *key, size_t keylen, const void *value, size_t length, int unique);
int state_db_blob_delete(state_db *db, const void *key, size_t keylen);
int state_db_blob_count(state_db *db, size_t *records);
#if CONSTELLA_STATE_LEDGER
int state_db_archive_undo(state_db *,uint32_t before,const char *a,const char *b,int qa,uint64_t byte_budget);
int state_db_archive_unavailable(state_db *);
int state_db_each_account(state_db *,int (*visit)(const uint8_t[32],const state_account *,void *),void *);
#endif
#endif
