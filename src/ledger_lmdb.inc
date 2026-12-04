/* Durable accounting is included after the shared ledger arithmetic. Accounts
 * retain their existing in-memory representation; ancestry/payload history and
 * all older undo records live on disk. No native struct/pointer is serialized. */
#define REC_ACCOUNT_BYTES 92
#define REC_LEDGER_BYTES 140
#define REC_UNDO_HEAD 84
#define REC_UNDO_MAX (PPLNS_N + SCI_WINDOW * SHARE_MAX_SCI + SHARE_MAX_TX * 3 + 2)

static int ledger_record_valid(const uint8_t *record, size_t length) {
    uint8_t checksum[32];
    if (length < 32) return 0;
    recovery_checksum(checksum, record, length - 32);
    return !memcmp(checksum, record + length - 32, 32);
}

static void root_xor(uint8_t root[32], const uint8_t checksum[32]) {
    for (int i = 0; i < 32; i++) root[i] ^= checksum[i];
}

static void encode_account(uint8_t out[REC_ACCOUNT_BYTES], int index, const acct_t *account) {
    memcpy(out, "ACC1", 4); recovery_key(out + 4, (uint32_t)index);
    memcpy(out + 8, account->addr, 32);
    recovery_put64(out + 40, account->amt); recovery_put64(out + 48, account->nonce);
    recovery_key(out + 56, account->shares);
    recovery_checksum(out + 60, out, 60);
}

static int decode_account(acct_t *account, int index, const uint8_t *record, size_t length) {
    if (length != REC_ACCOUNT_BYTES || memcmp(record, "ACC1", 4) || recovery_key_read(record + 4) != (uint32_t)index || !ledger_record_valid(record, length)) return -1;
    memset(account, 0, sizeof *account);
    memcpy(account->addr, record + 8, 32);
    account->amt = recovery_read64(record + 40); account->nonce = recovery_read64(record + 48);
    account->shares = recovery_key_read(record + 56);
    return 0;
}

static int encode_ledger(uint8_t out[REC_LEDGER_BYTES], const ledger_t *L, const uint8_t root[32]) {
    entry_t entry;
    if (chain_header(L->cache->tip, &entry)) return -1;
    memcpy(out, "LED1", 4); recovery_key(out + 4, (uint32_t)L->cache->tip);
    memcpy(out + 8, entry.id, 32); recovery_key(out + 40, (uint32_t)L->n);
    recovery_put64(out + 44, L->escrow); recovery_put64(out + 52, L->txs); recovery_put64(out + 60, L->sci_paid);
    recovery_key(out + 68, L->blocks); recovery_key(out + 72, L->sci_claims);
    memcpy(out + 76, root, 32); recovery_checksum(out + 108, out, 108);
    return 0;
}

static int ledger_base_matches(const ledger_t *L) {
    uint8_t current[REC_LEDGER_BYTES], expected[REC_LEDGER_BYTES];
    size_t length = sizeof current;
    return recovery_get(REC_META, "ledger", 6, current, &length) == 1 && length == sizeof current &&
           !encode_ledger(expected, L, L->cache->root) && !memcmp(current, expected, sizeof current);
}

static int read_account(int index, acct_t *account, uint8_t checksum[32]) {
    uint8_t key[4], record[REC_ACCOUNT_BYTES]; size_t length = sizeof record;
    recovery_key(key, (uint32_t)index);
    if (recovery_get(REC_ACCOUNTS, key, sizeof key, record, &length) != 1 || decode_account(account, index, record, length)) return -1;
    memcpy(checksum, record + 60, 32);
    return 0;
}

static int put_account(int index, const acct_t *account, int unique, uint8_t checksum[32]) {
    uint8_t key[4], record[REC_ACCOUNT_BYTES];
    recovery_key(key, (uint32_t)index); encode_account(record, index, account);
    memcpy(checksum, record + 60, 32);
    return recovery_put(REC_ACCOUNTS, key, sizeof key, record, sizeof record, unique);
}

