// 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
/* Common C/Go encodings for the experimental state-map schema. These encode
 * commitments only; they do not validate a snapshot or activate consensus. */
#ifndef CONSTELLA_STATE_COMMITMENT_H
#define CONSTELLA_STATE_COMMITMENT_H
#include <stddef.h>
#include <stdint.h>

enum { STATE_ACCOUNT, STATE_TOTALS, STATE_CONTEXT };
#define STATE_CONTEXT_MAX 4096
typedef struct {
    uint64_t escrow, txs, sci_paid, blocks, sci_claims;
} state_totals;
typedef struct {
    uint8_t network[8], genesis[32], tip[32], map_root[32];
    uint64_t height, accounts, records;
} state_checkpoint;

int state_record_key(uint8_t out[32], unsigned kind, const uint8_t logical_key[32]);
int state_account_value(uint8_t out[32], const uint8_t address[32], uint64_t balance, uint64_t nonce, uint64_t shares);
int state_totals_value(uint8_t out[32], const state_totals *totals);
int state_context_value(uint8_t out[32], uint64_t height, const uint8_t share_id[32], const uint8_t *raw, size_t length);
int state_checkpoint_value(uint8_t out[32], const state_checkpoint *checkpoint);
#endif
