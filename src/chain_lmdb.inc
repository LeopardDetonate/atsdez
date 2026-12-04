/* Storage implementation included by chain.c for recovery builds. Admission,
 * proof validation, wire encoding and orphan handling remain shared code. */
#define REC_CHAIN_STATE 92
#define REC_ENTRY_HEAD 23
#define REC_CHAIN_CACHE 512
typedef struct { int index, valid; chain_view_t view; } chain_slot;
static chain_slot chain_cache[REC_CHAIN_CACHE];
static uint64_t legacy_cursor, loading_cursor;
#if CONSTELLA_STATE_LEDGER
static uint8_t import_target[32];static int import_target_enabled;
void chain_import_target(const uint8_t id[32]){import_target_enabled=id!=NULL;if(id)memcpy(import_target,id,32);}
int chain_archive_before(uint32_t before,const char *a,const char *b,int qa,uint64_t budget){
    if(recovery_archive_before(before,a,b,qa,budget))return -1;
    memset(chain_cache,0,sizeof chain_cache);return 0;
}
#endif

int chain_error(void) { return recovery_failed() || recovery_archive_unavailable(); }

static int record_valid(const uint8_t *record, size_t length) {
    uint8_t sum[32];
    if (length < 32) return 0;
    recovery_checksum(sum, record, length - 32);
    return !memcmp(sum, record + length - 32, 32);
}

static size_t encode_entry(uint8_t out[REC_ENTRY_HEAD + SHARE_MSG_MAX + 32], int index,
                           const entry_t *entry, const uint8_t *raw, size_t length) {
    if (length > SHARE_MSG_MAX) return 0;
    memcpy(out, "ENT1", 4);
    recovery_key(out + 4, (uint32_t)index);
    recovery_key(out + 8, entry->parent < 0 ? UINT32_MAX : (uint32_t)entry->parent);
    recovery_put64(out + 12, entry->work);
    out[20] = entry->tlen;
    out[21] = (uint8_t)length; out[22] = (uint8_t)(length >> 8);
    memcpy(out + REC_ENTRY_HEAD, raw, length);
    recovery_checksum(out + REC_ENTRY_HEAD + length, out, REC_ENTRY_HEAD + length);
    return REC_ENTRY_HEAD + length + 32;
}

static int decode_entry(chain_view_t *view, int index, const uint8_t *record, size_t length) {
    if (length < REC_ENTRY_HEAD + SHARE_SIZE + 4 + 32 || memcmp(record, "ENT1", 4) ||
        recovery_key_read(record + 4) != (uint32_t)index || !record_valid(record, length)) return -1;
    size_t rawlen = (size_t)record[21] | (size_t)record[22] << 8;
    if (rawlen > SHARE_MSG_MAX || length != REC_ENTRY_HEAD + rawlen + 32) return -1;
    entry_t *entry = &view->entry;
    memset(entry, 0, sizeof *entry);
    int ntx, nsci;
    if (chain_parse_msg(record + REC_ENTRY_HEAD, rawlen, &entry->s, view->txs, &ntx, view->sci, &nsci)) return -1;
    uint32_t parent = recovery_key_read(record + 8);
    entry->parent = parent == UINT32_MAX ? -1 : (int)parent;
    entry->height = entry->s.height; entry->work = recovery_read64(record + 12);
    entry->tlen = record[20]; entry->ntx = (uint8_t)ntx; entry->nsci = (uint8_t)nsci;
    entry->txs = ntx ? view->txs : NULL; entry->sci = nsci ? view->sci : NULL;
    share_id(entry->id, &entry->s);
    if (entry->s.version != SHARE_VERSION || (SHARE_VERSION >= 4 && entry->s.rsv != NETWORK_MARKER)) return -1;
    if (!index) {
        share_t genesis = {.version = SHARE_VERSION, .time = GENESIS_TIME, .bits = GENESIS_BITS, .rsv = NETWORK_MARKER};
        uint8_t id[32]; share_id(id, &genesis);
        return entry->parent != -1 || entry->height || entry->work || entry->tlen || ntx || nsci || memcmp(id, entry->id, 32) ? -1 : 0;
    }
    uint8_t root[32];
    if (parent >= (uint32_t)index || !entry->height || entry->tlen < SHARE_K || entry->tlen > TUPLE_N ||
        share_root(root, entry->txs, ntx, entry->sci, nsci) || memcmp(root, entry->s.tx_root, 32)) return -1;
    return 0;
}

