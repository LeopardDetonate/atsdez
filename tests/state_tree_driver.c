// free signals: https://194-242-56-10.sslip.io/m/gh
/* Local QA transport. Only operates on a disposable experimental tree store. */
#include "state_tree.h"
#include "state_lmdb.h"
#include "state_commitment.h"
#include "vendor/lmdb/lmdb.h"
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

static int nibble(char c) {
    if (c >= '0' && c <= '9') return c - '0';
    if (c >= 'a' && c <= 'f') return c - 'a' + 10;
    return -1;
}
static int unhex(uint8_t *out, const char *s, size_t n) {
    if (!s || strlen(s) != n * 2) return -1;
    for (size_t i = 0; i < n; i++) {
        int a = nibble(s[i * 2]), b = nibble(s[i * 2 + 1]);
        if (a < 0 || b < 0) return -1;
        out[i] = (uint8_t)(a * 16 + b);
    }
    return 0;
}
static void hex(const uint8_t *p, size_t n) { for (size_t i = 0; i < n; i++) printf("%02x", p[i]); }
static uint64_t le64(const uint8_t *p) {
    uint64_t n = 0;
    for (unsigned i = 0; i < 8; i++) n |= (uint64_t)p[i] << (i * 8);
    return n;
}
static int codec(uint8_t out[32], const char *kind, const char *encoded) {
    uint8_t data[44 + STATE_CONTEXT_MAX];
    if (!kind || !encoded || (strlen(encoded) & 1) || strlen(encoded) / 2 > sizeof data) return -1;
    size_t length = strlen(encoded) / 2;
    if (unhex(data, encoded, length)) return -1;
    if (!strcmp(kind, "account") && length == 56)
        return state_account_value(out, data, le64(data + 32), le64(data + 40), le64(data + 48));
    if (!strcmp(kind, "totals") && length == 40) {
        state_totals totals = {le64(data), le64(data + 8), le64(data + 16), le64(data + 24), le64(data + 32)};
        return state_totals_value(out, &totals);
    }
    if (!strcmp(kind, "checkpoint") && length == 128) {
        state_checkpoint checkpoint = {.height = le64(data + 72), .accounts = le64(data + 80), .records = le64(data + 88)};
        memcpy(checkpoint.network, data, 8); memcpy(checkpoint.genesis, data + 8, 32);
        memcpy(checkpoint.tip, data + 40, 32); memcpy(checkpoint.map_root, data + 96, 32);
        return state_checkpoint_value(out, &checkpoint);
    }
    if (!strcmp(kind, "context") && length >= 44) {
        uint32_t declared = (uint32_t)data[40] | (uint32_t)data[41] << 8 | (uint32_t)data[42] << 16 | (uint32_t)data[43] << 24;
        if (declared != length - 44) return -1;
        return state_context_value(out, le64(data), data + 8, data + 44, length - 44);
    }
    if (strlen(kind) == 4 && !memcmp(kind, "key", 3) && kind[3] >= '0' && kind[3] <= '2' && length == 32)
        return state_record_key(out, (unsigned)(kind[3] - '0'), data);
    return -1;
}
/* Corrupt disposable data only while no state_db environment is open. */
static int damage(const char *directory, const char *kind) {
    MDB_env *env = NULL; MDB_txn *txn = NULL; MDB_dbi meta, nodes, accounts;
    int result = 1;
    if (mdb_env_create(&env) || mdb_env_set_maxdbs(env, 3) ||
        mdb_env_open(env, directory, MDB_NOTLS, 0600) || mdb_txn_begin(env, NULL, 0, &txn) ||
        mdb_dbi_open(txn, NULL, 0, &meta) || mdb_dbi_open(txn, "nodes", 0, &nodes) ||
        mdb_dbi_open(txn, "accounts", 0, &accounts)) goto done;
    MDB_val key = {4, "root"}, value;
    if (!strcmp(kind, "account")) {
        MDB_cursor *cursor = NULL;
        if (mdb_cursor_open(txn, accounts, &cursor)) goto done;
        if (mdb_cursor_get(cursor, &key, &value, MDB_FIRST) || value.mv_size != 24) { mdb_cursor_close(cursor); goto done; }
        uint8_t record[24]; memcpy(record, value.mv_data, sizeof record); record[0] ^= 1;
        value = (MDB_val){sizeof record, record};
        int code = mdb_cursor_put(cursor, &key, &value, MDB_CURRENT); mdb_cursor_close(cursor);
        if (code) goto done;
    } else {
        if (mdb_get(txn, meta, &key, &value) || value.mv_size != STATE_REF_BYTES) goto done;
        uint8_t loc[STATE_KEY_BYTES]; memcpy(loc, value.mv_data, sizeof loc);
        key = (MDB_val){sizeof loc, loc};
        if (!strcmp(kind, "missing-root")) { if (mdb_del(txn, nodes, &key, NULL)) goto done; }
        else if (!strcmp(kind, "root")) {
            if (mdb_get(txn, nodes, &key, &value) || !value.mv_size || value.mv_size > STATE_NODE_MAX) goto done;
            uint8_t record[STATE_NODE_MAX]; size_t length = value.mv_size;
            memcpy(record, value.mv_data, length); record[length - 1] ^= 1;
            value = (MDB_val){length, record}; if (mdb_put(txn, nodes, &key, &value, 0)) goto done;
        } else goto done;
    }
    MDB_txn *committing = txn; txn = NULL;
    result = mdb_txn_commit(committing) ? 1 : 0;
done:
    if (txn) mdb_txn_abort(txn);
    if (env) mdb_env_close(env);
    return result;
}
int main(int argc, char **argv) {
    if (argc == 4 && !strcmp(argv[2], "--damage")) return damage(argv[1], argv[3]);
    if (argc != 2) return 2;
    size_t map_bytes = 128u * 1024u * 1024u;
    const char *limit = getenv("STATE_TREE_TEST_MAP_BYTES");
    if (limit) map_bytes = (size_t)strtoull(limit, NULL, 10);
    state_db *db = state_db_open(argv[1], map_bytes);
    if (!db) return 3;
    char line[40000], *save;
    state_proof *proof = calloc(1, sizeof *proof);
    if (!proof) { state_db_close(db); return 4; }
    while (fgets(line, sizeof line, stdin)) {
        char *op = strtok_r(line, " \n", &save), *a = strtok_r(NULL, " \n", &save);
        char *b = strtok_r(NULL, " \n", &save), *c = strtok_r(NULL, " \n", &save);
        uint8_t key[32], value[32], root[32], bytes[104 + 256 * 68]; size_t nodes;
        int result = -1;
        if (!op) continue;
        if (!strcmp(op, "codec")) {
            if (codec(root, a, b)) puts("error");
            else { hex(root, 32); putchar('\n'); }
            fflush(stdout); continue;
        }
        if (!strcmp(op, "verify")) {
            if (!unhex(key, a, 32) && !unhex(root, b, 32) && c && strlen(c) / 2 <= sizeof bytes &&
                !(strlen(c) & 1) && !unhex(bytes, c, strlen(c) / 2) && !state_proof_decode(proof, bytes, strlen(c) / 2))
                result = state_verify(root, key, proof, value);
            printf("verify %d\n", result); fflush(stdout); continue;
        }
        int account_op = !strcmp(op, "aset") || !strcmp(op, "aabort") || !strcmp(op, "acrash");
        int writable = account_op || !strcmp(op, "set") || !strcmp(op, "delete") || !strcmp(op, "abort") || !strcmp(op, "crash");
        if (state_db_begin(db, writable)) goto failed;
        if (writable) {
            if (unhex(key, a, 32)) goto failed;
            if (account_op) {
                if (unhex(value, b, 24)) goto failed;
                state_account account = {le64(value), le64(value + 8), le64(value + 16)};
                result = state_db_account_set(db, key, &account);
            } else if (!strcmp(op, "delete")) result = state_db_delete(db, key);
            else {
                if (unhex(value, b, 32)) goto failed;
                result = state_db_set(db, key, value);
            }
            if (result) goto failed;
            if (!strcmp(op, "abort") || !strcmp(op, "aabort")) { state_db_abort(db); puts("aborted"); fflush(stdout); continue; }
            if (!strcmp(op, "crash") || !strcmp(op, "acrash")) _exit(73);
        } else if (!strcmp(op, "aget")) {
            state_account account;
            if (unhex(key, a, 32)) goto failed;
            result = state_db_account_get(db, key, &account, proof);
            if (result < 0) goto failed;
            if (state_db_commit(db)) goto failed;
            if (result) {
                printf("account %llu %llu %llu\n", (unsigned long long)account.balance,
                    (unsigned long long)account.nonce, (unsigned long long)account.shares);
            } else puts("absent");
            fflush(stdout); continue;
        } else if (!strcmp(op, "acount")) {
            if (state_db_account_count(db, &nodes) || state_db_commit(db)) goto failed;
            printf("accounts %zu\n", nodes); fflush(stdout); continue;
        } else if (!strcmp(op, "proof")) {
            if (unhex(key, a, 32)) goto failed;
            result = state_db_get(db, key, value, proof);
            if (result < 0) goto failed;
        } else if (strcmp(op, "root")) goto failed;
        if (state_db_root(db, root) || state_db_nodes(db, &nodes)) goto failed;
        size_t length = !strcmp(op, "proof") ? state_proof_encode(bytes, sizeof bytes, proof) : 0;
        if (!strcmp(op, "proof") && !length) goto failed;
        if (state_db_commit(db)) goto failed;
        hex(root, 32); printf(" %zu", nodes);
        if (length) { printf(" %d ", result); hex(bytes, length); }
        putchar('\n'); fflush(stdout); continue;
failed:
        state_db_abort(db); puts("error"); fflush(stdout);
    }
    free(proof); state_db_close(db);
    return ferror(stdin) ? 5 : 0;
}
