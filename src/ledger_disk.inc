/* Isolated development backend. Shared arithmetic above uses owned account IO.
 * Every transition commits accounts, tree, context, totals, tip and undo in one
 * LMDB transaction. History remains retained; pruning is a later milestone. */
#include "state_lmdb.h"
#include "state_commitment.h"
#include "state_snapshot.h"

#define DISK_META_BYTES 208
#define DISK_TOUCH_MAX (PPLNS_N + SCI_WINDOW * SHARE_MAX_SCI + SHARE_MAX_TX * 3 + 2)
#define DISK_UNDO_HEAD (4 + 2 * DISK_META_BYTES + 4)
#define DISK_UNDO_MAX (DISK_UNDO_HEAD + DISK_TOUCH_MAX * 57 + 32)
_Static_assert(DISK_UNDO_MAX <= STATE_BLOB_MAX, "undo exceeds storage bound");
_Static_assert(TAIL_N + SCI_EPOCH <= 512, "review continuation context bound");

typedef struct { uint8_t address[32]; state_account before; uint8_t existed; } disk_change;
typedef struct ledger_disk {
    state_db *db;
    ledger_account_io io;
    uint8_t meta[DISK_META_BYTES];
    disk_change changed[DISK_TOUCH_MAX];
    uint8_t journal[DISK_UNDO_MAX];
    unsigned count;
    int writing, loaded, failed;
} ledger_disk;

