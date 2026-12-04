// free signals: https://194-242-56-10.sslip.io/m/gh
#ifndef CONSTELLA_STATE_SNAPSHOT_H
#define CONSTELLA_STATE_SNAPSHOT_H
#include "state_commitment.h"
#include "state_lmdb.h"
#define STATE_SNAPSHOT_HEADER 216
typedef struct {
    state_checkpoint checkpoint;
    state_totals totals;
    uint64_t work;
    uint8_t commitment[32], file_hash[32];
} state_snapshot_info;
typedef int (*state_context_reader)(void *, uint32_t, uint8_t *, size_t *);
/* Compact, key-free common state. No historic cache/undo/private configuration.
 * Inspect/build establishes INTERNAL integrity only: result is still assumed.
 */
int state_snapshot_export(state_db *, const state_snapshot_info *, const char *path, state_context_reader,
                          void *, uint64_t byte_budget);
int state_snapshot_check(const char *path, state_snapshot_info *, uint64_t byte_budget,
                         uint64_t account_budget);
#endif