const entry_t *chain_entry(int index) {
    if (index < 0 || index >= nE || recovery_failed()) return NULL;
    chain_slot *slot = &chain_cache[(unsigned)index % REC_CHAIN_CACHE];
    if (slot->valid && slot->index == index) return &slot->view.entry;
    uint8_t key[4], record[REC_ENTRY_HEAD + SHARE_MSG_MAX + 32];
    recovery_key(key, (uint32_t)index);
    size_t length = sizeof record;
    if (recovery_get(REC_ENTRIES, key, sizeof key, record, &length) != 1 || decode_entry(&slot->view, index, record, length)) {
        slot->valid = 0;
        if(!recovery_archive_unavailable())recovery_fail("invalid or missing validated chain record");
        return NULL;
    }
    slot->index = index; slot->valid = 1;
    return &slot->view.entry;
}

static void map_checksum(uint8_t out[32], const char tag[4], const void *key, size_t keylen, const uint8_t value[36]) {
    uint8_t input[4 + 32 + 36];
    memcpy(input, tag, 4); memcpy(input + 4, key, keylen); memcpy(input + 4 + keylen, value, 36);
    recovery_checksum(out, input, 4 + keylen + 36);
}

static int map_put(int database, const char tag[4], const void *key, size_t keylen, int index, const uint8_t id[32], int unique) {
    uint8_t value[68];
    recovery_key(value, (uint32_t)index); memcpy(value + 4, id, 32);
    map_checksum(value + 36, tag, key, keylen, value);
    return recovery_put(database, key, keylen, value, sizeof value, unique);
}

static int map_get(int database, const char tag[4], const void *key, size_t keylen, int *index, uint8_t id[32]) {
    uint8_t value[68], sum[32]; size_t length = sizeof value;
    int result = recovery_get(database, key, keylen, value, &length);
    if (result == 0) return 0;
    if (result != 1 || length != sizeof value || recovery_key_read(value) >= INT_MAX) goto corrupt;
    map_checksum(sum, tag, key, keylen, value);
    if (memcmp(sum, value + 36, 32)) goto corrupt;
    *index = (int)recovery_key_read(value); memcpy(id, value + 4, 32);
    return 1;
corrupt:
    recovery_fail("invalid validated chain index");
    return -1;
}

int chain_find(const uint8_t id[32]) {
    int index; uint8_t saved[32];
    int result = map_get(REC_IDS, "IDX1", id, 32, &index, saved);
    if (result != 1) return -1;
    entry_t entry;
    if (memcmp(saved, id, 32) || chain_header(index, &entry) || memcmp(entry.id, id, 32)) {
        if(!recovery_archive_unavailable())recovery_fail("validated ID index does not match its record");
        return -1;
    }
    return index;
}

int chain_at_height(uint32_t height) {
    entry_t entry;
    if (chain_header(tip, &entry)) return -1;
    if (height > entry.height) return -1;
    uint8_t key[4], id[32]; int index;
    recovery_key(key, height);
    if (map_get(REC_CANONICAL, "CAN1", key, sizeof key, &index, id) != 1 ||
        chain_header(index, &entry) || entry.height != height || memcmp(entry.id, id, 32)) {
        if(!recovery_archive_unavailable())recovery_fail("canonical index does not match its record");
        return -1;
    }
    return index;
}

static void encode_chain_state(uint8_t out[REC_CHAIN_STATE], const uint8_t genesis[32], int count, int best, uint64_t cursor) {
    memcpy(out, "CHN1", 4); memcpy(out + 4, genesis, 32);
    tx_chain_id(out + 36); recovery_key(out + 44, (uint32_t)count); recovery_key(out + 48, (uint32_t)best);
    recovery_put64(out + 52, cursor); recovery_checksum(out + 60, out, 60);
}

