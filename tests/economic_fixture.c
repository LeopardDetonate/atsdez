/* Local-only economic capacity input: real mainnet proofs and signatures.
 * All seeds below are PUBLIC TEST CONSTANTS. Never use them for funds.
 * No validation bypass or consensus parameter override is used. */
#include "chain.h"
#include "ledger.h"
#include "net.h"
#include "resolve.h"
#include "sieve.h"
#include "wallet.h"
#include "util.h"
#include "vendor/monocypher.h"
#include <assert.h>
#include <inttypes.h>
#include <stdio.h>
#include <stdlib.h>
#include <pthread.h>
#include <stdatomic.h>
#include <time.h>

static uint64_t transaction_time;

static void key(wallet_t *wallet, unsigned number) {
    uint8_t seed[32] = {0xEC, 0x01};
    for (int i = 0; i < 4; i++) seed[4+i] = (uint8_t)(number >> (8*i));
    wallet_from_seed(wallet, seed);
}
/* The daemon returns the first four-prime share in a window. Funding a test
 * ledger needs a six-prime block; sieve all six positions and examine every
 * survivor instead of throwing away the rest of each window. */
typedef struct {
    job_t *job;
    const uint32_t *primes;
    uint32_t *roots;
    int count;
    atomic_uint_fast64_t next;
    atomic_int done;
    uint64_t k;
} block_search;
static uint32_t inverse(uint32_t a, uint32_t q) {
    int64_t t = 0, nt = 1, r = q, nr = a;
    while (nr) {
        int64_t d = r/nr, x = t-d*nt; t = nt; nt = x;
        x = r-d*nr; r = nr; nr = x;
    }
    return (uint32_t)(t < 0 ? t+q : t);
}
static void *block_worker(void *arg) {
    block_search *search = arg; uint64_t *bitmap = malloc(SIEVE_W/8); assert(bitmap);
    while (!atomic_load(&search->done)) {
        uint64_t win = atomic_fetch_add(&search->next, 1); assert(win < SIEVE_WINDOWS);
        uint64_t start = win*SIEVE_W; memset(bitmap, 0, SIEVE_W/8);
        for (int i = 0; i < search->count; i++) {
            uint32_t q = search->primes[i], km = (uint32_t)(start%q);
            for (int j = 0; j < TUPLE_N; j++) {
                uint32_t root = search->roots[i*TUPLE_N+j];
                uint32_t first = root >= km ? root-km : root+q-km;
                for (uint32_t x = first; x < SIEVE_W; x += q) bitmap[x>>6] |= 1ULL << (x&63);
            }
        }
        for (uint32_t i = 0; i < SIEVE_W/64 && !atomic_load(&search->done); i++) {
            uint64_t m = ~bitmap[i];
            while (m) {
                uint64_t k = start+i*64+(uint64_t)__builtin_ctzll(m); m &= m-1;
                bn p; bn_add_u64(&p, &search->job->base, (uint64_t)WHEEL*k, search->job->n);
                if (tuple_len(&p, search->job->n) >= BLOCK_K) {
                    if (!atomic_exchange(&search->done, 1)) search->k = k;
                    break;
                }
            }
        }
        if (!(win%4096)) fprintf(stderr, "funding block search window=%" PRIu64 "\n", win);
    }
    free(bitmap); return NULL;
}
static int searching(void *arg) {
    return !atomic_load(&((block_search *)arg)->done);
}
static void *share_worker(void *arg) {
    block_search *search = arg; uint64_t *bitmap = malloc(SIEVE_W/8); assert(bitmap);
    while (!atomic_load(&search->done)) {
        uint64_t win = atomic_fetch_add(&search->next, 1); assert(win < SIEVE_WINDOWS);
        search_out found = {0};
        if (job_search(search->job, win, bitmap, &found, searching, search) == 1) {
            if (!atomic_exchange(&search->done, 1)) search->k = found.k;
            break;
        }
    }
    free(bitmap); return NULL;
}
static void mine(share_t *s, int minimum) {
    job_t *job = job_new(s, 1); assert(job);
    if (minimum == BLOCK_K) {
        block_search search = {.job = job};
        search.primes = sieve_primes(&search.count);
        search.roots = malloc((size_t)search.count*TUPLE_N*sizeof *search.roots); assert(search.roots);
        atomic_init(&search.next, 0); atomic_init(&search.done, 0);
        for (int i = 0; i < search.count; i++) {
            uint32_t q = search.primes[i], inv = inverse(WHEEL%q, q);
            uint32_t bq = bn_mod_u32(&job->base, q, job->n);
            for (int j = 0; j < TUPLE_N; j++) {
                uint32_t v = (bq+TUPLE_OFF[j])%q;
                search.roots[i*TUPLE_N+j] = (uint32_t)((uint64_t)((q-v)%q)*inv%q);
            }
        }
        pthread_t workers[8];
        for (int i = 0; i < 8; i++) assert(!pthread_create(&workers[i], NULL, block_worker, &search));
        for (int i = 0; i < 8; i++) assert(!pthread_join(workers[i], NULL));
        s->k = search.k; free(search.roots); job_put(job); return;
    }
    assert(minimum == SHARE_K);
    block_search search = {.job = job};
    atomic_init(&search.next, 0); atomic_init(&search.done, 0);
    pthread_t workers[8];
    for (int i = 0; i < 8; i++) assert(!pthread_create(&workers[i], NULL, share_worker, &search));
    for (int i = 0; i < 8; i++) assert(!pthread_join(workers[i], NULL));
    s->k = search.k; job_put(job);
}
static void append(FILE *file, ledger_t *ledger, wallet_t *miner, tx_t *txs, int count, int minimum) {
    entry_t parent; assert(!chain_header(chain_tip(), &parent));
    share_t s = {0}; s.version = SHARE_VERSION; s.rsv = NETWORK_MARKER;
    s.bits = chain_next_bits(chain_tip()); s.height = parent.height + 1;
    s.time = GENESIS_TIME + (uint64_t)s.height * SHARE_SPACING;
    if (s.height > 1) s.time = transaction_time + (uint64_t)(s.height-2)*SHARE_SPACING;
    memcpy(s.prev, parent.id, 32); memcpy(s.miner, miner->pk, 32);
    assert(!share_root(s.tx_root, txs, count, NULL, 0)); mine(&s, minimum);
    uint8_t raw[SHARE_MSG_MAX], missing[32];
    size_t n = share_msg(raw, sizeof raw, &s, txs, count, NULL, 0); assert(n);
    assert(chain_submit(raw, n, missing, 0) == CH_TIP);
    assert(!ledger_sync(ledger));
    uint8_t size[2] = {(uint8_t)n, (uint8_t)(n >> 8)};
    assert(fwrite(size, 1, 2, file) == 2 && fwrite(raw, 1, n, file) == n);
    if (!(s.height % 64)) fprintf(stderr, "height=%u accounts=%d txs=%" PRIu64 "\n", s.height, ledger->n, ledger->txs);
}
static int generate(const char *dir, const char *path, unsigned accounts, const char *funding) {
    assert(accounts >= 16 && accounts <= 65536 && accounts % SHARE_MAX_TX == 0);
    assert(!sieve_init() && !chain_init(dir, NULL));
    ledger_t ledger = {0}; assert(!ledger_sync(&ledger));
    wallet_t miner; key(&miner, 0);
    FILE *file = fopen(path, "wx"); assert(file);
    if (funding) {
        FILE *input = fopen(funding, "rb"); assert(input);
        uint8_t size[2], raw[SHARE_MSG_MAX], missing[32];
        assert(fread(size, 1, 2, input) == 2);
        size_t n = (size_t)size[0] | (size_t)size[1] << 8;
        assert(n <= sizeof raw && fread(raw, 1, n, input) == n && !fclose(input));
        assert(chain_submit(raw, n, missing, 0) == CH_TIP && !ledger_sync(&ledger));
        assert(ledger.blocks == 1 && ledger_acct(&ledger, miner.pk, 0)->amt > accounts*1001ULL);
        assert(fwrite(size, 1, 2, file) == 2 && fwrite(raw, 1, n, file) == n);
    } else append(file, &ledger, &miner, NULL, 0, BLOCK_K);
    /* One funded miner fans out to new signing accounts, then each sends a
     * payment back. This exercises new-account allocation, nonces and fees. */
    /* Keep transaction headers within the live gossip/future-time rules.
     * This is an accelerated burst, not a wall-clock arrival-rate test. */
    uint64_t span = (uint64_t)accounts*2/SHARE_MAX_TX*SHARE_SPACING;
    transaction_time = (uint64_t)time(NULL) - (span > 6000 ? span-6000 : 60);
    for (int returning = 0; returning < 2; returning++) {
        for (unsigned base = 1; base <= accounts; base += SHARE_MAX_TX) {
            tx_t txs[SHARE_MAX_TX] = {0};
            acct_t *fund = ledger_acct(&ledger, miner.pk, 0); assert(fund);
            uint64_t nonce = fund->nonce;
            for (unsigned j = 0; j < SHARE_MAX_TX; j++) {
                wallet_t recipient; key(&recipient, base+j);
                tx_t *tx = &txs[j];
                memcpy(tx->from, returning ? recipient.pk : miner.pk, 32);
                memcpy(tx->to, returning ? miner.pk : recipient.pk, 32);
                tx->amount = returning ? 400 : 1000; tx->fee = 1;
                tx->nonce = returning ? 0 : nonce+j;
                tx_sign(tx, returning ? recipient.sk : miner.sk);
                assert(!tx_check_sig(tx)); crypto_wipe(&recipient, sizeof recipient);
            }
            append(file, &ledger, &miner, txs, SHARE_MAX_TX, SHARE_K);
        }
    }
    assert(ledger.n == (int)accounts+1 && ledger.txs == (uint64_t)accounts*2);
    uint64_t total = ledger.escrow;
    for (int i = 0; i < ledger.n; i++) total += ledger.a[i].amt;
    assert(total == (uint64_t)ledger.blocks*BLOCK_REWARD);
    for (unsigned i = 1; i <= accounts; i++) {
        wallet_t recipient; key(&recipient, i);
        acct_t *a = ledger_acct(&ledger, recipient.pk, 0);
        assert(a && a->amt == 599 && a->nonce == 1);
        crypto_wipe(&recipient, sizeof recipient);
    }
    fprintf(stderr, "DONE accounts=%d txs=%" PRIu64 " blocks=%u escrow=%" PRIu64 "\n", ledger.n, ledger.txs, ledger.blocks, ledger.escrow);
    assert(!fclose(file)); ledger_free(&ledger); crypto_wipe(&miner, sizeof miner); return 0;
}
static int push(const char *host, const char *path) {
    wallet_t identity; key(&identity, 999999);
    net_client_t client; assert(!net_client_open(&client, host, &identity));
    FILE *file = fopen(path, "rb"); assert(file);
    uint8_t size[2], raw[SHARE_MSG_MAX]; unsigned count = 0;
    while (fread(size, 1, 2, file) == 2) {
        size_t n = (size_t)size[0] | (size_t)size[1] << 8;
        assert(n <= sizeof raw && fread(raw, 1, n, file) == n);
        /* The wallet API's initial deadline covers one exchange. This long
         * fixture connection performs many independently bounded exchanges. */
        client.deadline = now_ns() + 10000000000ULL;
        if (net_client_send(&client, MSG_SHARE, raw, (uint16_t)n)) {
            fprintf(stderr, "send failed at record %u\n", count+1); goto failed;
        }
        count++;
        /* A response is a processing barrier and bounds outstanding writes. */
        uint16_t got;
        if (net_client_send(&client, MSG_GETACCT, identity.pk, 32) ||
            net_client_wait(&client, MSG_ACCT, raw, &got) || got != 28) {
            fprintf(stderr, "account barrier failed at record %u\n", count); goto failed;
        }
    }
    assert(feof(file) && !ferror(file) && !fclose(file));
    net_client_close(&client); crypto_wipe(&identity, sizeof identity);
    printf("{\"sent\":%u}\n", count); return 0;
failed:
    fclose(file); net_client_close(&client); crypto_wipe(&identity, sizeof identity); return 1;
}
int main(int argc, char **argv) {
    if (argc > 1 && !strcmp(argv[1], "--resolve-seed")) return resolve_main(argc, argv);
    if ((argc == 5 || argc == 6) && !strcmp(argv[1], "generate")) return generate(argv[2], argv[3], (unsigned)strtoul(argv[4], NULL, 10), argc == 6 ? argv[5] : NULL);
    if (argc == 4 && !strcmp(argv[1], "push")) return push(argv[2], argv[3]);
    return 2;
}
