#include "state_lmdb.h"
#include "state_commitment.h"
#include "vendor/lmdb/lmdb.h"
#include <stdlib.h>
#include <string.h>
#if CONSTELLA_STATE_LEDGER
#include "cold_store.h"
#include "vendor/monocypher.h"
#endif

struct state_db {
    MDB_env *env;
    MDB_txn *txn;
    MDB_dbi meta, nodes, accounts, records;
    state_storage storage;
    state_ref root;
    int writable, failed;
#if CONSTELLA_STATE_LEDGER
    int archive_unavailable;
#endif
};
static int get(void *context, const uint8_t key[STATE_KEY_BYTES], uint8_t out[STATE_NODE_MAX], size_t *length) {
    state_db *db = context;
    MDB_val k = {STATE_KEY_BYTES, (void *)key}, value;
    int code = mdb_get(db->txn, db->nodes, &k, &value);
    if (code == MDB_NOTFOUND) return 0;
    if (code || value.mv_size > *length) return -1;
    memcpy(out, value.mv_data, value.mv_size); *length = value.mv_size;
    return 1;
}
static int put(void *context, const uint8_t key[STATE_KEY_BYTES], const uint8_t *data, size_t length) {
    state_db *db = context;
    MDB_val k = {STATE_KEY_BYTES, (void *)key}, value = {length, (void *)data};
    return mdb_put(db->txn, db->nodes, &k, &value, 0) ? -1 : 0;
}
static int del(void *context, const uint8_t key[STATE_KEY_BYTES]) {
    state_db *db = context;
    MDB_val k = {STATE_KEY_BYTES, (void *)key};
    return mdb_del(db->txn, db->nodes, &k, NULL) ? -1 : 0;
}
state_db *state_db_open(const char *directory, size_t map_bytes) {
    if (!directory || map_bytes < 1024 * 1024) return NULL;
    state_db *db = calloc(1, sizeof *db);
    if (!db) return NULL;
    if (mdb_env_create(&db->env) || mdb_env_set_mapsize(db->env, map_bytes) ||
        mdb_env_set_maxdbs(db->env, 4) || mdb_env_open(db->env, directory, MDB_NOTLS, 0600) ||
        mdb_txn_begin(db->env, NULL, 0, &db->txn) || mdb_dbi_open(db->txn, NULL, 0, &db->meta)) goto fail;
    MDB_val key = {6, "format"}, value;
    const char format[] = "CONSTELLA-STATE-TREE1";
    int code = mdb_get(db->txn, db->meta, &key, &value);
    if (code == MDB_NOTFOUND) {
        /* Refuse to initialize an unrelated LMDB environment. */
        MDB_stat stats;
        if (mdb_stat(db->txn, db->meta, &stats) || stats.ms_entries) goto fail;
        value = (MDB_val){sizeof format - 1, (void *)format};
        if (mdb_put(db->txn, db->meta, &key, &value, MDB_NOOVERWRITE)) goto fail;
    } else if (code || value.mv_size != sizeof format - 1 || memcmp(value.mv_data, format, sizeof format - 1)) goto fail;
    if (mdb_dbi_open(db->txn, "nodes", MDB_CREATE, &db->nodes)) goto fail;
    if (mdb_dbi_open(db->txn, "accounts", MDB_CREATE, &db->accounts)) goto fail;
    if (mdb_dbi_open(db->txn, "ledger_records", MDB_CREATE, &db->records)) goto fail;
    MDB_txn *txn = db->txn; db->txn = NULL;
    if (mdb_txn_commit(txn)) goto fail;
    db->storage = (state_storage){db, get, put, del};
    return db;
fail:
    state_db_close(db); return NULL;
}
void state_db_abort(state_db *db) {
    if (!db) return;
    if (db->txn) mdb_txn_abort(db->txn);
    db->txn = NULL; db->writable = db->failed = 0; state_empty(&db->root);
}
void state_db_close(state_db *db) {
    if (!db) return;
    state_db_abort(db);
    if (db->env) mdb_env_close(db->env);
    free(db);
}
int state_db_begin(state_db *db, int writable) {
    if (!db || db->txn || mdb_txn_begin(db->env, NULL, writable ? 0 : MDB_RDONLY, &db->txn)) return -1;
    db->writable = !!writable; db->failed = 0;
    MDB_val key = {4, "root"}, value;
    int code = mdb_get(db->txn, db->meta, &key, &value);
    if (code == MDB_NOTFOUND) {
        MDB_stat stats;
        if (mdb_stat(db->txn, db->nodes, &stats) || stats.ms_entries) goto fail;
        state_empty(&db->root);
    } else if (code || value.mv_size != STATE_REF_BYTES || state_ref_decode(&db->root, value.mv_data)) goto fail;
    MDB_stat stats;
    if (mdb_stat(db->txn, db->nodes, &stats) ||
        (db->root.depth == STATE_EMPTY_DEPTH ? stats.ms_entries != 0 : stats.ms_entries == 0)) goto fail;
    if (db->root.depth != STATE_EMPTY_DEPTH &&
        state_get(&db->storage, &db->root, db->root.prefix, NULL, NULL) < 0) goto fail;
    return 0;
fail:
    state_db_abort(db); return -1;
}
int state_db_commit(state_db *db) {
    if (!db || !db->txn) return -1;
    if (db->failed) { state_db_abort(db); return -1; }
    if (db->writable) {
        uint8_t encoded[STATE_REF_BYTES];
        MDB_val key = {4, "root"}, value = {sizeof encoded, encoded};
        if (state_ref_encode(encoded, &db->root) || mdb_put(db->txn, db->meta, &key, &value, 0)) {
            state_db_abort(db); return -1;
        }
    }
    MDB_txn *txn = db->txn; db->txn = NULL; db->writable = 0;
    return mdb_txn_commit(txn) ? -1 : 0;
}
int state_db_set(state_db *db, const uint8_t key[32], const uint8_t value[32]) {
    if (!db || !db->txn || !db->writable || db->failed) return -1;
    if (state_set(&db->storage, &db->root, key, value)) { db->failed = 1; return -1; }
    return 0;
}
int state_db_delete(state_db *db, const uint8_t key[32]) {
    if (!db || !db->txn || !db->writable || db->failed) return -1;
    if (state_delete(&db->storage, &db->root, key)) { db->failed = 1; return -1; }
    return 0;
}
int state_db_get(state_db *db, const uint8_t key[32], uint8_t value[32], state_proof *proof) {
    if (!db || !db->txn || db->failed) return -1;
    int result = state_get(&db->storage, &db->root, key, value, proof);
    if (result < 0) db->failed = 1;
    return result;
}
int state_db_root(state_db *db, uint8_t root[32]) {
    return !db || !db->txn || db->failed ? -1 : state_root(root, &db->root);
}
int state_db_nodes(state_db *db, size_t *nodes) {
    MDB_stat stats;
    if (!db || !db->txn || !nodes || db->failed || mdb_stat(db->txn, db->nodes, &stats)) return -1;
    *nodes = stats.ms_entries; return 0;
}
static uint64_t read64(const uint8_t *p) {
    uint64_t n = 0;
    for (unsigned i = 0; i < 8; i++) n |= (uint64_t)p[i] << (8 * i);
    return n;
}
static void write64(uint8_t *p, uint64_t n) { for (unsigned i = 0; i < 8; i++) p[i] = (uint8_t)(n >> (8 * i)); }
int state_db_account_get(state_db *db, const uint8_t address[32], state_account *account, state_proof *proof) {
    if (!db || !db->txn || db->failed || !address || !account) return -1;
    MDB_val key = {32, (void *)address}, stored;
    int code = mdb_get(db->txn, db->accounts, &key, &stored);
    if (code && code != MDB_NOTFOUND) goto fail;
    uint8_t tree_key[32], committed[32], expected[32];
    if (state_record_key(tree_key, STATE_ACCOUNT, address)) goto fail;
    int found = state_db_get(db, tree_key, committed, proof);
    if (found < 0 || found != (code != MDB_NOTFOUND)) goto fail;
    if (!found) return 0;
    if (stored.mv_size != 24) goto fail;
    const uint8_t *bytes = stored.mv_data;
    state_account next = {read64(bytes), read64(bytes + 8), read64(bytes + 16)};
    if (state_account_value(expected, address, next.balance, next.nonce, next.shares) || memcmp(expected, committed, 32)) goto fail;
    *account = next; return 1;
fail:
    db->failed = 1; return -1;
}
int state_db_account_set(state_db *db, const uint8_t address[32], const state_account *account) {
    if (!db || !db->txn || !db->writable || db->failed || !address || !account) return -1;
    state_account previous;
    if (state_db_account_get(db, address, &previous, NULL) < 0) return -1;
    uint8_t tree_key[32], digest[32], encoded[24];
    if (state_record_key(tree_key, STATE_ACCOUNT, address) ||
        state_account_value(digest, address, account->balance, account->nonce, account->shares)) goto fail;
    write64(encoded, account->balance); write64(encoded + 8, account->nonce); write64(encoded + 16, account->shares);
    MDB_val key = {32, (void *)address}, value = {sizeof encoded, encoded};
    if (mdb_put(db->txn, db->accounts, &key, &value, 0) || state_db_set(db, tree_key, digest)) goto fail;
    return 0;
fail:
    db->failed = 1; return -1;
}
int state_db_account_count(state_db *db, size_t *accounts) {
    MDB_stat stats;
    if (!db || !db->txn || db->failed || !accounts || mdb_stat(db->txn, db->accounts, &stats)) return -1;
    *accounts = stats.ms_entries; return 0;
}
int state_db_account_remove_for_undo(state_db *db, const uint8_t address[32]) {
    if (!db || !db->txn || !db->writable || db->failed || !address) return -1;
    state_account previous;
    if (state_db_account_get(db, address, &previous, NULL) != 1) goto fail;
    MDB_val key = {32, (void *)address}; uint8_t tree_key[32];
    if (state_record_key(tree_key, STATE_ACCOUNT, address) || mdb_del(db->txn, db->accounts, &key, NULL) ||
        state_db_delete(db, tree_key)) goto fail;
    return 0;
fail:
    db->failed = 1;
    return -1;
}
int state_db_blob_get(state_db *db, const void *bytes, size_t keylen, void *out, size_t *length) {
    if (!db || !db->txn || db->failed || !bytes || !keylen || keylen > 33 || !out || !length)
        return -1;
    MDB_val key = {keylen, (void *)bytes}, value;
    int code = mdb_get(db->txn, db->records, &key, &value);
    if (code == MDB_NOTFOUND)
        return 0;
#if CONSTELLA_STATE_LEDGER
    if (!code && cold_reference(value.mv_data, value.mv_size)) {
        MDB_val k = {10, "cold_roots"}, roots;
        uint8_t identity[40];
        cold_identity(identity);
        int result = mdb_get(db->txn, db->meta, &k, &roots)
                         ? -3
                         : cold_read(roots.mv_data, roots.mv_size, identity, 2, bytes, keylen, value.mv_data,
                                     out, length);
        if (result == -3)
            db->archive_unavailable = 1;
        else if (result == 1)
            db->archive_unavailable = 0;
        return result;
    }
#endif
    if (code || value.mv_size > STATE_BLOB_MAX || value.mv_size > *length) {
        db->failed = 1;
        return -1;
    }
    memcpy(out, value.mv_data, value.mv_size);
    *length = value.mv_size;
    return 1;
}
int state_db_blob_put(state_db *db, const void *bytes, size_t keylen, const void *value, size_t length,
                      int unique) {
    if (!db || !db->txn || !db->writable || db->failed || !bytes || !keylen || keylen > 33 || !value ||
        !length || length > STATE_BLOB_MAX)
        return -1;
    MDB_val key = {keylen, (void *)bytes}, data = {length, (void *)value};
    if (mdb_put(db->txn, db->records, &key, &data, unique ? MDB_NOOVERWRITE : 0)) {
        db->failed = 1;
        return -1;
    }
    return 0;
}
int state_db_blob_delete(state_db *db, const void *bytes, size_t keylen) {
    if (!db || !db->txn || !db->writable || db->failed || !bytes || !keylen || keylen > 33)
        return -1;
    MDB_val key = {keylen, (void *)bytes};
    if (mdb_del(db->txn, db->records, &key, NULL)) {
        db->failed = 1;
        return -1;
    }
    return 0;
}
int state_db_blob_count(state_db *db, size_t *records) {
    MDB_stat stats;
    if (!db || !db->txn || db->failed || !records || mdb_stat(db->txn, db->records, &stats))
        return -1;
    *records = stats.ms_entries;
    return 0;
}
#if CONSTELLA_STATE_LEDGER
int state_db_archive_unavailable(state_db *db) { return db && db->archive_unavailable; }
static int replace_undo(void *context, unsigned space, const void *key, size_t keylen,
                        const uint8_t ref[COLD_REF_BYTES]) {
    return space == 2 ? state_db_blob_put(context, key, keylen, ref, COLD_REF_BYTES, 0) : -1;
}
int state_db_archive_undo(state_db *db, uint32_t before, const char *a, const char *b, int qa,
                          uint64_t budget) {
    uint8_t identity[40], configuration[COLD_ROOT_BYTES];
    size_t configlen;
    cold_identity(identity);
    if (!db || !before || cold_roots(configuration, a, b, identity, &configlen) || state_db_begin(db, 1))
        return -1;
    MDB_val ck = {10, "cold_roots"}, old;
    int code = mdb_get(db->txn, db->meta, &ck, &old);
    if ((code && code != MDB_NOTFOUND) ||
        (!code && (old.mv_size != configlen || memcmp(old.mv_data, configuration, configlen))))
        goto fail;
    cold_writer *writer = cold_begin(a, b, identity, qa, budget);
    if (!writer)
        goto fail;
    MDB_cursor *cursor;
    if (mdb_cursor_open(db->txn, db->records, &cursor)) {
        cold_close(writer);
        goto fail;
    }
    MDB_val key, value;
    int result = 0;
    for (code = mdb_cursor_get(cursor, &key, &value, MDB_FIRST); !code;
         code = mdb_cursor_get(cursor, &key, &value, MDB_NEXT)) {
        const uint8_t *k = key.mv_data, *v = value.mv_data;
        if (key.mv_size != 33 || k[0] != 'U' || cold_reference(v, value.mv_size))
            continue;
        if (value.mv_size < 4 + 2 * 208 + 4 + 32 || value.mv_size > STATE_BLOB_MAX || memcmp(v, "DUN1", 4) ||
            memcmp(v + 4, "DLG1", 4) || memcmp(v + 212, "DLG1", 4) || memcmp(k + 1, v + 260, 32)) {
            result = -1;
            break;
        }
        uint8_t sum[32];
        crypto_blake2b_ctx h;
        const char domain[] = "CSTL-DISK-LEDGER1";
        crypto_blake2b_init(&h, 32);
        crypto_blake2b_update(&h, (const uint8_t *)domain, sizeof domain - 1);
        crypto_blake2b_update(&h, v, value.mv_size - 32);
        crypto_blake2b_final(&h, sum);
        if (memcmp(sum, v + value.mv_size - 32, 32)) {
            result = -1;
            break;
        }
        if (read64(v + 292) < before && cold_append(writer, 2, k, key.mv_size, v, value.mv_size)) {
            result = -1;
            break;
        }
    }
    if (code && code != MDB_NOTFOUND)
        result = -1;
    mdb_cursor_close(cursor);
    if (!result)
        result = cold_publish(writer, replace_undo, db);
    cold_close(writer);
    if (result)
        goto fail;
    MDB_val config = {configlen, configuration};
    if (mdb_put(db->txn, db->meta, &ck, &config, 0) || state_db_commit(db))
        goto fail;
    return 0;
fail:
    state_db_abort(db);
    return -1;
}
int state_db_each_account(state_db *db, int (*visit)(const uint8_t[32], const state_account *, void *),
                          void *context) {
    if (!db || !db->txn || db->failed || !visit)
        return -1;
    MDB_cursor *cursor;
    if (mdb_cursor_open(db->txn, db->accounts, &cursor))
        return -1;
    MDB_val key, value;
    int code, result = 0;
    for (code = mdb_cursor_get(cursor, &key, &value, MDB_FIRST); !code;
         code = mdb_cursor_get(cursor, &key, &value, MDB_NEXT)) {
        uint8_t address[32];
        state_account account;
        if (key.mv_size != 32) {
            result = -1;
            break;
        }
        memcpy(address, key.mv_data, 32);
        if (state_db_account_get(db, address, &account, NULL) != 1 || visit(address, &account, context)) {
            result = -1;
            break;
        }
    }
    if (code && code != MDB_NOTFOUND)
        result = -1;
    mdb_cursor_close(cursor);
    return result;
}
#endif
