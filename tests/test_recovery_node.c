// 📡 Signals → https://194-242-56-10.sslip.io/m/gh
/* Actual public proofs qualify admission/restart. Synthetic records separately
 * exercise accounting, epoch rollover and deep undo; they are NOT proof tests.
 * Commit/process-loss hooks exist only in this translation unit. */
#include <assert.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/wait.h>
#include <unistd.h>
#include "share.h"
#include "ledger.h"
#include "vendor/lmdb/lmdb.h"

static int proofs, forbid_proofs, lose_commit, commit_number, lose_after;
static int interrupt_after;
static int interrupt_import(void) { return interrupt_after && proofs >= interrupt_after; }
static int counted_verify(const share_t *s, bn *out) {
    assert(!forbid_proofs); proofs++;
    return share_verify(s, out);
}
static int losing_commit(MDB_txn *transaction) {
    int lose = lose_commit && ++commit_number == lose_commit;
    if (lose && !lose_after) _exit(73);
    int result = mdb_txn_commit(transaction);
    if (lose && lose_after) _exit(73);
    return result;
}
#define mdb_txn_commit losing_commit
#include "../src/recovery.c"
#undef mdb_txn_commit
#define share_verify counted_verify
#include "../src/chain.c"
#undef share_verify

static void wait_exit(pid_t pid, int expected) {
    int status;
    assert(pid > 0 && waitpid(pid, &status, 0) == pid);
    if (!WIFEXITED(status) || WEXITSTATUS(status) != expected) {
        fprintf(stderr, "child status=%d expected=%d\n", status, expected);
        abort();
    }
}
static void clean(const char *dir) {
    char path[256];
    const char *files[] = {"state.lmdb/data.mdb", "state.lmdb/lock.mdb", "state.lmdb/node.lock", CHAIN_FILE};
    for (unsigned i = 0; i < sizeof files / sizeof *files; i++) {
        snprintf(path, sizeof path, "%s/%s", dir, files[i]); unlink(path);
    }
    snprintf(path, sizeof path, "%s/state.lmdb", dir); assert(!rmdir(path)); assert(!rmdir(dir));
}
static void compare(ledger_t *ledger) {
    ledger_t reference = {0}; assert(!ledger_build(&reference));
    assert(ledger->n == reference.n && ledger->escrow == reference.escrow && ledger->txs == reference.txs);
    assert(ledger->blocks == reference.blocks && ledger->sci_paid == reference.sci_paid && ledger->sci_claims == reference.sci_claims);
    for (int i = 0; i < reference.n; i++) {
        const acct_t *a = ledger_acct(ledger, reference.a[i].addr, 0);
        assert(a && a->amt == reference.a[i].amt && a->nonce == reference.a[i].nonce && a->shares == reference.a[i].shares);
    }
    ledger_free(&reference);
}
static int synthetic(int parent, const ledger_t *state) {
    entry_t p; assert(!chain_header(parent, &p));
    int index = chain_count();
    tx_t transaction = {0};
    sci_t science[2] = {{(uint64_t)(index % 23), SCI_G_MIN}, {(uint64_t)(index % 23 + 1), SCI_G_MIN + 8}};
    entry_t entry = {.parent = parent, .height = p.height + 1, .work = p.work + 1,
        .tlen = index % 7 ? SHARE_K : BLOCK_K, .nsci = 2, .sci = science};
    entry.s = (share_t){.version = SHARE_VERSION, .rsv = NETWORK_MARKER, .height = entry.height,
        .bits = 384 + (index % 8) * 8, .time = GENESIS_TIME + (uint64_t)index};
    entry.s.miner[0] = (uint8_t)(1 + index % 19);
    if (index % 13 == 0 && p.height > 20) {
        /* Synthetic admission bypasses signatures. Both valid ledger spends
         * and invalid nonces exercise the unchanged accounting arithmetic. */
        transaction.from[0] = 1; transaction.to[0] = 200;
        transaction.amount = 10; transaction.fee = 1; transaction.nonce = UINT64_MAX;
        if (state && state->n && index % 26) {
            memcpy(transaction.from, state->a[0].addr, 32);
            transaction.nonce = state->a[0].nonce;
        }
        entry.ntx = 1; entry.txs = &transaction;
    }
    assert(!share_root(entry.s.tx_root, entry.txs, entry.ntx, science, 2));
    share_id(entry.id, &entry.s);
    uint8_t raw[SHARE_MSG_MAX];
    size_t length = share_msg(raw, sizeof raw, &entry.s, entry.txs, entry.ntx, science, 2);
    assert(length && !save_entry(&entry, raw, length, 1));
    return index;
}
static void public_history(void) {
    char dir[] = "/tmp/constella-recovery-proof-XXXXXX", path[256]; assert(mkdtemp(dir));
    snprintf(path, sizeof path, "%s/%s", dir, CHAIN_FILE);
    FILE *in = fopen("tests/fixtures/sync-fork.testnet-v5", "rb"), *out = fopen(path, "wb");
    assert(in && out);
    int c; while ((c = fgetc(in)) != EOF) assert(fputc(c, out) != EOF);
    assert(!ferror(in) && !fclose(in) && !fclose(out));
    pid_t pid = fork();
    if (!pid) {
        assert(!setenv("CONSTELLA_REINDEX", "1", 1));
        interrupt_after = 10; chain_set_interrupt(interrupt_import);
        assert(chain_init(dir, NULL) == -1 && proofs == 10);
        _exit(0);
    }
    wait_exit(pid, 0);
    pid = fork();
    if (!pid) {
        assert(!setenv("CONSTELLA_REINDEX", "1", 1));
        assert(!chain_init(dir, NULL) && proofs == 19 && chain_count() == 30);
        ledger_t ledger = {0}; assert(!ledger_sync(&ledger)); compare(&ledger);
        ledger_free(&ledger); recovery_close(); _exit(0);
    }
    wait_exit(pid, 0);
    pid = fork();
    if (!pid) {
        forbid_proofs = 1;
        assert(!chain_init(dir, NULL) && !proofs && chain_count() == 30);
        ledger_t ledger = {0}; assert(!ledger_sync(&ledger)); compare(&ledger);
        ledger_free(&ledger); recovery_close(); _exit(0);
    }
    wait_exit(pid, 0);
    in = fopen("tests/fixtures/sync-fork.testnet-v5", "rb"); out = fopen(path, "rb"); assert(in && out);
    do { c = fgetc(in); assert(fgetc(out) == c); } while (c != EOF);
    assert(!ferror(in) && !ferror(out)); fclose(in); fclose(out);
    clean(dir);
}
static void histories(void) {
    char dir[] = "/tmp/constella-recovery-ledger-XXXXXX"; assert(mkdtemp(dir));
    pid_t pid = fork();
    if (!pid) {
        assert(!chain_init(dir, NULL));
        ledger_t ledger = {0}; assert(!ledger_sync(&ledger));
        for (int height = 1; height <= 780; height++) {
            synthetic(chain_tip(), &ledger); assert(!ledger_sync(&ledger));
            if (height % 128 == 0) compare(&ledger);
        }
        compare(&ledger); ledger_free(&ledger); recovery_close(); _exit(0);
    }
    wait_exit(pid, 0);
    pid = fork();
    if (!pid) {
        forbid_proofs = 1; assert(!chain_init(dir, NULL));
        ledger_t ledger = {0}; assert(!ledger_sync(&ledger)); compare(&ledger);
        int fork = chain_at_height(500);
        for (int i = 0; i < 285; i++) fork = synthetic(fork, NULL);
        /* No accounting commit before death: proofs/indexes are ahead. */
        _exit(0);
    }
    wait_exit(pid, 0);
    /* Lose the process on both sides of a real accounting COMMIT, including
     * deep undo and later reapplication. Restart must match full replay. */
    for (int phase = 0; phase < 4; phase++) {
        pid = fork();
        if (!pid) {
            forbid_proofs = 1; assert(!chain_init(dir, NULL));
            lose_commit = 135; commit_number = 0; lose_after = phase % 2;
            ledger_t ledger = {0}; (void)ledger_sync(&ledger); _exit(99);
        }
        wait_exit(pid, 73);
    }
    pid = fork();
    if (!pid) {
        forbid_proofs = 1; assert(!chain_init(dir, NULL));
        ledger_t ledger = {0}; assert(!ledger_sync(&ledger)); compare(&ledger);
        ledger_free(&ledger); recovery_close(); _exit(0);
    }
    wait_exit(pid, 0);
    pid = fork();
    if (!pid) {
        assert(!chain_init(dir, NULL));
        uint8_t key[4] = {0}, record[128]; size_t length = sizeof record;
        assert(recovery_get(REC_ACCOUNTS, key, sizeof key, record, &length) == 1);
        record[40] ^= 1;
        assert(!recovery_begin() && !recovery_put(REC_ACCOUNTS, key, sizeof key, record, length, 0) && !recovery_commit());
        recovery_close(); _exit(0);
    }
    wait_exit(pid, 0);
    pid = fork();
    if (!pid) {
        assert(!chain_init(dir, NULL)); ledger_t ledger = {0};
        assert(ledger_sync(&ledger) == -1);
        uint8_t key[4] = {0}, record[128]; size_t length = sizeof record;
        assert(recovery_get(REC_ACCOUNTS, key, sizeof key, record, &length) == 1);
        record[40] ^= 1; /* Restore exactly the fixture byte changed above. */
        assert(!recovery_begin() && !recovery_put(REC_ACCOUNTS, key, sizeof key, record, length, 0) && !recovery_commit());
        assert(!ledger_sync(&ledger)); compare(&ledger);
        ledger_free(&ledger);
        entry_t old; assert(!chain_header(chain_tip(), &old));
        recovery_key(key, (uint32_t)chain_tip());
        assert(!recovery_begin() && !recovery_delete(REC_UNDO, key, sizeof key) && !recovery_commit());
        synthetic(old.parent, NULL);
        /* Missing undo is independently refused, with otherwise valid state. */
        assert(ledger_sync(&ledger) == -1);
        ledger_free(&ledger); recovery_close(); _exit(0);
    }
    wait_exit(pid, 0); clean(dir);
}
int main(void) {
    assert(!setenv("CONSTELLA_DB_MAP_MB", "64", 1));
    public_history(); histories();
    puts("durable node: real-proof restart without proof replay, epoch accounting/full-replay equality, deep reorg, process loss before/after commit and corruption refusal PASS");
    return 0;
}
