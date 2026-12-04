/* Real proofs qualify the retained fixture; synthetic histories separately
 * qualify accounting/forks/faults. No synthetic proof-validity claim is made. */
#include <assert.h>
#include <errno.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/wait.h>
#include <unistd.h>
#include <dirent.h>
#include <fcntl.h>
#include "state_lmdb.h"
#include "ledger.h"
#include "share.h"
#include "wallet.h"
#include "mempool.h"
#include "vendor/lmdb/lmdb.h"

int reference_ledger_build(ledger_t *);
acct_t *reference_ledger_acct(ledger_t *, const uint8_t[32], int);
void reference_ledger_free(ledger_t *);

static int proof_calls, forbid_proofs, lose_commit, commit_count, lose_after;
static int fail_put, put_count, fail_put_after, put_injected, fail_commit;
static MDB_env *fail_commit_env;
static int verify_counted(const share_t *s, bn *p) {
    assert(!forbid_proofs); proof_calls++; return share_verify(s, p);
}
static int commit_hook(MDB_txn *txn) {
    MDB_envinfo info; assert(!mdb_env_info(mdb_txn_env(txn), &info));
    int writable = mdb_txn_id(txn) > info.me_last_txnid;
    int lose = writable && lose_commit && ++commit_count == lose_commit;
    if (lose && !lose_after) _exit(73);
    if (writable && fail_commit && (!fail_commit_env || fail_commit_env == mdb_txn_env(txn))) { fail_commit = 0; mdb_txn_abort(txn); return MDB_MAP_FULL; }
    int result = mdb_txn_commit(txn);
    if (lose && lose_after) _exit(73);
    return result;
}
static int put_hook(MDB_txn *txn, MDB_dbi dbi, MDB_val *key, MDB_val *value, unsigned flags) {
    int inject = fail_put && ++put_count == fail_put;
    if (inject && !fail_put_after) { put_injected = 1; return MDB_MAP_FULL; }
    int result = mdb_put(txn, dbi, key, value, flags);
    if (inject) { put_injected = 1; return MDB_MAP_FULL; }
    return result;
}
#define mdb_txn_commit commit_hook
#define mdb_put put_hook
#include "../src/state_lmdb.c"
#undef mdb_put
#undef mdb_txn_commit
#define share_verify verify_counted
#include "../src/chain.c"
#undef share_verify
#include "../src/ledger.c"