static int encode_undo(const ledger_undo *undo, uint8_t **out, size_t *length) {
    if (undo->n < 0 || undo->n > REC_UNDO_MAX) return -1;
    *length = REC_UNDO_HEAD + (size_t)undo->n * REC_ACCOUNT_BYTES + 32;
    uint8_t *record = malloc(*length);
    if (!record) return -1;
    memcpy(record, "UND1", 4);
    recovery_key(record + 4, (uint32_t)undo->tip); recovery_key(record + 8, (uint32_t)undo->parent);
    recovery_key(record + 12, (uint32_t)undo->accounts); recovery_key(record + 16, (uint32_t)undo->n);
    recovery_put64(record + 20, undo->escrow); recovery_put64(record + 28, undo->txs); recovery_put64(record + 36, undo->sci_paid);
    recovery_key(record + 44, undo->blocks); recovery_key(record + 48, undo->sci_claims);
    memcpy(record + 52, undo->root, 32);
    for (int i = 0; i < undo->n; i++) encode_account(record + REC_UNDO_HEAD + (size_t)i * REC_ACCOUNT_BYTES, undo->a[i].index, &undo->a[i].before);
    recovery_checksum(record + *length - 32, record, *length - 32);
    *out = record;
    return 0;
}

static ledger_undo *read_undo(int index) {
    uint8_t key[4]; recovery_key(key, (uint32_t)index);
    size_t length = 0;
    if (recovery_get(REC_UNDO, key, sizeof key, NULL, &length) != -2 || length < REC_UNDO_HEAD + 32 ||
        length > REC_UNDO_HEAD + (size_t)REC_UNDO_MAX * REC_ACCOUNT_BYTES + 32) return NULL;
    uint8_t *record = malloc(length);
    if (!record) return NULL;
    size_t capacity = length;
    if (recovery_get(REC_UNDO, key, sizeof key, record, &capacity) != 1 || capacity != length ||
        memcmp(record, "UND1", 4) || !ledger_record_valid(record, length)) goto failed;
    uint32_t n = recovery_key_read(record + 16), accounts = recovery_key_read(record + 12);
    uint32_t parent = recovery_key_read(record + 8);
    entry_t entry;
    if (recovery_key_read(record + 4) != (uint32_t)index || parent >= (uint32_t)index || accounts > INT_MAX ||
        n > REC_UNDO_MAX || length != REC_UNDO_HEAD + (size_t)n * REC_ACCOUNT_BYTES + 32 ||
        chain_header(index, &entry) || entry.parent != (int)parent) goto failed;
    ledger_undo *undo = calloc(1, sizeof *undo);
    if (!undo) goto failed;
    undo->tip = index; undo->parent = (int)parent; undo->accounts = (int)accounts;
    undo->n = undo->cap = (int)n;
    undo->escrow = recovery_read64(record + 20); undo->txs = recovery_read64(record + 28); undo->sci_paid = recovery_read64(record + 36);
    undo->blocks = recovery_key_read(record + 44); undo->sci_claims = recovery_key_read(record + 48);
    memcpy(undo->root, record + 52, 32);
    undo->a = n ? malloc((size_t)n * sizeof *undo->a) : NULL;
    if (n && !undo->a) { undo_free(undo); goto failed; }
    for (uint32_t i = 0; i < n; i++) {
        const uint8_t *account = record + REC_UNDO_HEAD + (size_t)i * REC_ACCOUNT_BYTES;
        uint32_t at = recovery_key_read(account + 4);
        if (at >= accounts || decode_account(&undo->a[i].before, (int)at, account, REC_ACCOUNT_BYTES)) { undo_free(undo); goto failed; }
        undo->a[i].index = (int)at;
        for (uint32_t j = 0; j < i; j++) if (undo->a[j].index == (int)at) { undo_free(undo); goto failed; }
    }
    free(record);
    return undo;
failed:
    free(record);
    return NULL;
}

typedef struct { ledger_t *ledger; int expected, loaded; uint8_t root[32]; } account_load;
static int load_account(const void *key, size_t keylen, const void *record, size_t length, void *context) {
    account_load *load = context;
    if (chain_interrupted() || keylen != 4 || load->loaded >= load->expected || recovery_key_read(key) != (uint32_t)load->loaded ||
        decode_account(&load->ledger->a[load->loaded], load->loaded, record, length)) return -1;
    root_xor(load->root, (const uint8_t *)record + 60);
    load->loaded++;
    return 0;
}