static int save_entry(const entry_t *entry, const uint8_t *raw, size_t rawlen, int is_tip) {
    uint8_t key[4], value[REC_ENTRY_HEAD + SHARE_MSG_MAX + 32], meta[REC_CHAIN_STATE];
    entry_t genesis, old;
    if (chain_header(0, &genesis) || chain_header(tip, &old) || nE == INT_MAX) return -1;
    int index = nE;
    size_t length = encode_entry(value, index, entry, raw, rawlen);
    if (!length || recovery_begin()) return -1;
    recovery_key(key, (uint32_t)index);
    if (recovery_put(REC_ENTRIES, key, sizeof key, value, length, 1) ||
        map_put(REC_IDS, "IDX1", entry->id, 32, index, entry->id, 1)) goto failed;
    if (is_tip) {
        recovery_key(key, entry->height);
        if (map_put(REC_CANONICAL, "CAN1", key, sizeof key, index, entry->id, 0)) goto failed;
        for (int parent = entry->parent; parent >= 0;) {
            entry_t p; uint8_t current[32]; int existing;
            if (chain_header(parent, &p)) goto failed;
            recovery_key(key, p.height);
            int result = map_get(REC_CANONICAL, "CAN1", key, sizeof key, &existing, current);
            if (result < 0) goto failed;
            if (result == 1 && existing == parent && !memcmp(current, p.id, 32)) break;
            if (map_put(REC_CANONICAL, "CAN1", key, sizeof key, parent, p.id, 0)) goto failed;
            parent = p.parent;
        }
        for (uint64_t height = (uint64_t)entry->height + 1; height <= old.height; height++) {
            recovery_key(key, (uint32_t)height);
            if (recovery_delete(REC_CANONICAL, key, sizeof key)) goto failed;
        }
    }
    uint64_t cursor = loading_cursor ? loading_cursor : legacy_cursor;
    encode_chain_state(meta, genesis.id, nE + 1, is_tip ? index : tip, cursor);
    if (recovery_put(REC_META, "chain", 5, meta, sizeof meta, 0) || recovery_commit()) goto failed;
    nE++; if (is_tip) tip = index;
    legacy_cursor = cursor;
    return 0;
failed:
    recovery_abort();
    return -1;
}

