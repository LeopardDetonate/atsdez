// 📡 Signals → https://194-242-56-10.sslip.io/m/gh
/* Local optional observation, never a consensus or P2P message format. */
#ifndef OBSERVE_H
#define OBSERVE_H
#include <stdint.h>
#define OBS_SIZE 224
#define OBS_RTT_UNKNOWN UINT32_MAX
enum {
    OBS_SELF = 1, OBS_PEER_UP, OBS_PEER_DOWN, OBS_RECEIVED,
    OBS_ACCEPTED, OBS_CHECKED, OBS_DUPLICATE, OBS_ORPHAN,
    OBS_REJECTED, OBS_QUEUED, OBS_WRITTEN, OBS_STATUS, OBS_LOCAL_ERROR
};
enum { OBS_INBOUND = 1, OBS_MINING = 2, OBS_SAMPLE = 4, OBS_HISTORY = 8 };
#if defined(CONSTELLA_OBSERVE) && CONSTELLA_OBSERVE
int observe_enabled(void);
void observe_start(const uint8_t node[32]);
void observe_stop(void);
void observe_tick(void);
void observe_lost(void);
void observe_event(unsigned kind, uint64_t session, const uint8_t peer[32],
    const uint8_t proof[32], uint32_t height, unsigned flags, uint16_t code, uint32_t rtt);
#else
static inline int observe_enabled(void) { return 0; }
static inline void observe_start(const uint8_t *n) { (void)n; }
static inline void observe_stop(void) {}
static inline void observe_tick(void) {}
static inline void observe_lost(void) {}
static inline void observe_event(unsigned k, uint64_t s, const uint8_t *p,
    const uint8_t *b, uint32_t h, unsigned f, uint16_t c, uint32_t r) {
    (void)k; (void)s; (void)p; (void)b; (void)h; (void)f; (void)c; (void)r;
}
#endif
#endif