static void disk_hash(uint8_t out[32], const void *bytes, size_t length) {
    const char domain[] = "CSTL-DISK-LEDGER1";
    crypto_blake2b_ctx context;
    crypto_blake2b_init(&context, 32);
    crypto_blake2b_update(&context, (const uint8_t *)domain, sizeof domain - 1);
    crypto_blake2b_update(&context, bytes, length);
    crypto_blake2b_final(&context, out);
}
static uint32_t disk_start(uint32_t height) {
    if (!height) return 1;
    uint32_t lo = height >= TAIL_N ? height - TAIL_N + 1 : 1;
    return sci_epoch(lo) + 1;
}
static uint32_t disk_context_count(uint32_t height) { return height ? height - disk_start(height) + 1 : 0; }
static int disk_valid_meta(const uint8_t *record) {
    uint8_t checksum[32], network[8]; entry_t genesis, tip;
    disk_hash(checksum, record, DISK_META_BYTES - 32); tx_chain_id(network);
    uint32_t index = recovery_key_read(record + 4);
    if (memcmp(record, "DLG1", 4) || memcmp(checksum, record + 176, 32) ||
        memcmp(record + 8, network, 8) || chain_header(0, &genesis) || memcmp(record + 16, genesis.id, 32) ||
        index >= (uint32_t)chain_count() || chain_header((int)index, &tip) || memcmp(record + 48, tip.id, 32) ||
        recovery_read64(record + 80) != tip.height || recovery_read64(record + 160) > UINT32_MAX ||
        recovery_read64(record + 168) > UINT32_MAX) return -1;
    if (!index && (recovery_read64(record + 88) || recovery_read64(record + 136) ||
        recovery_read64(record + 144) || recovery_read64(record + 152) ||
        recovery_read64(record + 160) || recovery_read64(record + 168))) return -1;
    return 0;
}
static void disk_load_scalars(ledger_t *L, const uint8_t *meta) {
    L->cache->tip = (int)recovery_key_read(meta + 4);
    L->escrow = recovery_read64(meta + 136); L->txs = recovery_read64(meta + 144);
    L->sci_paid = recovery_read64(meta + 152); L->blocks = (uint32_t)recovery_read64(meta + 160);
    L->sci_claims = (uint32_t)recovery_read64(meta + 168);
}
static state_totals disk_totals(const uint8_t *meta) {
    return (state_totals){recovery_read64(meta + 136), recovery_read64(meta + 144), recovery_read64(meta + 152),
        recovery_read64(meta + 160), recovery_read64(meta + 168)};
}
static int disk_write_totals(ledger_t *L) {
    uint8_t key[32], value[32], zero[32] = {0};
    state_totals totals = {L->escrow, L->txs, L->sci_paid, L->blocks, L->sci_claims};
    return state_record_key(key, STATE_TOTALS, zero) || state_totals_value(value, &totals) ||
        state_db_set(L->disk->db, key, value) ? -1 : 0;
}
static int disk_pack_meta(ledger_t *L, uint8_t out[DISK_META_BYTES]) {
    entry_t genesis, tip; size_t accounts, nodes;
    if (chain_header(0, &genesis) || chain_header(L->cache->tip, &tip) ||
        state_db_account_count(L->disk->db, &accounts) || state_db_nodes(L->disk->db, &nodes) ||
        !nodes || !(nodes & 1) || accounts > UINT64_MAX - 513 ||
        (uint64_t)(nodes / 2 + 1) != (uint64_t)accounts + disk_context_count(tip.height) + 1) return -1;
    memcpy(out, "DLG1", 4); recovery_key(out + 4, (uint32_t)L->cache->tip);
    tx_chain_id(out + 8); memcpy(out + 16, genesis.id, 32); memcpy(out + 48, tip.id, 32);
    recovery_put64(out + 80, tip.height); recovery_put64(out + 88, accounts);
    recovery_put64(out + 96, nodes / 2 + 1);
    if (state_db_root(L->disk->db, out + 104)) return -1;
    recovery_put64(out + 136, L->escrow); recovery_put64(out + 144, L->txs);
    recovery_put64(out + 152, L->sci_paid); recovery_put64(out + 160, L->blocks);
    recovery_put64(out + 168, L->sci_claims); disk_hash(out + 176, out, 176);
    return 0;
}
static int disk_check_state(ledger_disk *d, const uint8_t *meta) {
    uint8_t root[32], key[32], value[32], expected[32], zero[32] = {0};
    size_t accounts, nodes, blobs;
    uint64_t height = recovery_read64(meta + 80);
    if (disk_valid_meta(meta) || state_db_root(d->db, root) || memcmp(root, meta + 104, 32) ||
        state_db_account_count(d->db, &accounts) || (uint64_t)accounts != recovery_read64(meta + 88) ||
        state_db_nodes(d->db, &nodes) || !nodes || !(nodes & 1) ||
        (uint64_t)(nodes / 2 + 1) != recovery_read64(meta + 96) ||
        recovery_read64(meta + 96) != (uint64_t)accounts + disk_context_count((uint32_t)height) + 1 ||
        state_db_blob_count(d->db, &blobs) || (uint64_t)blobs != height + disk_context_count((uint32_t)height) + 1) return -1;
    state_totals totals = disk_totals(meta);
    return state_record_key(key, STATE_TOTALS, zero) || state_totals_value(expected, &totals) ||
        state_db_get(d->db, key, value, NULL) != 1 || memcmp(value, expected, 32) ? -1 : 0;
}
static int disk_base(ledger_disk *d) {
    uint8_t meta[DISK_META_BYTES]; size_t length = sizeof meta;
    return state_db_blob_get(d->db, "C", 1, meta, &length) != 1 || length != sizeof meta ||
        memcmp(meta, d->meta, sizeof meta) || disk_check_state(d, meta) ? -1 : 0;
}
static void disk_context_key(uint8_t key[5], uint8_t tree[32], uint32_t height) {
    uint8_t logical[32] = {0};
    key[0] = 'T'; recovery_key(key + 1, height);
    /* Context logical heights use big-endian u64, unlike value scalars. */
    recovery_key(logical + 28, height);
    (void)state_record_key(tree, STATE_CONTEXT, logical);
}
static int disk_read_context(ledger_disk *d, uint32_t height, uint8_t *out, size_t *length) {
    uint8_t key[5], tree[32], value[32], expected[32], id[32], commitment[32];
    disk_context_key(key, tree, height);
    if (state_db_blob_get(d->db, key, sizeof key, out, length) != 1 || *length < 32 + SHARE_SIZE + 4 ||
        *length > 32 + SHARE_MSG_MAX) return -1;
    share_t share; tx_t txs[SHARE_MAX_TX]; sci_t science[SHARE_MAX_SCI]; int ntx, nsci;
    if (chain_parse_msg(out + 32, *length - 32, &share, txs, &ntx, science, &nsci) || share.height != height ||
        share_root(commitment, txs, ntx, science, nsci) || memcmp(commitment, share.tx_root, 32)) return -1;
    share_id(id, &share);
    return memcmp(id, out, 32) || state_context_value(expected, height, id, out + 32, *length - 32) ||
        state_db_get(d->db, tree, value, NULL) != 1 || memcmp(expected, value, 32) ? -1 : 0;
}
static int disk_add_context(ledger_disk *d, int index) {
    entry_t entry; uint8_t blob[32 + SHARE_MSG_MAX], key[5], tree[32], value[32], old[32];
    if (chain_header(index, &entry)) return -1;
    size_t length = chain_msg(index, blob + 32, SHARE_MSG_MAX);
    if (!length) return -1;
    memcpy(blob, entry.id, 32); disk_context_key(key, tree, entry.height);
    if (state_db_get(d->db, tree, old, NULL) != 0 ||
        state_context_value(value, entry.height, entry.id, blob + 32, length) ||
        state_db_blob_put(d->db, key, sizeof key, blob, 32 + length, 1) || state_db_set(d->db, tree, value)) return -1;
    return 0;
}
static int disk_change_context(ledger_disk *d, int from, int to) {
    entry_t a, b;
    if (chain_header(from, &a) || chain_header(to, &b) ||
        !((b.height == a.height + 1 && b.parent == from) || (a.height == b.height + 1 && a.parent == to))) return -1;
    uint32_t old_start = disk_start(a.height), new_start = disk_start(b.height);
    for (uint64_t h = old_start; h <= a.height; h++) if (h < new_start || h > b.height) {
        uint8_t blob[32 + SHARE_MSG_MAX], key[5], tree[32]; size_t length = sizeof blob;
        if (disk_read_context(d, (uint32_t)h, blob, &length)) return -1;
        disk_context_key(key, tree, (uint32_t)h);
        if (state_db_blob_delete(d->db, key, sizeof key) || state_db_delete(d->db, tree)) return -1;
    }
    /* Append adds one record. A boundary-crossing undo may restore up to one
     * epoch; traversal is bounded by continuation context, never total age. */
    int index = to; entry_t entry = b;
    uint32_t lowest = new_start < old_start ? new_start : b.height;
    while (entry.height && entry.height >= lowest) {
        if ((entry.height < old_start || entry.height > a.height) && disk_add_context(d, index)) return -1;
        if (entry.height == lowest) break;
        index = entry.parent;
        if (chain_header(index, &entry)) return -1;
    }
    return 0;
}
static int disk_check_context(ledger_disk *d, int index) {
    entry_t entry; if (chain_header(index, &entry)) return -1;
    uint32_t start = disk_start(entry.height);
    while (entry.height >= start) {
        uint8_t blob[32 + SHARE_MSG_MAX], raw[SHARE_MSG_MAX]; size_t length = sizeof blob;
        size_t rawlen = chain_msg(index, raw, sizeof raw);
        if (chain_interrupted() || !rawlen || disk_read_context(d, entry.height, blob, &length) ||
            length != 32 + rawlen || memcmp(blob, entry.id, 32) || memcmp(blob + 32, raw, rawlen)) return -1;
        index = entry.parent;
        if (chain_header(index, &entry)) return -1;
    }
    return 0;
}
static int disk_load(ledger_t *L) {
    ledger_disk *d = L->disk; uint8_t meta[DISK_META_BYTES]; size_t length = sizeof meta;
    d->loaded = d->writing = 0;
    if (state_db_begin(d->db, 0)) goto failed;
    int found = state_db_blob_get(d->db, "C", 1, meta, &length);
    if (!found) {
        size_t accounts, nodes, blobs;
        if (state_db_account_count(d->db, &accounts) || state_db_nodes(d->db, &nodes) ||
            state_db_blob_count(d->db, &blobs) || accounts || nodes || blobs) goto failed;
        state_db_abort(d->db);
        if (state_db_begin(d->db, 1)) goto failed;
        length = sizeof meta;
        if (state_db_blob_get(d->db, "C", 1, meta, &length) != 0 || state_db_account_count(d->db, &accounts) ||
            state_db_nodes(d->db, &nodes) || state_db_blob_count(d->db, &blobs) || accounts || nodes || blobs) goto failed;
        L->cache->tip = 0; L->escrow = L->txs = L->sci_paid = 0; L->blocks = L->sci_claims = 0;
        if (disk_write_totals(L) || disk_pack_meta(L, meta) ||
            state_db_blob_put(d->db, "C", 1, meta, sizeof meta, 1) || disk_check_state(d, meta) || state_db_commit(d->db)) goto failed;
    } else {
        if (found != 1 || length != sizeof meta || disk_check_state(d, meta) ||
            disk_check_context(d, (int)recovery_key_read(meta + 4)) || state_db_commit(d->db)) goto failed;
    }
    disk_load_scalars(L, meta);
    if (restore_tail(L->cache)) goto failed;
    memcpy(d->meta, meta, sizeof meta); d->loaded = 1; d->failed = 0;
    return 0;
failed:
    state_db_abort(d->db); d->loaded = 0; d->failed = 1; return -1;
}
static int disk_read_account(void *context, const uint8_t address[32], acct_t *out) {
    ledger_disk *d = context;
    if (!d->writing && (!d->loaded || d->failed || state_db_begin(d->db, 0))) return -1;
    if (!d->writing && disk_base(d)) goto failed;
    state_account value;
    int found = state_db_account_get(d->db, address, &value, NULL);
    if (found < 0 || (found && value.shares > UINT32_MAX)) goto failed;
    if (!d->writing && state_db_commit(d->db)) goto failed;
    if (found) { memcpy(out->addr, address, 32); out->amt = value.balance; out->nonce = value.nonce; out->shares = (uint32_t)value.shares; }
    return found;
failed:
    if (!d->writing) state_db_abort(d->db);
    d->failed = 1; d->loaded = 0; return -1;
}
static int disk_write_account(void *context, const acct_t *value) {
    ledger_disk *d = context;
    if (!d->writing || d->failed) return -1;
    unsigned at = 0;
    while (at < d->count && memcmp(d->changed[at].address, value->addr, 32)) at++;
    if (at == d->count) {
        if (at == DISK_TOUCH_MAX) goto failed;
        disk_change *change = &d->changed[at]; memset(change, 0, sizeof *change);
        int found = state_db_account_get(d->db, value->addr, &change->before, NULL);
        if (found < 0 || (found && change->before.shares > UINT32_MAX)) goto failed;
        memcpy(change->address, value->addr, 32); change->existed = (uint8_t)found; d->count++;
    }
    state_account next = {value->amt, value->nonce, value->shares};
    if (state_db_account_set(d->db, value->addr, &next)) goto failed;
    return 0;
failed:
    d->failed = 1; return -1;
}
int ledger_disk_open(ledger_t *L, const char *directory, size_t map_bytes) {
    if (!L || L->disk || L->accounts || L->a || L->idx || L->cache || L->record || L->n || L->cap ||
        L->escrow || L->txs || L->sci_paid || L->blocks || L->sci_claims) return -1;
    ledger_disk *d = calloc(1, sizeof *d);
    if (!d) return -1;
    d->db = state_db_open(directory, map_bytes);
    if (!d->db) { free(d); return -1; }
    ledger_cache *cache = calloc(1, sizeof *cache);
    if (!cache) { state_db_close(d->db); free(d); return -1; }
    d->io = (ledger_account_io){d, disk_read_account, disk_write_account};
    L->disk = d; L->accounts = &d->io; L->cache = cache;
    if (disk_load(L)) { state_db_close(d->db); free(cache); free(d); memset(L, 0, sizeof *L); return -1; }
    return 0;
}
static size_t disk_encode_undo(ledger_disk *d, const uint8_t next[DISK_META_BYTES]) {
    uint8_t *out = d->journal; memcpy(out, "DUN1", 4);
    memcpy(out + 4, d->meta, DISK_META_BYTES); memcpy(out + 4 + DISK_META_BYTES, next, DISK_META_BYTES);
    recovery_key(out + 4 + 2 * DISK_META_BYTES, d->count);
    for (unsigned i = 0; i < d->count; i++) {
        uint8_t *p = out + DISK_UNDO_HEAD + i * 57; disk_change *c = &d->changed[i];
        memcpy(p, c->address, 32); p[32] = c->existed;
        recovery_put64(p + 33, c->before.balance); recovery_put64(p + 41, c->before.nonce); recovery_put64(p + 49, c->before.shares);
    }
    size_t length = DISK_UNDO_HEAD + d->count * 57;
    disk_hash(out + length, out, length); return length + 32;
}
static void disk_undo_key(uint8_t key[33], const uint8_t *meta) { key[0] = 'U'; memcpy(key + 1, meta + 48, 32); }
static int disk_read_undo(ledger_disk *d, const uint8_t expected[DISK_META_BYTES]) {
    uint8_t key[33], checksum[32]; disk_undo_key(key, expected); size_t length = sizeof d->journal;
    if (state_db_blob_get(d->db, key, sizeof key, d->journal, &length) != 1 || length < DISK_UNDO_HEAD + 32 ||
        memcmp(d->journal, "DUN1", 4)) return -1;
    unsigned count = recovery_key_read(d->journal + 4 + 2 * DISK_META_BYTES);
    if (count > DISK_TOUCH_MAX || length != DISK_UNDO_HEAD + count * 57 + 32) return -1;
    disk_hash(checksum, d->journal, length - 32);
    const uint8_t *previous = d->journal + 4, *current = previous + DISK_META_BYTES;
    entry_t after;
    if (memcmp(checksum, d->journal + length - 32, 32) || memcmp(expected, current, DISK_META_BYTES) ||
        disk_valid_meta(previous) || disk_valid_meta(current) ||
        chain_header((int)recovery_key_read(current + 4), &after) || after.parent != (int)recovery_key_read(previous + 4) ||
        recovery_read64(previous + 80) + 1 != recovery_read64(current + 80)) return -1;
    for (unsigned i = 0; i < count; i++) {
        const uint8_t *p = d->journal + DISK_UNDO_HEAD + i * 57; disk_change *c = &d->changed[i];
        c->existed = p[32]; memcpy(c->address, p, 32);
        c->before = (state_account){recovery_read64(p + 33), recovery_read64(p + 41), recovery_read64(p + 49)};
        if (c->existed > 1 || c->before.shares > UINT32_MAX ||
            (!c->existed && (c->before.balance || c->before.nonce || c->before.shares))) return -1;
        for (unsigned j = 0; j < i; j++) if (!memcmp(d->changed[j].address, c->address, 32)) return -1;
    }
    d->count = count; return 0;
}
static int disk_recover_failure(ledger_t *L) {
    ledger_disk *d = L->disk; state_db_abort(d->db); d->writing = 0; L->record = NULL;
    (void)disk_load(L); return -1;
}
static int disk_append(ledger_t *L, int index) {
    ledger_disk *d = L->disk; uint8_t next[DISK_META_BYTES], key[33]; entry_t entry;
    if (chain_header(index, &entry) || entry.parent != L->cache->tip || state_db_begin(d->db, 1) || disk_base(d)) return disk_recover_failure(L);
    d->writing = 1; d->count = 0; d->failed = 0;
    ledger_undo marker = {0}; L->record = &marker;
    int result = apply_one(L, index); L->record = NULL;
    if (result || d->failed || marker.failed || disk_change_context(d, L->cache->tip, index) || disk_write_totals(L)) return disk_recover_failure(L);
    L->cache->tip = index;
    if (disk_pack_meta(L, next)) return disk_recover_failure(L);
    size_t length = disk_encode_undo(d, next); disk_undo_key(key, next);
    if (state_db_blob_put(d->db, key, sizeof key, d->journal, length, 1) ||
        state_db_blob_put(d->db, "C", 1, next, sizeof next, 0) || disk_check_state(d, next) || state_db_commit(d->db)) return disk_recover_failure(L);
    memcpy(d->meta, next, sizeof next); d->writing = 0; return 0;
}
static int disk_rewind(ledger_t *L) {
    ledger_disk *d = L->disk; uint8_t previous[DISK_META_BYTES], actual[DISK_META_BYTES], key[33];
    int from = L->cache->tip;
    if (state_db_begin(d->db, 1) || disk_base(d) || disk_read_undo(d, d->meta)) return disk_recover_failure(L);
    memcpy(previous, d->journal + 4, sizeof previous); disk_undo_key(key, d->meta);
    for (unsigned i = 0; i < d->count; i++) {
        disk_change *c = &d->changed[i];
        int r = c->existed ? state_db_account_set(d->db, c->address, &c->before) : state_db_account_remove_for_undo(d->db, c->address);
        if (r) return disk_recover_failure(L);
    }
    disk_load_scalars(L, previous);
    if (disk_change_context(d, from, L->cache->tip) || disk_write_totals(L) || disk_pack_meta(L, actual) ||
        memcmp(actual, previous, sizeof previous) || state_db_blob_delete(d->db, key, sizeof key) ||
        state_db_blob_put(d->db, "C", 1, previous, sizeof previous, 0) || disk_check_state(d, previous) || state_db_commit(d->db)) return disk_recover_failure(L);
    memcpy(d->meta, previous, sizeof previous); return 0;
}
static int disk_sync(ledger_t *L) {
    ledger_disk *d = L->disk;
    if ((!d->loaded || d->failed) && disk_load(L)) return -1;
    if (state_db_begin(d->db, 0) || disk_base(d) || state_db_commit(d->db)) return disk_recover_failure(L);
    int best = chain_tip(), old = L->cache->tip, fork = best; entry_t left, right;
    while (old != fork) {
        if (chain_interrupted() || chain_header(old, &left) || chain_header(fork, &right)) return disk_recover_failure(L);
        if (left.height >= right.height) old = left.parent;
        else fork = right.parent;
    }
    if (L->cache->tip != fork) {
        /* Preflight all undo records before the first mutation. Depth affects
         * work/IO, not RAM or fork validity. No fixed consensus reorg cutoff. */
        uint8_t expected[DISK_META_BYTES]; memcpy(expected, d->meta, sizeof expected);
        if (state_db_begin(d->db, 0) || disk_base(d)) return disk_recover_failure(L);
        for (int index = L->cache->tip; index != fork;) {
            if (chain_interrupted() || disk_read_undo(d, expected)) return disk_recover_failure(L);
            memcpy(expected, d->journal + 4, sizeof expected); index = (int)recovery_key_read(expected + 4);
        }
        if (state_db_commit(d->db)) return disk_recover_failure(L);
        while (L->cache->tip != fork) if (chain_interrupted() || disk_rewind(L)) return disk_recover_failure(L);
        if (restore_tail(L->cache)) return disk_recover_failure(L);
    }
    if (chain_header(best, &right) || chain_header(L->cache->tip, &left)) return disk_recover_failure(L);
    for (uint64_t h = (uint64_t)left.height + 1; h <= right.height; h++) {
        if (chain_interrupted()) return disk_recover_failure(L);
        int index = chain_at_height((uint32_t)h);
        if (index < 0 || disk_append(L, index)) return -1;
    }
    return L->cache->tip == best ? 0 : -1;
}
int ledger_disk_root(ledger_t *L, uint8_t map_root[32], uint8_t checkpoint[32], uint64_t *accounts) {
    if (!L || !L->disk || !L->disk->loaded || L->disk->failed || !map_root || !checkpoint || !accounts) return -1;
    ledger_disk *d = L->disk;
    if (state_db_begin(d->db, 0) || disk_base(d)) {
        state_db_abort(d->db);
        d->failed = 1;
        return -1;
    }
    state_checkpoint c = {.height = recovery_read64(d->meta + 80),
                          .accounts = recovery_read64(d->meta + 88),
                          .records = recovery_read64(d->meta + 96)};
    memcpy(c.network, d->meta + 8, 8);
    memcpy(c.genesis, d->meta + 16, 32);
    memcpy(c.tip, d->meta + 48, 32);
    memcpy(c.map_root, d->meta + 104, 32);
    if (state_checkpoint_value(checkpoint, &c) || state_db_commit(d->db)) {
        state_db_abort(d->db);
        d->failed = 1;
        return -1;
    }
    memcpy(map_root, c.map_root, 32);
    *accounts = c.accounts;
    return 0;
}
static int disk_snapshot_context(void *context, uint32_t height, uint8_t *out, size_t *length) {
    return disk_read_context(context, height, out, length);
}
int ledger_snapshot_export(ledger_t *L, const char *path, uint64_t budget) {
    if (!L || !L->disk || !L->disk->loaded || L->disk->failed || L->cache->tip != chain_tip())
        return -1;
    ledger_disk *d = L->disk;
    state_snapshot_info info = {0};
    entry_t tip;
    if (chain_header(L->cache->tip, &tip) || state_db_begin(d->db, 0) || disk_base(d))
        goto fail;
    info.checkpoint.height = tip.height;
    info.checkpoint.accounts = recovery_read64(d->meta + 88);
    info.checkpoint.records = recovery_read64(d->meta + 96);
    memcpy(info.checkpoint.network, d->meta + 8, 8);
    memcpy(info.checkpoint.genesis, d->meta + 16, 32);
    memcpy(info.checkpoint.tip, d->meta + 48, 32);
    memcpy(info.checkpoint.map_root, d->meta + 104, 32);
    info.totals = disk_totals(d->meta);
    info.work = tip.work;
    if (state_checkpoint_value(info.commitment, &info.checkpoint) ||
        state_snapshot_export(d->db, &info, path, disk_snapshot_context, d, budget) || state_db_commit(d->db))
        goto fail;
    return 0;
fail:
    state_db_abort(d->db);
    return -1;
}
int ledger_archive_before(ledger_t *L, uint32_t before, const char *a, const char *b, int qa, uint64_t budget,
                          const char *witness) {
    if (!L || !L->disk || !L->disk->loaded || L->disk->failed || L->cache->tip != chain_tip())
        return -1;
    entry_t tip;
    uint8_t root[32], checkpoint[32];
    uint64_t accounts;
    state_snapshot_info info;
    if (chain_header(L->cache->tip, &tip) || !before || before > disk_start(tip.height) ||
        ledger_disk_root(L, root, checkpoint, &accounts) ||
        state_snapshot_check(witness, &info, budget, accounts ? accounts : 1) ||
        info.checkpoint.height != tip.height || info.work != tip.work ||
        memcmp(info.checkpoint.tip, tip.id, 32) || memcmp(info.checkpoint.map_root, root, 32) ||
        memcmp(info.commitment, checkpoint, 32))
        return -1;
    // Two environments: each publishes its own references only after both
    // durable archive copies exist. A failure can leave a SAFE partly pruned
    // store, never missing history or a changed consensus checkpoint.
    if (state_db_archive_undo(L->disk->db, before, a, b, qa, budget)) {
        log_msg("archive: undo publication failed; current state preserved");
        return -1;
    }
    if (chain_archive_before(before, a, b, qa, budget)) {
        log_msg("archive: payload publication failed; any completed undo pruning remains archive-backed");
        return -1;
    }
    uint8_t after[32], commitment[32];
    uint64_t count;
    return ledger_disk_root(L, after, commitment, &count) || count != accounts || memcmp(after, root, 32) ||
                   memcmp(commitment, checkpoint, 32)
               ? -1
               : 0;
}
