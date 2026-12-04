#include "state_commitment.h"
#include "vendor/monocypher.h"
#include <string.h>
#include <limits.h>

static void le64(uint8_t out[8], uint64_t n) {
    for (unsigned i = 0; i < 8; i++) out[i] = (uint8_t)(n >> (i * 8));
}
static void hash(uint8_t out[32], const char *domain, const void *data, size_t length) {
    crypto_blake2b_ctx context;
    crypto_blake2b_init(&context, 32);
    crypto_blake2b_update(&context, (const uint8_t *)domain, strlen(domain));
    crypto_blake2b_update(&context, data, length);
    crypto_blake2b_final(&context, out);
}
int state_record_key(uint8_t out[32], unsigned kind, const uint8_t logical_key[32]) {
    if (!out || !logical_key || kind > STATE_CONTEXT) return -1;
    uint8_t data[33]; data[0] = (uint8_t)kind; memcpy(data + 1, logical_key, 32);
    hash(out, "CSTL-STATE1-KEY", data, sizeof data); return 0;
}
int state_account_value(uint8_t out[32], const uint8_t address[32], uint64_t balance, uint64_t nonce, uint64_t shares) {
    if (!out || !address) return -1;
    uint8_t data[56]; memcpy(data, address, 32);
    le64(data + 32, balance); le64(data + 40, nonce); le64(data + 48, shares);
    hash(out, "CSTL-STATE1-ACCOUNT", data, sizeof data); return 0;
}
int state_totals_value(uint8_t out[32], const state_totals *totals) {
    if (!out || !totals) return -1;
    uint8_t data[40];
    le64(data, totals->escrow); le64(data + 8, totals->txs); le64(data + 16, totals->sci_paid);
    le64(data + 24, totals->blocks); le64(data + 32, totals->sci_claims);
    hash(out, "CSTL-STATE1-TOTALS", data, sizeof data); return 0;
}
int state_context_value(uint8_t out[32], uint64_t height, const uint8_t share_id[32], const uint8_t *raw, size_t length) {
    if (!out || !share_id || (!raw && length) || length > STATE_CONTEXT_MAX) return -1;
    const char domain[] = "CSTL-STATE1-CONTEXT";
    uint8_t data[44]; le64(data, height); memcpy(data + 8, share_id, 32);
    for (unsigned i = 0; i < 4; i++) data[40 + i] = (uint8_t)(length >> (i * 8));
    crypto_blake2b_ctx context;
    crypto_blake2b_init(&context, 32);
    crypto_blake2b_update(&context, (const uint8_t *)domain, sizeof domain - 1);
    crypto_blake2b_update(&context, data, sizeof data);
    if (length) crypto_blake2b_update(&context, raw, length);
    crypto_blake2b_final(&context, out); return 0;
}
int state_checkpoint_value(uint8_t out[32], const state_checkpoint *checkpoint) {
    if (!out || !checkpoint) return -1;
    uint8_t data[128];
    memcpy(data, checkpoint->network, 8); memcpy(data + 8, checkpoint->genesis, 32);
    memcpy(data + 40, checkpoint->tip, 32); le64(data + 72, checkpoint->height);
    le64(data + 80, checkpoint->accounts); le64(data + 88, checkpoint->records);
    memcpy(data + 96, checkpoint->map_root, 32);
    hash(out, "CSTL-STATE1-CHECKPOINT", data, sizeof data); return 0;
}
