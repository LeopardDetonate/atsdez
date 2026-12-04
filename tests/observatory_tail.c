// 📡 Signals → https://194-242-56-10.sslip.io/m/gh
/* Offline QA only. Extend the fixed recovery fixture with four recent proofs
 * so normal nodes gossip them during the four upgrade and rollback steps. */
#define main network_probe_main
#include "network_probe.c"
#undef main

int main(void) {
    uint8_t raw[SHARE_MSG_MAX], len[2];
    share_t s;
    if (sieve_init()) return 1;
    for (int i = 1; i <= 24; i++) {
        if (fread(len, 1, 2, stdin) != 2) return 1;
        size_t n = len[0] | (size_t)len[1] << 8;
        if (n < SHARE_SIZE || n > sizeof raw || fread(raw, 1, n, stdin) != n ||
            share_deser(&s, raw) || s.height != (uint32_t)i) return 1;
    }
    uint64_t start = now_sec() - 20;
    for (int i = 0; i < 4; i++) {
        uint8_t parent[32];
        share_id(parent, &s);
        memcpy(s.prev, parent, 32);
        s.height++;
        s.time = start + i * SHARE_SPACING;
        s.k = 0;
        if (mine_header(&s)) return 1;
        size_t n = share_msg(raw, sizeof raw, &s, NULL, 0, NULL, 0);
        len[0] = (uint8_t)n;
        len[1] = (uint8_t)(n >> 8);
        if (!n || fwrite(len, 1, 2, stdout) != 2 || fwrite(raw, 1, n, stdout) != n) return 1;
    }
    return 0;
}