static void wait_exit(pid_t pid, int expected) {
    int status; assert(pid > 0 && waitpid(pid, &status, 0) == pid);
    if (!WIFEXITED(status) || WEXITSTATUS(status) != expected) {
        fprintf(stderr, "child status=%d expected=%d\n", status, expected); abort();
    }
}
static void state_path(char out[512], const char *dir) { assert(snprintf(out, 512, "%s/ledger", dir) < 512); }
static void clean_store(const char *directory) {
    char path[512]; const char *names[] = {"data.mdb", "lock.mdb"};
    for (unsigned i = 0; i < 2; i++) { snprintf(path, sizeof path, "%s/%s", directory, names[i]); assert(!unlink(path)); }
    assert(!rmdir(directory));
}
static void clean(const char *dir) {
    char path[512]; state_path(path, dir); clean_store(path);
    const char *files[] = {"state.lmdb/data.mdb", "state.lmdb/lock.mdb", "state.lmdb/node.lock", CHAIN_FILE};
    for (unsigned i = 0; i < sizeof files / sizeof *files; i++) {
        snprintf(path, sizeof path, "%s/%s", dir, files[i]); assert(!unlink(path) || errno == ENOENT);
    }
    snprintf(path, sizeof path, "%s/state.lmdb", dir); assert(!rmdir(path)); assert(!rmdir(dir));
}
static void compare(ledger_t *ledger) {
    ledger_t reference = {0}; assert(!reference_ledger_build(&reference));
    assert(!ledger->a && !ledger->idx && !ledger->n && !ledger->cap);
    assert(ledger->escrow == reference.escrow && ledger->txs == reference.txs && ledger->blocks == reference.blocks &&
        ledger->sci_paid == reference.sci_paid && ledger->sci_claims == reference.sci_claims);
    uint8_t root[32], checkpoint[32]; uint64_t accounts;
    assert(!ledger_disk_root(ledger, root, checkpoint, &accounts) && accounts == (uint64_t)reference.n);
    char rebuild[] = "/tmp/constella-state-rebuild-XXXXXX"; assert(mkdtemp(rebuild));
    state_db *db = state_db_open(rebuild, 64u * 1024u * 1024u); assert(db && !state_db_begin(db, 1));
    for (int i = reference.n - 1; i >= 0; i--) {
        acct_t actual, expected = reference.a[i];
        assert(ledger_read_account(ledger, expected.addr, &actual) == 1 && actual.amt == expected.amt &&
            actual.nonce == expected.nonce && actual.shares == expected.shares);
        uint8_t key[32], value[32];
        assert(!state_record_key(key, STATE_ACCOUNT, expected.addr) &&
            !state_account_value(value, expected.addr, expected.amt, expected.nonce, expected.shares) && !state_db_set(db, key, value));
    }
    state_totals totals = {reference.escrow, reference.txs, reference.sci_paid, reference.blocks, reference.sci_claims};
    uint8_t key[32], value[32], zero[32] = {0};
    assert(!state_record_key(key, STATE_TOTALS, zero) && !state_totals_value(value, &totals) && !state_db_set(db, key, value));
    entry_t tip; assert(!chain_header(chain_tip(), &tip)); uint32_t count = disk_context_count(tip.height);
    for (int index = chain_tip(); count; count--) {
        entry_t entry; uint8_t raw[SHARE_MSG_MAX], logical[32] = {0};
        assert(!chain_header(index, &entry)); size_t length = chain_msg(index, raw, sizeof raw); assert(length);
        recovery_key(logical + 28, entry.height);
        assert(!state_record_key(key, STATE_CONTEXT, logical) && !state_context_value(value, entry.height, entry.id, raw, length) &&
            !state_db_set(db, key, value)); index = entry.parent;
    }
    uint8_t rebuilt[32]; assert(!state_db_root(db, rebuilt) && !memcmp(root, rebuilt, 32));
    assert(!state_db_commit(db)); state_db_close(db); clean_store(rebuild);
    reference_ledger_free(&reference);
}
static int synthetic(int parent, ledger_t *state) {
    entry_t p; assert(!chain_header(parent, &p)); int index = chain_count();
    tx_t transactions[4] = {0};
    sci_t claims[2] = {{(uint64_t)(index % 23), SCI_G_MIN}, {(uint64_t)(index % 23 + 1), SCI_G_MIN + 8}};
    entry_t entry = {.parent = parent, .height = p.height + 1, .work = p.work + 1,
        .tlen = index % 7 ? SHARE_K : BLOCK_K, .nsci = 2, .sci = claims};
    entry.s = (share_t){.version = SHARE_VERSION, .rsv = NETWORK_MARKER, .height = entry.height,
        .bits = (uint16_t)(384 + (index % 8) * 8), .time = GENESIS_TIME + (uint64_t)index};
    memcpy(entry.s.prev,p.id,32);
    entry.s.miner[0] = (uint8_t)(1 + index % 19);
    if (state && index % 13 == 0 && p.height > 20) {
        acct_t source; uint8_t address[32] = {1};
        assert(ledger_read_account(state, address, &source) == 1);
        /* Distinct, self, miner=source and miner=recipient payment paths. */
        for (unsigned i = 0; i < 4; i++) {
            memcpy(transactions[i].from, address, 32); transactions[i].to[0] = (uint8_t)(100 + index % 100);
            transactions[i].to[1] = (uint8_t)index; transactions[i].to[2] = (uint8_t)i;
            transactions[i].amount = 10; transactions[i].fee = i == 3 ? 0 : 1; transactions[i].nonce = source.nonce + i;
        }
        memcpy(transactions[1].to, address, 32);
        if (index % 26) memcpy(entry.s.miner, address, 32);
        else memcpy(transactions[2].to, entry.s.miner, 32);
        transactions[3].nonce = UINT64_MAX; /* deterministic skipped transaction */
        entry.ntx = 4; entry.txs = transactions;
    }
    assert(!share_root(entry.s.tx_root, entry.txs, entry.ntx, claims, 2)); share_id(entry.id, &entry.s);
    uint8_t raw[SHARE_MSG_MAX]; size_t length = share_msg(raw, sizeof raw, &entry.s, entry.txs, entry.ntx, claims, 2);
    assert(length && !save_entry(&entry, raw, length, 1)); return index;
}
static void real_history(void) {
    char dir[] = "/tmp/constella-disk-real-XXXXXX", path[512]; assert(mkdtemp(dir));
    snprintf(path, sizeof path, "%s/%s", dir, CHAIN_FILE);
    FILE *in = fopen("tests/fixtures/sync-fork.testnet-v5", "rb"), *out = fopen(path, "wb"); assert(in && out);
    int ch; while ((ch = fgetc(in)) != EOF) assert(fputc(ch, out) != EOF); assert(!ferror(in)); assert(!fclose(in) && !fclose(out));
    state_path(path, dir); assert(!mkdir(path, 0700));
    pid_t pid = fork();
    if (!pid) {
        assert(!setenv("CONSTELLA_REINDEX", "1", 1) && !chain_init(dir, NULL) && proof_calls == 29);
        ledger_t ledger = {0}; assert(!ledger_disk_open(&ledger, path, 64u * 1024u * 1024u) && !ledger_sync(&ledger));
        compare(&ledger); ledger_free(&ledger); recovery_close(); _exit(0);
    }
    wait_exit(pid, 0); pid = fork();
    if (!pid) {
        forbid_proofs = 1; assert(!chain_init(dir, NULL) && !proof_calls);
        ledger_t ledger = {0}; assert(!ledger_disk_open(&ledger, path, 64u * 1024u * 1024u));
        assert(!ledger_sync(&ledger) && !proof_calls); compare(&ledger);
        ledger_free(&ledger); recovery_close(); _exit(0);
    }
    wait_exit(pid, 0); clean(dir);
}
static void histories_and_process_loss(void) {
    char dir[] = "/tmp/constella-disk-history-XXXXXX", path[512]; assert(mkdtemp(dir)); state_path(path, dir); assert(!mkdir(path, 0700));
    pid_t pid = fork();
    if (!pid) {
        assert(!chain_init(dir, NULL)); ledger_t ledger = {0};
        assert(!ledger_disk_open(&ledger, path, 64u * 1024u * 1024u) && !ledger_sync(&ledger)); compare(&ledger);
        for (int h = 1; h <= 780; h++) {
            int parent = chain_tip(); synthetic(parent, &ledger); assert(!ledger_sync(&ledger));
            if (h % 128 == 0 || h == 257 || h == 511 || h == 513) compare(&ledger);
            if (h == 256 || h == 257 || h == 511 || h == 512 || h == 513) {
                int main = chain_tip(); synthetic(parent, NULL); assert(!ledger_sync(&ledger)); compare(&ledger);
                /* Choose the original branch via a new extension, using the
                 * actual stored ancestry and arbitrarily deep disk undo. */
                synthetic(main, NULL); assert(!ledger_sync(&ledger)); compare(&ledger);
            }
        }
        compare(&ledger);
        int fork = chain_at_height(500);
        for (int i = 0; i < 290; i++) fork = synthetic(fork, NULL);
        /* Chain proof/index state is ahead; ledger still holds its old tip. */
        ledger_free(&ledger); recovery_close(); _exit(0);
    }
    wait_exit(pid, 0);
    for (int phase = 0; phase < 4; phase++) {
        pid = fork();
        if (!pid) {
            forbid_proofs = 1; assert(!chain_init(dir, NULL)); ledger_t ledger = {0};
            assert(!ledger_disk_open(&ledger, path, 64u * 1024u * 1024u));
            lose_commit = 130; commit_count = 0; lose_after = phase % 2;
            (void)ledger_sync(&ledger); _exit(99);
        }
        wait_exit(pid, 73);
    }
    pid = fork();
    if (!pid) {
        forbid_proofs = 1; assert(!chain_init(dir, NULL)); ledger_t ledger = {0};
        assert(!ledger_disk_open(&ledger, path, 64u * 1024u * 1024u) && !ledger_sync(&ledger)); compare(&ledger);
        ledger_free(&ledger); recovery_close(); _exit(0);
    }
    wait_exit(pid, 0); clean(dir);
}
static void write_faults(void) {
    char dir[] = "/tmp/constella-disk-fault-XXXXXX", path[512]; assert(mkdtemp(dir)); state_path(path, dir); assert(!mkdir(path, 0700));
    pid_t pid = fork();
    if (!pid) {
        assert(!chain_init(dir, NULL)); ledger_t ledger = {0};
        assert(!ledger_disk_open(&ledger, path, 64u * 1024u * 1024u));
        for (int h = 0; h < 511; h++) { synthetic(chain_tip(), &ledger); assert(!ledger_sync(&ledger)); }
        uint8_t before[32], commitment[32]; uint64_t count;
        assert(!ledger_disk_root(&ledger, before, commitment, &count));
        synthetic(chain_tip(), &ledger); /* boundary expiration, payments/reward depending on index */
        int base = ledger_tip(&ledger), target = chain_tip(), failures = 0;
        const int points[] = {1, 2, 3, 5, 17, 90, 250, 750, 1500};
        for (unsigned phase = 0; phase < 2; phase++) for (unsigned i = 0; i < sizeof points / sizeof *points; i++) {
            put_count = put_injected = 0; fail_put = points[i]; fail_put_after = (int)phase;
            int result = ledger_sync(&ledger); fail_put = 0;
            if (put_injected) {
                uint8_t actual[32]; assert(result == -1 && ledger_tip(&ledger) == base &&
                    !ledger_disk_root(&ledger, actual, commitment, &count) && !memcmp(actual, before, 32)); failures++;
            } else {
                assert(!result && ledger_tip(&ledger) == target);
                /* Rewind for the next fault position without changing chain
                 * history; test-only direct disk rewind is authenticated. */
                assert(!disk_rewind(&ledger) && !restore_tail(ledger.cache));
            }
        }
        fail_commit = 1; assert(ledger_sync(&ledger) == -1 && ledger_tip(&ledger) == base);
        assert(!ledger_sync(&ledger)); compare(&ledger); assert(failures >= 10);
        printf("disk ledger: %d before/after write failures and commit failure rolled back atomically\n", failures); fflush(stdout);
        ledger_free(&ledger); recovery_close(); _exit(0);
    }
    wait_exit(pid, 0); clean(dir);
}
static void corruptions(void) {
    for (int kind = 0; kind < 4; kind++) {
        char dir[] = "/tmp/constella-disk-corrupt-XXXXXX", path[512]; assert(mkdtemp(dir)); state_path(path, dir); assert(!mkdir(path, 0700));
        pid_t pid = fork();
        if (!pid) {
            assert(!chain_init(dir, NULL)); ledger_t ledger = {0};
            assert(!ledger_disk_open(&ledger, path, 64u * 1024u * 1024u));
            for (int i = 0; i < 20; i++) { synthetic(chain_tip(), &ledger); assert(!ledger_sync(&ledger)); }
            ledger_disk *d = ledger.disk; uint8_t before[32], commitment[32]; uint64_t count;
            assert(!ledger_disk_root(&ledger, before, commitment, &count));
            if (kind == 0) {
                /* Delete a journal, preserving the current account/tree root.
                 * Startup/sync must refuse, never silently truncate history. */
                uint8_t key[33]; disk_undo_key(key, d->meta);
                assert(!state_db_begin(d->db, 1) && !state_db_blob_delete(d->db, key, sizeof key) && !state_db_commit(d->db));
                assert(ledger_sync(&ledger) == -1 && ledger_tip(&ledger) == -1);
                acct_t absent; uint8_t unknown[32] = {255}; assert(ledger_read_account(&ledger, unknown, &absent) == -1);
            } else if (kind == 1) {
                /* Corrupt a deeper undo. Preflight must leave the original
                 * prefix unchanged before any branch mutation is attempted. */
                int index = chain_at_height(15); entry_t entry; assert(!chain_header(index, &entry));
                uint8_t key[33], saved[DISK_UNDO_MAX]; key[0] = 'U'; memcpy(key + 1, entry.id, 32); size_t length = sizeof saved;
                assert(!state_db_begin(d->db, 1) && state_db_blob_get(d->db, key, sizeof key, saved, &length) == 1);
                uint8_t damaged[DISK_UNDO_MAX]; memcpy(damaged, saved, length); damaged[length - 1] ^= 1;
                assert(!state_db_blob_put(d->db, key, sizeof key, damaged, length, 0) && !state_db_commit(d->db));
                int fork = chain_at_height(1); for (int i = 0; i < 21; i++) fork = synthetic(fork, NULL);
                assert(ledger_sync(&ledger) == -1); uint8_t after[32];
                assert(!ledger_disk_root(&ledger, after, commitment, &count) && !memcmp(before, after, 32));
                assert(!state_db_begin(d->db, 1) && !state_db_blob_put(d->db, key, sizeof key, saved, length, 0) && !state_db_commit(d->db));
                assert(!ledger_sync(&ledger)); compare(&ledger);
            } else if (kind == 2) {
                uint8_t address[32] = {1}; MDB_val key = {32, address}, value;
                assert(!state_db_begin(d->db, 1) && !mdb_get(d->db->txn, d->db->accounts, &key, &value) && value.mv_size == 24);
                uint8_t damaged[24]; memcpy(damaged, value.mv_data, sizeof damaged); damaged[0] ^= 1; value = (MDB_val){sizeof damaged, damaged};
                assert(!mdb_put(d->db->txn, d->db->accounts, &key, &value, 0) && !state_db_commit(d->db));
                acct_t result; assert(ledger_read_account(&ledger, address, &result) == -1 && ledger_tip(&ledger) == -1);
                assert(ledger_read_account(&ledger, (uint8_t[32]){255}, &result) == -1);
            } else {
                /* Network/genesis bindings are checked even when a local
                 * attacker updates the diagnostic checksum with the bytes. */
                uint8_t meta[DISK_META_BYTES]; memcpy(meta, d->meta, sizeof meta); meta[8] ^= 1; disk_hash(meta + 176, meta, 176);
                assert(!state_db_begin(d->db, 1) && !state_db_blob_put(d->db, "C", 1, meta, sizeof meta, 0) && !state_db_commit(d->db));
                assert(ledger_sync(&ledger) == -1 && ledger_tip(&ledger) == -1);
            }
            ledger_free(&ledger); recovery_close(); _exit(0);
        }
        wait_exit(pid, 0); clean(dir);
    }
}
typedef struct { acct_t account; int failed; } fake_accounts;
static int fake_read(void *context, const uint8_t address[32], acct_t *out) {
    fake_accounts *fake = context;
    if (fake->failed) return -1;
    if (memcmp(address, fake->account.addr, 32)) return 0;
    *out = fake->account; return 1;
}
static void mempool_read_failures(void) {
    fake_accounts fake = {.account = {.amt = 1000}}; uint8_t seed[32] = {1}; wallet_t wallet;
    wallet_from_seed(&wallet, seed); memcpy(fake.account.addr, wallet.pk, 32);
    ledger_account_io io = {&fake, fake_read, NULL}; ledger_t ledger = {.accounts = &io};
    assert(!mempool_revalidate(&ledger));
    tx_t tx = {.amount = 10, .fee = 1}; memcpy(tx.from, wallet.pk, 32); tx.to[0] = 99; tx_sign(&tx, wallet.sk);
    assert(mempool_add(&tx, &ledger) == MP_ADDED && mempool_count() == 1);
    fake.failed = 1;
    tx_t next = tx; next.nonce = 1;
    assert(mempool_add(&next, &ledger) == MP_ERROR && mempool_revalidate(&ledger) == -1 && mempool_count() == 1);
    fake.failed = 0;
    assert(mempool_add(&tx, &ledger) == MP_DUP && mempool_next_nonce(&ledger, wallet.pk) == 1);
    acct_t owned; assert(ledger_read_account(&ledger, wallet.pk, &owned) == 1); owned.amt = 0;
    assert(ledger_read_account(&ledger, wallet.pk, &owned) == 1 && owned.amt == 1000);
}
static int first_cold_entry(const void *key, size_t kn, const void *value, size_t vn, void *out) {
    if (kn == 4 && recovery_key_read(key) == 1 && cold_reference(value, vn))
        memcpy(out, value, COLD_REF_BYTES);
    return 0;
}
static void archive_filename(char out[1024], const char *directory, const uint8_t ref[COLD_REF_BYTES]) {
    char hash[65];
    hex_enc(hash, ref + 4, 32);
    assert(snprintf(out, 1024, "%s/%s.bin", directory, hash) < 1024);
}
static void flip_archive(const char *directory, const uint8_t ref[COLD_REF_BYTES]) {
    char path[1024];
    archive_filename(path, directory, ref);
    int fd = open(path, O_RDWR | O_CLOEXEC);
    assert(fd >= 0);
    uint8_t b;
    off_t at = (off_t)recovery_read64(ref + 36);
    assert(pread(fd, &b, 1, at) == 1);
    b ^= 1;
    assert(pwrite(fd, &b, 1, at) == 1 && !fsync(fd));
    close(fd);
}
static void clean_archive(const char *directory) {
    DIR *dir = opendir(directory);
    assert(dir);
    struct dirent *entry;
    char path[1024];
    while ((entry = readdir(dir)))
        if (strcmp(entry->d_name, ".") && strcmp(entry->d_name, "..")) {
            assert(snprintf(path, sizeof path, "%s/%s", directory, entry->d_name) < (int)sizeof path);
            assert(!unlink(path));
        }
    closedir(dir);
    assert(!rmdir(directory));
}
static void archive_lifecycle(void) {
    char dir[] = "/tmp/constella-native-cold-XXXXXX", path[512], a[512], b[512], held[512], snapshot[512];
    assert(mkdtemp(dir));
    state_path(path, dir);
    assert(!mkdir(path, 0700));
    snprintf(a, sizeof a, "%s/a", dir);
    snprintf(b, sizeof b, "%s/b", dir);
    snprintf(held, sizeof held, "%s/b-held", dir);
    snprintf(snapshot, sizeof snapshot, "%s/state.snapshot", dir);
    assert(!mkdir(a, 0700) && !mkdir(b, 0700));
    pid_t pid = fork();
    assert(pid >= 0);
    if (!pid) {
        assert(!chain_init(dir, NULL));
        ledger_t ledger = {0};
        assert(!ledger_disk_open(&ledger, path, 64u * 1024u * 1024u));
        assert(!ledger_sync(&ledger));
        for (int i = 0; i < 530; i++) {
            synthetic(chain_tip(), &ledger);
            assert(!ledger_sync(&ledger));
        }
        compare(&ledger);
        assert(!ledger_snapshot_export(&ledger, snapshot, 8u << 20));
        state_snapshot_info info;
        assert(!state_snapshot_check(snapshot, &info, 8u << 20, 100000));
        uint8_t root[32], commitment[32], oldroot[32], oldcommitment[32];
        uint64_t accounts;
        assert(!ledger_disk_root(&ledger, oldroot, oldcommitment, &accounts));
        assert(ledger_archive_before(&ledger, 128, a, b, 0, 8u << 20, snapshot) ==
               -1); // same physical filesystem needs explicit QA override
        // Both archives can be durable while publication fails. No reference
        // or root may leak from the aborted state transaction, and retry must
        // safely reuse the identical create-only archive objects.
        fail_commit_env = ledger.disk->db->env;
        fail_commit = 1;
        assert(ledger_archive_before(&ledger, 128, a, b, 1, 8u << 20, snapshot) == -1);
        assert(!fail_commit);
        fail_commit_env = NULL;
        assert(!ledger_disk_root(&ledger, root, commitment, &accounts) && !memcmp(root, oldroot, 32) &&
               !memcmp(commitment, oldcommitment, 32));
        assert(!ledger_archive_before(&ledger, 128, a, b, 1, 8u << 20, snapshot));
        assert(!ledger_disk_root(&ledger, root, commitment, &accounts) && !memcmp(root, oldroot, 32) &&
               !memcmp(commitment, oldcommitment, 32));
        uint8_t ref[COLD_REF_BYTES] = {0};
        assert(!recovery_each(REC_ENTRIES, first_cold_entry, ref) && cold_reference(ref, sizeof ref));
        flip_archive(a, ref);
        uint8_t key[4], raw[SHARE_MSG_MAX + 64];
        size_t length = sizeof raw;
        recovery_key(key, 1);
        assert(recovery_get(REC_ENTRIES, key, 4, raw, &length) == 1); // copy B rescues corrupt copy A
        assert(!rename(b, held));
        length = sizeof raw;
        assert(recovery_get(REC_ENTRIES, key, 4, raw, &length) == -3 && recovery_archive_unavailable() &&
               !recovery_failed());
        assert(!rename(held, b));
        flip_archive(a, ref);
        length = sizeof raw;
        assert(recovery_get(REC_ENTRIES, key, 4, raw, &length) == 1 && !recovery_archive_unavailable());
        entry_t old;
        assert(!chain_header(100, &old));
        uint8_t undo_key[33] = {'U'}, undo_ref[COLD_REF_BYTES];
        memcpy(undo_key + 1, old.id, 32);
        state_db *db = ledger.disk->db;
        assert(!state_db_begin(db, 0));
        MDB_val k = {33, undo_key}, v;
        assert(!mdb_get(db->txn, db->records, &k, &v) && cold_reference(v.mv_data, v.mv_size));
        memcpy(undo_ref, v.mv_data, sizeof undo_ref);
        state_db_abort(db);
        int original = ledger_tip(&ledger), parent = 80;
        for (int i = 0; i < 460; i++)
            parent = synthetic(parent, NULL);
        assert(!rename(b, held));
        flip_archive(a, undo_ref);
        assert(ledger_sync(&ledger) == -1 && ledger_tip(&ledger) == original);
        assert(!ledger_disk_root(&ledger, root, commitment, &accounts) && !memcmp(root, oldroot, 32) &&
               !memcmp(commitment, oldcommitment, 32));
        assert(!rename(held, b));
        flip_archive(a, undo_ref);
        assert(!ledger_sync(&ledger));
        compare(&ledger);
        assert(ledger_archive_before(&ledger, 128, a, b, 1, 8u << 20, snapshot) ==
               -1); // stale witness is not approval for a changed state
        ledger_free(&ledger);
        recovery_close();
        _exit(0);
    }
    wait_exit(pid, 0);
    assert(!unlink(snapshot));
    clean_archive(a);
    clean_archive(b);
    clean(dir);
}
int main(int argc, char **argv) {
    assert(!setenv("CONSTELLA_DB_MAP_MB", "64", 1));
    if (argc == 2 && !strcmp(argv[1], "--archive")) {
        archive_lifecycle();
        puts("native snapshots/archive/fallback/deep-reorg PASS");
        return 0;
    }
    assert(argc == 1);
    real_history();
    histories_and_process_loss();
    write_faults();
    corruptions();
    mempool_read_failures();
    archive_lifecycle();
    puts("disk ledger: frozen-oracle accounts/totals, complete rebuilt roots, owned reads, epoch/fork "
         "recovery and process loss PASS");
    return 0;
}
