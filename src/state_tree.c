#include "state_tree.h"
#include "blake2b.h"
#include <stdlib.h>
#include <string.h>

static unsigned bit(const uint8_t key[32], unsigned n) { return (key[n / 8] >> (7 - n % 8)) & 1; }
static unsigned common(const uint8_t a[32], const uint8_t b[32], unsigned limit) {
    unsigned n = 0;
    while (n < limit && bit(a, n) == bit(b, n)) n++;
    return n;
}
static void prefix(uint8_t out[32], const uint8_t key[32], unsigned depth) {
    memcpy(out, key, 32);
    if (depth == 256) return;
    if (depth % 8) out[depth / 8] &= (uint8_t)(0xffu << (8 - depth % 8));
    memset(out + (depth + 7) / 8, 0, 32 - (depth + 7) / 8);
}
static int valid(const state_ref *ref) {
    uint8_t p[32];
    if (!ref || ref->depth > STATE_EMPTY_DEPTH) return 0;
    if (ref->depth == STATE_EMPTY_DEPTH) {
        static const uint8_t zero[32];
        return !memcmp(ref->prefix, zero, 32) && !memcmp(ref->hash, zero, 32);
    }
    prefix(p, ref->prefix, ref->depth);
    return !memcmp(p, ref->prefix, 32);
}
void state_empty(state_ref *root) { memset(root, 0, sizeof *root); root->depth = STATE_EMPTY_DEPTH; }
int state_ref_encode(uint8_t out[STATE_REF_BYTES], const state_ref *ref) {
    if (!out || !valid(ref)) return -1;
    out[0] = (uint8_t)(ref->depth >> 8); out[1] = (uint8_t)ref->depth;
    memcpy(out + 2, ref->prefix, 32); memcpy(out + 34, ref->hash, 32);
    return 0;
}
int state_ref_decode(state_ref *ref, const uint8_t in[STATE_REF_BYTES]) {
    if (!ref || !in) return -1;
    ref->depth = (uint16_t)((unsigned)in[0] << 8 | in[1]);
    memcpy(ref->prefix, in + 2, 32); memcpy(ref->hash, in + 34, 32);
    return valid(ref) ? 0 : -1;
}
static int digest(uint8_t out[32], const char *domain, const uint8_t *data, size_t length) {
    uint8_t input[32 + STATE_KEY_BYTES + STATE_NODE_MAX];
    size_t n = strlen(domain);
    if (n > 32 || length > sizeof input - n) return -1;
    memcpy(input, domain, n);
    if (length) memcpy(input + n, data, length);
    blake2b(out, 32, input, n + length);
    return 0;
}
int state_root(uint8_t out[32], const state_ref *root) {
    uint8_t encoded[STATE_REF_BYTES];
    if (!out || state_ref_encode(encoded, root)) return -1;
    if (root->depth == STATE_EMPTY_DEPTH) return digest(out, "CSTL-STATE1-EMPTY", NULL, 0);
    return digest(out, "CSTL-STATE1-ROOT", encoded, sizeof encoded);
}
static int children_valid(const state_ref *ref, const state_ref child[2]) {
    return ref->depth < 256 && valid(&child[0]) && valid(&child[1]) &&
        child[0].depth <= 256 && child[1].depth <= 256 &&
        child[0].depth > ref->depth && child[1].depth > ref->depth &&
        common(ref->prefix, child[0].prefix, ref->depth) == ref->depth &&
        common(ref->prefix, child[1].prefix, ref->depth) == ref->depth &&
        bit(child[0].prefix, ref->depth) == 0 && bit(child[1].prefix, ref->depth) == 1;
}
static int hash_node(state_ref *ref, const uint8_t *data, size_t length) {
    uint8_t bytes[STATE_KEY_BYTES + STATE_NODE_MAX];
    if (!valid(ref) || ref->depth > 256) return -1;
    uint8_t encoded[STATE_REF_BYTES];
    if (state_ref_encode(encoded, ref)) return -1;
    memcpy(bytes, encoded, STATE_KEY_BYTES);
    if (ref->depth == 256) {
        if (length != 32) return -1;
    } else {
        state_ref child[2];
        if (length != STATE_NODE_MAX || state_ref_decode(&child[0], data) ||
            state_ref_decode(&child[1], data + STATE_REF_BYTES) || !children_valid(ref, child)) return -1;
    }
    memcpy(bytes + STATE_KEY_BYTES, data, length);
    return digest(ref->hash, ref->depth == 256 ? "CSTL-STATE1-LEAF" : "CSTL-STATE1-BRANCH", bytes, STATE_KEY_BYTES + length);
}
static int read_node(state_storage *store, const state_ref *ref, uint8_t out[STATE_NODE_MAX], size_t *length) {
    uint8_t encoded[STATE_REF_BYTES]; state_ref checked = *ref;
    if (!store || !store->get || state_ref_encode(encoded, ref) || ref->depth > 256) return -1;
    *length = STATE_NODE_MAX;
    if (store->get(store->context, encoded, out, length) != 1 || *length > STATE_NODE_MAX ||
        hash_node(&checked, out, *length) || memcmp(checked.hash, ref->hash, 32)) return -1;
    return 0;
}
static int write_node(state_storage *store, state_ref *ref, const uint8_t *data, size_t length) {
    uint8_t encoded[STATE_REF_BYTES];
    if (!store || !store->put || hash_node(ref, data, length) || state_ref_encode(encoded, ref)) return -1;
    return store->put(store->context, encoded, data, length) ? -1 : 0;
}
static int remove_node(state_storage *store, const state_ref *ref) {
    uint8_t encoded[STATE_REF_BYTES];
    if (!store || !store->del || state_ref_encode(encoded, ref)) return -1;
    return store->del(store->context, encoded) ? -1 : 0;
}
static int branch(state_storage *store, state_ref *ref, const state_ref child[2]) {
    uint8_t data[STATE_NODE_MAX];
    if (!children_valid(ref, child) || state_ref_encode(data, &child[0]) || state_ref_encode(data + STATE_REF_BYTES, &child[1])) return -1;
    return write_node(store, ref, data, sizeof data);
}
typedef struct { state_ref ref, child[2]; unsigned direction; } path_entry;
static int change(state_storage *store, state_ref *root, const uint8_t key[32], const uint8_t *value) {
    if (!store || !root || !key || !valid(root)) return -1;
    path_entry *path = calloc(STATE_PROOF_MAX, sizeof *path);
    if (!path) return -1;
    state_ref next = *root; unsigned count = 0;
    int result = -1;
    for (;;) {
        if (next.depth == STATE_EMPTY_DEPTH) {
            if (!value) { result = 0; goto done; }
            next.depth = 256; memcpy(next.prefix, key, 32);
            if (write_node(store, &next, value, 32)) goto done;
            break;
        }
        uint8_t data[STATE_NODE_MAX]; size_t length;
        if (read_node(store, &next, data, &length)) goto done;
        unsigned shared = common(key, next.prefix, next.depth);
        if (shared < next.depth) {
            if (!value) { result = 0; goto done; }
            state_ref leaf = {.depth = 256}, child[2]; memcpy(leaf.prefix, key, 32);
            if (write_node(store, &leaf, value, 32)) goto done;
            unsigned direction = bit(key, shared);
            child[direction] = leaf; child[1 - direction] = next;
            memset(&next, 0, sizeof next); next.depth = (uint16_t)shared; prefix(next.prefix, key, shared);
            if (branch(store, &next, child)) goto done;
            break;
        }
        if (next.depth == 256) {
            if (value) {
                if (!memcmp(value, data, 32)) { result = 0; goto done; }
                if (write_node(store, &next, value, 32)) goto done;
            } else {
                if (remove_node(store, &next)) goto done;
                if (!count) state_empty(&next);
                else {
                    path_entry *p = &path[--count];
                    next = p->child[1 - p->direction];
                    if (remove_node(store, &p->ref)) goto done;
                }
            }
            break;
        }
        if (count == STATE_PROOF_MAX) goto done;
        path_entry *p = &path[count++]; p->ref = next; p->direction = bit(key, next.depth);
        if (state_ref_decode(&p->child[0], data) || state_ref_decode(&p->child[1], data + STATE_REF_BYTES)) goto done;
        next = p->child[p->direction];
    }
    while (count) {
        path_entry *p = &path[--count];
        p->child[p->direction] = next;
        if (branch(store, &p->ref, p->child)) goto done;
        next = p->ref;
    }
    *root = next; result = 0;
done:
    free(path); return result;
}
int state_set(state_storage *store, state_ref *root, const uint8_t key[32], const uint8_t value[32]) {
    return value ? change(store, root, key, value) : -1;
}
int state_delete(state_storage *store, state_ref *root, const uint8_t key[32]) { return change(store, root, key, NULL); }
int state_get(state_storage *store, const state_ref *root, const uint8_t key[32], uint8_t value[32], state_proof *proof) {
    if (!root || !key || !valid(root)) return -1;
    state_ref next = *root; unsigned count = 0;
    if (proof) memset(proof, 0, sizeof *proof);
    for (;;) {
        if (proof) { proof->terminal = next; proof->count = (uint16_t)count; }
        if (next.depth == STATE_EMPTY_DEPTH) return count ? -1 : 0;
        uint8_t data[STATE_NODE_MAX]; size_t length;
        if (read_node(store, &next, data, &length)) return -1;
        if (common(key, next.prefix, next.depth) < next.depth) return 0;
        if (next.depth == 256) {
            if (value) memcpy(value, data, 32);
            if (proof) memcpy(proof->value, data, 32);
            return 1;
        }
        if (count == STATE_PROOF_MAX) return -1;
        state_ref child[2]; unsigned direction = bit(key, next.depth);
        if (state_ref_decode(&child[0], data) || state_ref_decode(&child[1], data + STATE_REF_BYTES)) return -1;
        if (proof) proof->steps[count] = (state_step){next.depth, child[1 - direction]};
        count++; next = child[direction];
    }
}
static int proof_shape(const state_proof *proof) {
    if (!proof || proof->count > STATE_PROOF_MAX || !valid(&proof->terminal)) return 0;
    if (proof->terminal.depth == STATE_EMPTY_DEPTH && proof->count) return 0;
    static const uint8_t zero[32];
    if (proof->terminal.depth != 256 && memcmp(proof->value, zero, 32)) return 0;
    for (unsigned i = 0; i < proof->count; i++) {
        if (proof->steps[i].depth >= 256 || !valid(&proof->steps[i].sibling) ||
            proof->steps[i].sibling.depth > 256 || proof->steps[i].sibling.depth <= proof->steps[i].depth ||
            proof->steps[i].depth >= proof->terminal.depth ||
            (i && proof->steps[i - 1].depth >= proof->steps[i].depth)) return 0;
    }
    return 1;
}
int state_verify(const uint8_t expected[32], const uint8_t key[32], const state_proof *proof, uint8_t value[32]) {
    if (!expected || !key || !proof_shape(proof)) return -1;
    state_ref next = proof->terminal;
    int found = next.depth == 256 && !memcmp(next.prefix, key, 32);
    if (found) {
        state_ref leaf = next;
        if (hash_node(&leaf, proof->value, 32) || memcmp(leaf.hash, next.hash, 32)) return -1;
    } else {
        static const uint8_t zero[32];
        if (memcmp(proof->value, zero, 32) || (next.depth <= 256 && common(key, next.prefix, next.depth) == next.depth)) return -1;
    }
    for (unsigned i = proof->count; i; i--) {
        const state_step *step = &proof->steps[i - 1];
        state_ref parent = {.depth = step->depth}, child[2]; unsigned direction = bit(key, step->depth);
        prefix(parent.prefix, key, parent.depth);
        child[direction] = next; child[1 - direction] = step->sibling;
        uint8_t data[STATE_NODE_MAX];
        if (!children_valid(&parent, child) || state_ref_encode(data, &child[0]) ||
            state_ref_encode(data + STATE_REF_BYTES, &child[1]) || hash_node(&parent, data, sizeof data)) return -1;
        next = parent;
    }
    uint8_t root[32];
    if (state_root(root, &next) || memcmp(root, expected, 32)) return -1;
    if (found && value) memcpy(value, proof->value, 32);
    return found;
}
size_t state_proof_encode(uint8_t *out, size_t capacity, const state_proof *proof) {
    if (!proof_shape(proof)) return 0;
    size_t length = 4 + STATE_REF_BYTES + 32 + 2 + (size_t)proof->count * (2 + STATE_REF_BYTES);
    if (!out || capacity < length) return 0;
    memcpy(out, "STP1", 4); if (state_ref_encode(out + 4, &proof->terminal)) return 0;
    memcpy(out + 4 + STATE_REF_BYTES, proof->value, 32);
    out[102] = (uint8_t)(proof->count >> 8); out[103] = (uint8_t)proof->count;
    for (unsigned i = 0; i < proof->count; i++) {
        uint8_t *p = out + 104 + i * 68;
        p[0] = (uint8_t)(proof->steps[i].depth >> 8); p[1] = (uint8_t)proof->steps[i].depth;
        if (state_ref_encode(p + 2, &proof->steps[i].sibling)) return 0;
    }
    return length;
}
int state_proof_decode(state_proof *proof, const uint8_t *in, size_t length) {
    if (!proof || !in || length < 104 || memcmp(in, "STP1", 4)) return -1;
    unsigned count = (unsigned)in[102] << 8 | in[103];
    if (count > STATE_PROOF_MAX || length != 104 + (size_t)count * 68) return -1;
    memset(proof, 0, sizeof *proof); proof->count = (uint16_t)count;
    if (state_ref_decode(&proof->terminal, in + 4)) return -1;
    memcpy(proof->value, in + 70, 32);
    for (unsigned i = 0; i < count; i++) {
        const uint8_t *p = in + 104 + i * 68;
        proof->steps[i].depth = (uint16_t)((unsigned)p[0] << 8 | p[1]);
        if (state_ref_decode(&proof->steps[i].sibling, p + 2)) return -1;
    }
    return proof_shape(proof) ? 0 : -1;
}
