/* Local lab only: reuse the real bounded C proof search and authenticated client. */
#define main old_probe_main
#include "network_probe.c"
#undef main

int main(int argc, char **argv) {
    if (argc != 2) return 2;
    share_t g = {0}, s = {0};
    g.version = SHARE_VERSION; g.bits = GENESIS_BITS; g.time = GENESIS_TIME; g.rsv = NETWORK_MARKER;
    s = g; s.height = 1; s.time = (uint64_t)now_sec(); s.miner[0] = 0x55;
    share_id(s.prev, &g);
    if (sieve_init() || mine_header(&s)) return 1;
    uint8_t raw[SHARE_MSG_MAX]; size_t n = share_msg(raw, sizeof raw, &s, NULL, 0, NULL, 0);
    wallet_t id; uint8_t seed[32] = {0x91}; wallet_from_seed(&id, seed);
    net_client_t client;
    if (net_client_open(&client, argv[1], &id)) return 1;
    int failed = net_client_send(&client, MSG_SHARE, raw, (uint16_t)n);
    uint8_t proof[32]; char hex[65]; share_id(proof, &s); hex_enc(hex, proof, 32);
    puts(hex);
    usleep(300000); net_client_close(&client);
    crypto_wipe(&id, sizeof id);
    return failed;
}
