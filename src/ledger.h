// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
/* State is derived from the best chain, applying each share's transactions and,
 * at every block, a work-weighted PPLNS payout. Full replay remains the
 * reference and restart/deep-reorg fallback; ledger_sync caches recent undo. */
#ifndef LEDGER_H
#define LEDGER_H
#include <stdint.h>
#include <stddef.h>
#include "tx.h"
#include "params.h"

typedef struct { uint8_t addr[32]; uint64_t amt, nonce; uint32_t shares; } acct_t;
#ifndef CONSTELLA_STATE_LEDGER
#define CONSTELLA_STATE_LEDGER 0
#endif
/* Owned values: reads return 1 found, 0 absent, -1 local failure. Writes belong
 * to the transition's external transaction, never an independent commit. */
typedef struct {
    void *context;
    int (*read)(void *, const uint8_t[32], acct_t *);
    int (*write)(void *, const acct_t *);
} ledger_account_io;
struct ledger_cache;
struct ledger_undo;
struct ledger_disk;

typedef struct {
    acct_t  *a;
    int      n, cap;
    int32_t *idx;              /* open-addressed index into a[] */
    uint32_t icap;
    uint8_t hash_key[16];      /* ephemeral index salt; never consensus data */
    uint32_t recent[64];       /* exact-address cache: account index + 1 */
    uint64_t escrow, txs;
    uint32_t blocks;
    uint64_t sci_paid;
    uint32_t sci_claims;
    struct ledger_cache *cache;
    struct ledger_undo *record; /* non-NULL only while applying one share */
    const ledger_account_io *accounts; /* NULL selects the legacy RAM oracle */
    struct ledger_disk *disk; /* isolated development backend; never serialized */
} ledger_t;

#define SCI_SEEN_MAX (SCI_EPOCH * SHARE_MAX_SCI)

typedef struct {
    uint32_t epoch, n;
    uint8_t  miner[SCI_SEEN_MAX][32];
    uint64_t k[SCI_SEEN_MAX];
} sci_seen_t;

enum { LEDGER_INVALID = -1, LEDGER_NOMEM = -2 };

void sci_seen_reset(sci_seen_t *S, uint32_t epoch);
/* 1 = first occurrence (payable), 0 = already seen this epoch, or full. */
int  sci_seen_mark(sci_seen_t *S, const uint8_t miner[32], uint32_t epoch, uint64_t k);
/* What ledger_build runs on a freshly malloc'd seen table before first use.
 * Exposed (not static) so tests can drive the exact initialisation on a
 * struct they control, rather than depending on what a particular malloc
 * implementation happens to hand back. */
void sci_seen_init(sci_seen_t *S);

acct_t *ledger_acct(ledger_t *L, const uint8_t addr[32], int create);
int     ledger_read_account(ledger_t *L, const uint8_t addr[32], acct_t *out);
int     ledger_credit(ledger_t *L, const uint8_t addr[32], uint64_t amt);
/* 0 = applied; -1 = not valid in this state (skipped, deterministic everywhere). */
int     ledger_apply_tx(ledger_t *L, const tx_t *t, const uint8_t miner[32]);
/* Split pool across shares in proportion to weight; remainder to finder. */
int     pplns_pay(ledger_t *L, const uint8_t (*miners)[32], const uint64_t *w, int cnt,
                  const uint8_t finder[32], uint64_t pool);
/* A fixed cut of the escrow, released at every block. Integer division, and
 * the multiply comes first: the Go explorer must compute it identically. */
uint64_t sci_release(uint64_t escrow);
/* Split the release across claim owners by weight, remainder to the finder.
 * With no claims it pays nothing and the escrow simply grows — pplns_pay()
 * would otherwise credit the whole release to the finder. */
int      ledger_sci_pay(ledger_t *L, const uint8_t (*owners)[32], const uint64_t *w,
                        int cnt, const uint8_t finder[32]);
int     ledger_build(ledger_t *L);               /* replay genesis..best tip */
/* Apply only the changed suffix. Failure retains a complete, valid prefix;
 * callers must stop serving until a successful retry. No cache is persisted. */
int     ledger_sync(ledger_t *L);
int     ledger_tip(const ledger_t *L);           /* -1 if not synchronized */
void    ledger_free(ledger_t *L);
#if CONSTELLA_STATE_LEDGER
/* Attach only to an empty ledger and a separate experimental state directory.
 * The validated chain must already be open. No existing recovery DB migration. */
int ledger_disk_open(ledger_t *L, const char *directory, size_t map_bytes);
int ledger_disk_root(ledger_t *L, uint8_t map_root[32], uint8_t checkpoint[32], uint64_t *accounts);
int ledger_archive_before(ledger_t *,uint32_t before,const char *a,const char *b,int qa,uint64_t byte_budget,const char *snapshot_witness);
int ledger_snapshot_export(ledger_t *,const char *path,uint64_t byte_budget);
#endif
#endif
