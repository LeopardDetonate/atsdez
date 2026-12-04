/* Synthetic ACCOUNTING-only growth probe, not proof/network/SQL qualification.
 * Public counter-derived addresses and an independent balance/nonce array.
 * ./bench-accounts ACCOUNTS TRANSACTIONS
 */
#include "ledger.h"
#include "util.h"
#include <inttypes.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/resource.h>

static void key(uint8_t out[32], uint64_t n) {
    memset(out, 0x5a, 32);
    for (int i = 0; i < 8; i++, n >>= 8) out[24 + i] = (uint8_t)n;
}
int main(int argc, char **argv) {
    char *end1, *end2;
    if (argc != 3) return 2;
    unsigned long n = strtoul(argv[1], &end1, 10), count = strtoul(argv[2], &end2, 10);
    if (*end1 || *end2 || n < 2 || n > 1000000 || count > 10000000) return 2;
    uint64_t *balance = calloc(n, sizeof *balance), *nonce = calloc(n, sizeof *nonce);
    if (!balance || !nonce) return 1;
    ledger_t ledger = {0};
    uint64_t began = now_ns();
    uint8_t addr[32], miner[32]; key(miner, n - 1);
    for (unsigned long i = 0; i < n; i++) {
        key(addr, i); balance[i] = 100000000;
        if (ledger_credit(&ledger, addr, balance[i])) return 1;
    }
    double creation = (now_ns() - began) / 1e9;
    began = now_ns();
    for (unsigned long i = 0; i < count; i++) {
        unsigned long from = i % n, to = i % 7 ? (i * 17 + 3) % n : from;
        tx_t tx = {.amount = 3 + i % 17, .fee = 1, .nonce = nonce[from]};
        key(tx.from, from); key(tx.to, to);
        if (ledger_apply_tx(&ledger, &tx, miner)) return 1;
        balance[from] -= tx.amount + tx.fee; balance[to] += tx.amount; balance[n - 1] += tx.fee; nonce[from]++;
    }
    double transactions = (now_ns() - began) / 1e9;
    uint64_t total = 0;
    for (unsigned long i = 0; i < n; i++) {
        key(addr, i); acct_t *account = ledger_acct(&ledger, addr, 0);
        if (!account || account->amt != balance[i] || account->nonce != nonce[i]) return 1;
        total += account->amt;
    }
    if (total != (uint64_t)n * 100000000 || ledger.txs != count || ledger.n != (int)n) return 1;
    struct rusage usage;
    if (getrusage(RUSAGE_SELF, &usage)) return 1;
    printf("{\"scope\":\"synthetic C accounting only; no PoW/signatures/network/SQL/durability\","
           "\"accounts\":%lu,\"transactions\":%lu,\"create_seconds\":%.6f,\"transaction_seconds\":%.6f,"
           "\"max_rss_kib\":%ld,\"all_balances_nonces_match\":true,\"conservation\":true}\n",
           n, count, creation, transactions, usage.ru_maxrss);
    ledger_free(&ledger); free(balance); free(nonce); return 0;
}
