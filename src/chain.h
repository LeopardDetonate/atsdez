// free signals: https://194-242-56-10.sslip.io/m/gh
/* Sharechain: every share points at the previous share (P2Pool-style).
 * Fork choice: most cumulative work, ties broken by lowest id.
 * Wire/disk message: share (124) | u16 ntx | ntx * tx (152)
 *                              | u16 nsci | nsci * claim (12). */
#ifndef CHAIN_H
#define CHAIN_H
#include <stddef.h>
#include <stdint.h>
#include <string.h>
#include "share.h"

typedef struct {
    share_t  s;
    uint8_t  id[32];
    int      parent;
    uint32_t height;
    uint8_t  tlen;
    uint8_t  ntx;
    uint8_t  nsci;
    uint64_t work;          /* cumulative */
    tx_t    *txs;
    sci_t   *sci;
} entry_t;

/* Local resource failure is not evidence that a share is invalid. In
 * particular, startup must never truncate history after an allocation error. */
enum { CH_TIP, CH_ACCEPT, CH_DUP, CH_ORPHAN, CH_INVALID, CH_ERROR };

typedef void (*accept_fn)(int idx, int is_tip);

int            chain_init(const char *datadir, accept_fn cb);
int            chain_submit(const uint8_t *msg, size_t len, uint8_t missing[32], int64_t now);
/* Return encoded length, or 0 without writing on invalid input/short capacity. */
size_t         chain_msg(int idx, uint8_t *out, size_t cap);
size_t         share_msg(uint8_t *out, size_t cap, const share_t *s, const tx_t *txs, int ntx,
                         const sci_t *sci, int nsci);
/* 0 on success. Exported so the unit tests can reach the framing rules. */
int            chain_parse_msg(const uint8_t *msg, size_t len, share_t *s, tx_t *txs, int *ntx,
                               sci_t *sci, int *nsci);
int            chain_find(const uint8_t id[32]);
const entry_t *chain_entry(int idx);
/* Owned reads remain valid across any later lookup or cache eviction. The
 * borrowed chain_entry API is retained for the legacy offline test oracles. */
typedef struct {
    entry_t entry;
    tx_t txs[SHARE_MAX_TX];
    sci_t sci[SHARE_MAX_SCI];
} chain_view_t;
static inline int chain_read(int idx, chain_view_t *view) {
    const entry_t *source = chain_entry(idx);
    if (!source || source->ntx > SHARE_MAX_TX || source->nsci > SHARE_MAX_SCI ||
        (source->ntx && !source->txs) || (source->nsci && !source->sci)) return -1;
    view->entry = *source;
    if (source->ntx) memcpy(view->txs, source->txs, (size_t)source->ntx * sizeof *view->txs);
    if (source->nsci) memcpy(view->sci, source->sci, (size_t)source->nsci * sizeof *view->sci);
    view->entry.txs = source->ntx ? view->txs : NULL;
    view->entry.sci = source->nsci ? view->sci : NULL;
    return 0;
}
static inline int chain_header(int idx, entry_t *header) {
    const entry_t *source = chain_entry(idx);
    if (!source) return -1;
    *header = *source;
    header->txs = NULL; header->sci = NULL;
    return 0;
}
int chain_error(void);
#if CONSTELLA_STATE_LEDGER
int chain_archive_before(uint32_t before,const char *a,const char *b,int qa,uint64_t byte_budget);
void chain_import_target(const uint8_t id[32]);
#endif
void chain_set_interrupt(int (*interrupted)(void));
int chain_interrupted(void);
int            chain_count(void);
int            chain_tip(void);
int            chain_at_height(uint32_t height); /* canonical index, O(1), or -1 */
unsigned       chain_next_bits(int parent);
int            chain_path(int **out);                     /* genesis..tip, caller frees */
int            chain_locator(uint8_t (*out)[32], int max);
int            chain_orphans(void);
/* The epoch anchor for a share at `height` whose parent is `par`: the
 * ancestor at sci_epoch(height). Exported because the miner must derive the
 * same region the validator will check against -- two copies of this walk
 * would let the node mine claims its own accept() rejects. */
void           chain_epoch_anchor(int par, uint32_t height, uint8_t out[32]);
#endif