static int lmdb_chain_init(const char *directory, accept_fn callback) {
    if (recovery_enabled() || (mkdir(directory, 0700) && errno != EEXIST)) return -1;
    int parent = open(directory, O_RDONLY | O_DIRECTORY | O_CLOEXEC | O_NOFOLLOW);
    if (parent < 0) return -1;
    const char *files[] = {"shares.v3", "shares.testnet-v4", "shares.mainnet-v4", "shares.testnet-v5", "shares.mainnet-v5", "shares.testnet-recovery-1"};
    struct stat st;
    for (unsigned i = 0; i < sizeof files / sizeof *files; i++) {
        if (!strcmp(files[i], CHAIN_FILE)) continue;
        if (!fstatat(parent, files[i], &st, AT_SYMLINK_NOFOLLOW) || errno != ENOENT) { close(parent); return -1; }
    }
    if (recovery_open(directory)) { close(parent); return -1; }
    memset(chain_cache, 0, sizeof chain_cache);
    on_accept = NULL;
    share_t genesis = {.version = SHARE_VERSION, .time = GENESIS_TIME, .bits = GENESIS_BITS, .rsv = NETWORK_MARKER};
    uint8_t gid[32], state[REC_CHAIN_STATE]; share_id(gid, &genesis);
    size_t length = sizeof state;
    int found = recovery_get(REC_META, "chain", 5, state, &length);
    if (found == 0) {
        for (int i = 0; i < REC_DATABASES; i++) {
            size_t count;
            if (recovery_count(i, &count) || count) goto failed;
        }
        uint8_t raw[SHARE_MSG_MAX], entry[REC_ENTRY_HEAD + SHARE_MSG_MAX + 32], key[4] = {0};
        entry_t g = {.s = genesis, .parent = -1}; memcpy(g.id, gid, 32);
        size_t rawlen = share_msg(raw, sizeof raw, &genesis, NULL, 0, NULL, 0);
        length = encode_entry(entry, 0, &g, raw, rawlen);
        encode_chain_state(state, gid, 1, 0, 0);
        if (recovery_begin() || recovery_put(REC_ENTRIES, key, sizeof key, entry, length, 1) ||
            map_put(REC_IDS, "IDX1", gid, 32, 0, gid, 1) || map_put(REC_CANONICAL, "CAN1", key, sizeof key, 0, gid, 1) ||
            recovery_put(REC_META, "chain", 5, state, sizeof state, 1) || recovery_commit()) goto failed;
        length = sizeof state;
    } else if (found != 1) goto failed;
    uint8_t network[8]; tx_chain_id(network);
    if (length != sizeof state || memcmp(state, "CHN1", 4) || !record_valid(state, length) ||
        memcmp(state + 4, gid, 32) || memcmp(state + 36, network, 8) ||
        !recovery_key_read(state + 44) || recovery_key_read(state + 44) > INT_MAX ||
        recovery_key_read(state + 48) >= recovery_key_read(state + 44)) goto failed;
    nE = (int)recovery_key_read(state + 44); tip = (int)recovery_key_read(state + 48);
    legacy_cursor = recovery_read64(state + 52);
    entry_t best, g;
    if (chain_header(0, &g) || memcmp(g.id, gid, 32) || chain_header(tip, &best) ||
        best.height >= (uint32_t)nE || chain_at_height(best.height) != tip) goto failed;
    size_t entries, ids, canonical;
    if (recovery_count(REC_ENTRIES, &entries) || recovery_count(REC_IDS, &ids) ||
        recovery_count(REC_CANONICAL, &canonical) || entries != (size_t)nE || ids != entries ||
        canonical != (size_t)best.height + 1 || chain_find(gid) != 0) goto failed;
    int fd = openat(parent, CHAIN_FILE, O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK);
    if (fd < 0 && errno != ENOENT) goto failed;
    if (fd >= 0) {
        if (fstat(fd, &st) || !S_ISREG(st.st_mode) || st.st_size < 0 || legacy_cursor > (uint64_t)st.st_size || flock(fd, LOCK_SH | LOCK_NB)) { close(fd); goto failed; }
        if (legacy_cursor < (uint64_t)st.st_size) {
            const char *reindex = getenv("CONSTELLA_REINDEX");
            if (!reindex || strcmp(reindex, "1")) { close(fd); log_msg("recovery: legacy history needs explicit CONSTELLA_REINDEX=1 on a preserved copy"); goto failed; }
            FILE *source = fdopen(fd, "rb");
            if (!source) { close(fd); goto failed; }
            if (fseeko(source, (off_t)legacy_cursor, SEEK_SET)) { fclose(source); goto failed; }
            uint8_t size[2], raw[SHARE_MSG_MAX], missing[32];
            while (legacy_cursor < (uint64_t)st.st_size) {
#if CONSTELLA_STATE_LEDGER
                entry_t current;
                if(import_target_enabled && !chain_header(tip,&current) && !memcmp(current.id,import_target,32))break;
#endif
                if (chain_interrupted() || fread(size, 1, 2, source) != 2) { fclose(source); goto failed; }
                size_t bytes = (size_t)size[0] | (size_t)size[1] << 8;
                if (bytes < SHARE_SIZE + 4 || bytes > sizeof raw || fread(raw, 1, bytes, source) != bytes) { fclose(source); goto failed; }
                off_t offset = ftello(source);
                if (offset < 0) { fclose(source); goto failed; }
                loading_cursor = (uint64_t)offset;
                int result = chain_submit(raw, bytes, missing, 0);
                if (result != CH_TIP && result != CH_ACCEPT) { fclose(source); goto failed; }
            }
            loading_cursor = 0;
            fclose(source);
        } else close(fd);
    }
    close(parent);
    on_accept = callback;
    if (chain_header(tip, &best)) { recovery_close(); return -1; }
    log_msg("chain: restored %d validated shares, height %u (LMDB; committed proofs are not replayed)", nE - 1, best.height);
    return 0;
failed:
    loading_cursor = 0;
    close(parent); recovery_close();
    return -1;
}