static int restore_ledger(ledger_t *L) {
    uint8_t record[REC_LEDGER_BYTES]; size_t length = sizeof record;
    int found = recovery_get(REC_META, "ledger", 6, record, &length);
    if (found == 0) {
        size_t accounts, undo;
        if (recovery_count(REC_ACCOUNTS, &accounts) || recovery_count(REC_UNDO, &undo) || accounts || undo || L->n) return -1;
        ledger_t next = {0};
        next.cache = calloc(1, sizeof *next.cache);
        if (!next.cache) return -1;
        next.cache->tip = 0;
        if (restore_tail(next.cache) || encode_ledger(record, &next, next.cache->root) || recovery_begin() ||
            recovery_put(REC_META, "ledger", 6, record, sizeof record, 1) || recovery_commit()) {
            recovery_abort(); ledger_free(&next); return -1;
        }
        ledger_free(L); *L = next;
        return 0;
    }
    if (found != 1 || length != sizeof record || memcmp(record, "LED1", 4) || !ledger_record_valid(record, length) ||
        recovery_key_read(record + 4) >= (uint32_t)chain_count() || recovery_key_read(record + 40) > INT_MAX) return -1;
    entry_t entry;
    int at = (int)recovery_key_read(record + 4), count = (int)recovery_key_read(record + 40);
    if (chain_header(at, &entry) || memcmp(entry.id, record + 8, 32)) return -1;
    ledger_t next = {0};
    next.cache = calloc(1, sizeof *next.cache);
    if (!next.cache) return -1;
    next.cache->tip = at; memcpy(next.cache->root, record + 76, 32);
    next.n = next.cap = count;
    if ((size_t)count > SIZE_MAX / sizeof *next.a) goto failed;
    next.a = count ? calloc((size_t)count, sizeof *next.a) : NULL;
    if (count && !next.a) goto failed;
    account_load load = {.ledger = &next, .expected = count};
    if (recovery_each(REC_ACCOUNTS, load_account, &load) || load.loaded != count || memcmp(load.root, next.cache->root, 32)) goto failed;
    next.escrow = recovery_read64(record + 44); next.txs = recovery_read64(record + 52); next.sci_paid = recovery_read64(record + 60);
    next.blocks = recovery_key_read(record + 68); next.sci_claims = recovery_key_read(record + 72);
    if (!at && (count || next.escrow || next.txs || next.sci_paid || next.blocks || next.sci_claims)) goto failed;
    if (count) {
        uint32_t capacity = 64;
        while ((uint64_t)count * 10 > (uint64_t)capacity * 7) {
            if (capacity > UINT32_MAX / 2) goto failed;
            capacity *= 2;
        }
        next.idx = malloc((size_t)capacity * sizeof *next.idx);
        if (!next.idx || index_key(&next)) goto failed;
        next.icap = capacity; restore_index(&next);
    }
    if (restore_tail(next.cache)) goto failed;
    ledger_free(L); *L = next;
    log_msg("ledger: restored committed accounts=%d at validated entry %d", count, at);
    return 0;
failed:
    ledger_free(&next);
    return -1;
}

static int commit_ledger_append(ledger_t *L, ledger_undo *undo) {
    uint8_t root[32]; memcpy(root, undo->root, 32);
    uint8_t *record = NULL; size_t length = 0;
    if (encode_undo(undo, &record, &length) || recovery_begin()) { free(record); return -1; }
    /* Check the previous transaction using an independent scalar view. */
    ledger_cache previous_cache = {.tip = undo->parent}; memcpy(previous_cache.root, undo->root, 32);
    ledger_t previous = {.cache = &previous_cache, .n = undo->accounts, .escrow = undo->escrow,
        .txs = undo->txs, .sci_paid = undo->sci_paid, .blocks = undo->blocks, .sci_claims = undo->sci_claims};
    if (!ledger_base_matches(&previous)) goto failed;
    for (int i = 0; i < undo->n; i++) {
        acct_t current; uint8_t old[32], next[32];
        int index = undo->a[i].index;
        if (read_account(index, &current, old) || memcmp(current.addr, undo->a[i].before.addr, 32) ||
            current.amt != undo->a[i].before.amt || current.nonce != undo->a[i].before.nonce || current.shares != undo->a[i].before.shares ||
            put_account(index, &L->a[index], 0, next)) goto failed;
        root_xor(root, old); root_xor(root, next);
    }
    for (int i = undo->accounts; i < L->n; i++) {
        uint8_t next[32];
        if (put_account(i, &L->a[i], 1, next)) goto failed;
        root_xor(root, next);
    }
    uint8_t key[4], meta[REC_LEDGER_BYTES]; recovery_key(key, (uint32_t)undo->tip);
    if (encode_ledger(meta, L, root) || recovery_put(REC_UNDO, key, sizeof key, record, length, 1) ||
        recovery_put(REC_META, "ledger", 6, meta, sizeof meta, 0) || recovery_commit()) goto failed;
    memcpy(L->cache->root, root, 32);
    free(record);
    return 0;
failed:
    recovery_abort(); free(record);
    return -1;
}

