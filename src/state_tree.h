// 📡 Signals → https://194-242-56-10.sslip.io/m/gh
/* Experimental authenticated current-state map. Not enabled in any network.
 * Storage callbacks MUST share an external transaction with root publication.
 * On any write failure abort that transaction; do not reuse partial writes. */
#ifndef CONSTELLA_STATE_TREE_H
#define CONSTELLA_STATE_TREE_H
#include <stddef.h>
#include <stdint.h>

#define STATE_REF_BYTES 66
#define STATE_KEY_BYTES 34
#define STATE_NODE_MAX 132
#define STATE_PROOF_MAX 256
#define STATE_EMPTY_DEPTH 257

typedef struct { uint16_t depth; uint8_t prefix[32], hash[32]; } state_ref;
typedef struct {
    void *context;
    /* get: 1 found, 0 absent, -1 error; exact node length returned. */
    int (*get)(void *, const uint8_t[STATE_KEY_BYTES], uint8_t[STATE_NODE_MAX], size_t *);
    int (*put)(void *, const uint8_t[STATE_KEY_BYTES], const uint8_t *, size_t);
    int (*del)(void *, const uint8_t[STATE_KEY_BYTES]);
} state_storage;
typedef struct { uint16_t depth; state_ref sibling; } state_step;
typedef struct {
    state_ref terminal;
    uint8_t value[32];
    uint16_t count;
    state_step steps[STATE_PROOF_MAX]; /* root to terminal */
} state_proof;

void state_empty(state_ref *root);
int state_ref_encode(uint8_t out[STATE_REF_BYTES], const state_ref *ref);
int state_ref_decode(state_ref *ref, const uint8_t in[STATE_REF_BYTES]);
int state_root(uint8_t out[32], const state_ref *root);
/* Set/delete mutate ONLY current tree nodes: N leaves + N-1 branches.
 * Old roots need an independent undo/checkpoint design; they are not retained. */
int state_set(state_storage *store, state_ref *root, const uint8_t key[32], const uint8_t value[32]);
int state_delete(state_storage *store, state_ref *root, const uint8_t key[32]);
/* Returns 1 included, 0 absent, -1 local storage/integrity error. */
int state_get(state_storage *store, const state_ref *root, const uint8_t key[32], uint8_t value[32], state_proof *proof);
/* Pure verifier: 1 inclusion of value, 0 proven absence, -1 invalid proof.
 * expected_root MUST have an independently established validation/trust basis. */
int state_verify(const uint8_t expected_root[32], const uint8_t key[32], const state_proof *proof, uint8_t value[32]);
/* Canonical, bounded wire codec; rejects trailing bytes and malformed paths. */
size_t state_proof_encode(uint8_t *out, size_t capacity, const state_proof *proof);
int state_proof_decode(state_proof *proof, const uint8_t *in, size_t length);
#endif
