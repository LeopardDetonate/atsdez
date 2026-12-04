// 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
/* Manual real-history qualification. No peers or wallets. The only proof
 * bypass is a FAILING guard: resume aborts if any old proof is revalidated. */
#include "share.h"
#include "ledger.h"
#include "sieve.h"
#include "recovery.h"
#include <assert.h>
#include <inttypes.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/resource.h>
#include <time.h>
#include <unistd.h>
static uint64_t proofs;
static int forbid;
static int measured_verify(const share_t *s, bn *out) {
    if (forbid) { fputs("FAIL: old proof validation on state restore\n", stderr); abort(); }
    proofs++; return share_verify(s, out);
}
#define share_verify measured_verify
#include "../src/chain.c"
#undef share_verify

static volatile sig_atomic_t stopping;
static void stop(int n) { (void)n; stopping = 1; }
static int audit_interrupted(void) { return stopping; }
static double seconds(void) {
    struct timespec ts; assert(!clock_gettime(CLOCK_MONOTONIC, &ts));
    return ts.tv_sec + ts.tv_nsec / 1e9;
}
static void hex(const uint8_t *id) { for (int i = 0; i < 32; i++) printf("%02x", id[i]); }
static int order(const void *a, const void *b) { return memcmp(((const acct_t *)a)->addr, ((const acct_t *)b)->addr, 32); }
static void report(ledger_t *ledger, double elapsed, int imported) {
    entry_t tip, genesis; assert(!chain_header(chain_tip(), &tip) && !chain_header(0, &genesis));
    struct rusage usage; assert(!getrusage(RUSAGE_SELF, &usage));
    printf("{\"seconds\":%.6f,\"max_rss_kib\":%ld,\"proofs_validated\":%" PRIu64 ",\"records_read\":%d,\"state\":{\"genesis\":\"", elapsed, usage.ru_maxrss, proofs, imported);
    hex(genesis.id); printf("\",\"tip\":\""); hex(tip.id);
    printf("\",\"height\":%u,\"known\":%d,\"escrow\":%" PRIu64 ",\"blocks\":%u,\"txs\":%" PRIu64 ",\"sci_paid\":%" PRIu64 ",\"sci_claims\":%u,\"accounts\":[",
           tip.height, chain_count()-1, ledger->escrow, ledger->blocks, ledger->txs, ledger->sci_paid, ledger->sci_claims);
    acct_t *sorted = ledger->n ? malloc((size_t)ledger->n * sizeof *sorted) : NULL;
    assert(!ledger->n || sorted);
    if (ledger->n) memcpy(sorted, ledger->a, (size_t)ledger->n * sizeof *sorted);
    if (ledger->n) qsort(sorted, (size_t)ledger->n, sizeof *sorted, order);
    for (int i = 0; i < ledger->n; i++) {
        acct_t *a = &sorted[i]; printf("%s{\"addr\":\"", i ? "," : ""); hex(a->addr);
        printf("\",\"balance\":%" PRIu64 ",\"nonce\":%" PRIu64 ",\"shares\":%u}", a->amt, a->nonce, a->shares);
    }
    free(sorted); puts("]}}");
}
int main(int argc, char **argv) {
    if (argc < 3 || argc > 4 || (strcmp(argv[1], "ingest") && strcmp(argv[1], "resume") && strcmp(argv[1], "oracle"))) return 2;
    if ((!strcmp(argv[1], "ingest")) != (argc == 4)) return 2;
    struct sigaction action = {.sa_handler = stop}; sigemptyset(&action.sa_mask);
    sigaction(SIGTERM, &action, NULL); sigaction(SIGINT, &action, NULL); chain_set_interrupt(audit_interrupted);
    forbid = strcmp(argv[1], "ingest") != 0;
    double start = seconds();
    if (!forbid && sieve_init()) return 1;
    if (chain_init(argv[2], NULL)) return 1;
    ledger_t ledger = {0};
    if (ledger_sync(&ledger)) return 1;
    int count = 0;
    if (!forbid) {
        FILE *input = fopen(argv[3], "rb"); if (!input) return 1;
        uint8_t header[2], raw[SHARE_MSG_MAX], missing[32];
        while (!stopping) {
            size_t n = fread(header, 1, 2, input);
            if (!n && feof(input)) break;
            if (n != 2) return 1;
            size_t bytes = (size_t)header[0] | (size_t)header[1] << 8;
            if (bytes < SHARE_SIZE + 4 || bytes > sizeof raw || fread(raw, 1, bytes, input) != bytes) return 1;
            int result = chain_submit(raw, bytes, missing, 0);
            if (result != CH_TIP && result != CH_ACCEPT && result != CH_DUP) return 1;
            /* The last suffix can intentionally be committed proof-first to
             * qualify accounting recovery after an interrupted process. */
            const char *lag = getenv("CONSTELLA_AUDIT_LEDGER_THROUGH");
            if ((!lag || count < atoi(lag)) && ledger_sync(&ledger)) return 1;
            count++;
            if (!(count % 10000)) fprintf(stderr, "AUDIT_PROGRESS records=%d proofs=%" PRIu64 " height=%u elapsed=%.1f\n", count, proofs, chain_entry(chain_tip())->height, seconds()-start);
        }
        if (ferror(input) || fclose(input) || stopping) return 1;
        if (getenv("CONSTELLA_AUDIT_LEDGER_THROUGH")) { recovery_close(); _exit(73); }
    }
    if (!strcmp(argv[1], "oracle")) {
        ledger_free(&ledger);
        if (ledger_build(&ledger)) return 1; /* Independent full accounting. */
    }
    report(&ledger, seconds()-start, count);
    ledger_free(&ledger); recovery_close(); return ferror(stdout) ? 1 : 0;
}
