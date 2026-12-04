// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
/* Optional current-account storage probe, not chain/capacity qualification. */
#include "state_lmdb.h"
#include "blake2b.h"
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/resource.h>
#include <sys/stat.h>
#include <time.h>

static double seconds(void) { struct timespec t; clock_gettime(CLOCK_MONOTONIC, &t); return (double)t.tv_sec + t.tv_nsec / 1e9; }
static void address(uint8_t out[32], size_t i) {
    uint8_t bytes[8]; for (unsigned j = 0; j < 8; j++) bytes[j] = (uint8_t)(i >> (8 * j));
    blake2b(out, 32, bytes, sizeof bytes);
}
int main(int argc, char **argv) {
    if (argc != 3) return 2;
    char *end; unsigned long n = strtoul(argv[2], &end, 10);
    if (!*argv[2] || *end || n < 1 || n > 1000000 || sizeof(size_t) < 8) return 2;
    state_db *db = state_db_open(argv[1], (size_t)2 * 1024 * 1024 * 1024);
    if (!db) return 3;
    double start = seconds();
    for (unsigned pass = 0; pass < 2; pass++) {
        for (size_t i = 0; i < n; i++) {
            if (i % 512 == 0 && state_db_begin(db, 1)) goto fail;
            uint8_t key[32]; address(key, i);
            state_account account = {(uint64_t)i * 599 + pass, (uint64_t)i + pass, (uint64_t)i * 2};
            if (state_db_account_set(db, key, &account)) goto fail;
            if ((i % 512 == 511 || i + 1 == n) && state_db_commit(db)) goto fail;
        }
    }
    double writes = seconds() - start;
    state_db_close(db); db = state_db_open(argv[1], (size_t)2 * 1024 * 1024 * 1024);
    if (!db || state_db_begin(db, 0)) goto fail;
    size_t count, nodes;
    if (state_db_account_count(db, &count) || count != n || state_db_nodes(db, &nodes) || nodes != 2 * n - 1) goto fail;
    uint8_t root[32]; if (state_db_root(db, root)) goto fail;
    double reads_start = seconds();
    for (size_t i = 0; i < n; i++) {
        uint8_t key[32]; address(key, i); state_account account;
        if (state_db_account_get(db, key, &account, NULL) != 1 || account.balance != i * 599 + 1 || account.nonce != i + 1 || account.shares != i * 2) goto fail;
    }
    double reads = seconds() - reads_start;
    if (state_db_commit(db)) goto fail;
    state_db_close(db);
    char path[4096]; int length = snprintf(path, sizeof path, "%s/data.mdb", argv[1]);
    struct stat st; struct rusage usage;
    if (length < 0 || (size_t)length >= sizeof path || stat(path, &st) || getrusage(RUSAGE_SELF, &usage)) return 4;
    printf("{\"accounts\":%lu,\"nodes\":%zu,\"update_passes\":2,\"write_seconds\":%.6f,\"read_all_seconds\":%.6f,\"allocated_bytes\":%llu,\"file_bytes\":%llu,\"max_rss_kib\":%ld,\"root\":\"",
        n, nodes, writes, reads, (unsigned long long)st.st_blocks * 512, (unsigned long long)st.st_size, usage.ru_maxrss);
    for (unsigned i = 0; i < 32; i++) printf("%02x", root[i]);
    puts("\",\"scope\":\"synthetic account storage only; no proofs, chain, SQL or host qualification\"}");
    return 0;
fail:
    state_db_close(db); return 5;
}