static int commit_ledger_undo(ledger_t *L, const ledger_undo *undo) {
    if (undo->tip != L->cache->tip || undo->accounts > L->n || recovery_begin()) return -1;
    if (!ledger_base_matches(L)) goto failed;
    uint8_t root[32]; memcpy(root, L->cache->root, 32);
    int count = L->n;
    for (int i = 0; i < undo->n; i++) {
        int index = undo->a[i].index;
        acct_t current; uint8_t old[32], next[32];
        if (read_account(index, &current, old) || put_account(index, &undo->a[i].before, 0, next)) goto failed;
        root_xor(root, old); root_xor(root, next);
    }
    for (int i = undo->accounts; i < count; i++) {
        acct_t current; uint8_t old[32], key[4]; recovery_key(key, (uint32_t)i);
        if (read_account(i, &current, old) || recovery_delete(REC_ACCOUNTS, key, sizeof key)) goto failed;
        root_xor(root, old);
    }
    if (memcmp(root, undo->root, 32)) goto failed;
    undo_apply(L, undo);
    uint8_t key[4], meta[REC_LEDGER_BYTES]; recovery_key(key, (uint32_t)undo->tip);
    if (encode_ledger(meta, L, root) || recovery_put(REC_META, "ledger", 6, meta, sizeof meta, 0) ||
        recovery_delete(REC_UNDO, key, sizeof key) || recovery_commit()) goto failed;
    memcpy(L->cache->root, root, 32);
    return 0;
failed:
    recovery_abort();
    return -1;
}

static int durable_ledger_sync(ledger_t *L) {
    if (!L->cache && restore_ledger(L)) return -1;
    ledger_cache *cache = L->cache;
    int best = chain_tip(), old = cache->tip, fork = best;
    if (old == best) return 0;
    entry_t left, right;
    while (old != fork) {
        if (chain_interrupted() || chain_header(old, &left) || chain_header(fork, &right)) return -1;
        if (left.height >= right.height) old = left.parent;
        else fork = right.parent;
    }
    int rewound = cache->tip != fork;
    for (int i = cache->tip; i != fork;) {
        if (chain_interrupted()) return -1;
        ledger_undo *undo = read_undo(i);
        if (!undo) return -1;
        i = undo->parent; undo_free(undo);
    }
    while (cache->tip != fork) {
        if (chain_interrupted() || chain_header(cache->tip, &left)) return -1;
        ledger_undo *undo = read_undo(cache->tip);
        if (!undo) return -1;
        if (commit_ledger_undo(L, undo)) { undo_free(undo); return -1; }
        unsigned slot = left.height % UNDO_KEEP;
        undo_free(cache->undo[slot]); cache->undo[slot] = NULL;
        undo_free(undo);
    }
    if (rewound) {
        restore_index(L);
        if (restore_tail(cache)) return -1;
    }
    if (chain_header(cache->tip, &left) || chain_header(best, &right)) return -1;
    for (uint64_t height = (uint64_t)left.height + 1; height <= right.height; height++) {
        if (chain_interrupted()) return -1;
        int index = chain_at_height((uint32_t)height);
        if (index < 0) return -1;
        ledger_undo *undo = calloc(1, sizeof *undo);
        if (!undo) return -1;
        *undo = (ledger_undo){.tip = index, .parent = cache->tip, .accounts = L->n,
            .escrow = L->escrow, .txs = L->txs, .sci_paid = L->sci_paid, .blocks = L->blocks, .sci_claims = L->sci_claims};
        memcpy(undo->root, cache->root, 32);
        L->record = undo;
        int result = apply_one(L, index);
        L->record = NULL;
        if (result) {
            undo_apply(L, undo); undo_free(undo); restore_index(L); (void)restore_tail(cache); return -1;
        }
        cache->tip = index;
        if (commit_ledger_append(L, undo)) { undo_free(undo); return -1; }
        unsigned slot = (unsigned)height % UNDO_KEEP;
        undo_free(cache->undo[slot]); cache->undo[slot] = undo;
    }
    return 0;
}
