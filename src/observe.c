// 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
#include "observe.h"
#if defined(CONSTELLA_OBSERVE) && CONSTELLA_OBSERVE
#include "share.h"
#include "tx.h"
#include "util.h"
#include <errno.h>
#include <fcntl.h>
#include <stddef.h>
#include <stdlib.h>
#include <string.h>
#include <sys/random.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/un.h>
#include <unistd.h>

static int obs_fd = -1, requested;
static struct sockaddr_un destination;
static uint8_t node_id[32], genesis_id[32], chain_id[8], boot[16];
static uint64_t sequence, losses, retry_at, rate_at, hello_at;
static unsigned rate;

static void put64(uint8_t *p, uint64_t v) { for (unsigned i = 0; i < 8; i++) p[i] = (uint8_t)(v >> (8*i)); }
static void put32(uint8_t *p, uint32_t v) { for (unsigned i = 0; i < 4; i++) p[i] = (uint8_t)(v >> (8*i)); }
static void put16(uint8_t *p, uint16_t v) { p[0] = (uint8_t)v; p[1] = (uint8_t)(v >> 8); }
int observe_enabled(void) { return requested; }
void observe_lost(void) { if (losses != UINT64_MAX) losses++; }

/* The immediate directory and socket must be owned and private. No path,
 * address, key or filesystem error is included in the observation records. */
static int safe_destination(void) {
    char parent[sizeof destination.sun_path];
    memcpy(parent, destination.sun_path, sizeof parent);
    char *slash = strrchr(parent, '/');
    if (!slash || slash == parent) return 0;
    *slash = 0;
    struct stat dir, sock;
    return !lstat(parent, &dir) && S_ISDIR(dir.st_mode) && dir.st_uid == geteuid() &&
        !(dir.st_mode & 0077) && !lstat(destination.sun_path, &sock) &&
        S_ISSOCK(sock.st_mode) && sock.st_uid == geteuid() && !(sock.st_mode & 0077);
}

void observe_stop(void) {
    if (obs_fd >= 0) close(obs_fd);
    obs_fd = -1; requested = 0;
    memset(&destination, 0, sizeof destination);
}

void observe_tick(void) {
    if (!requested) return;
    if (obs_fd >= 0) {
        if (now_ns() >= hello_at) {
            hello_at = now_ns() + 5000000000ULL;
            observe_event(OBS_SELF, 0, NULL, NULL, 0, 0, 0, OBS_RTT_UNKNOWN);
        }
        return;
    }
    if (now_ns() < retry_at) return;
    retry_at = now_ns() + 5000000000ULL;
    if (!safe_destination()) return;
    int fd = socket(AF_UNIX, SOCK_DGRAM | SOCK_NONBLOCK | SOCK_CLOEXEC, 0);
    if (fd < 0) return;
    if (connect(fd, (struct sockaddr *)&destination, sizeof destination)) { close(fd); return; }
    obs_fd = fd;
    hello_at = now_ns() + 5000000000ULL;
    observe_event(OBS_SELF, 0, NULL, NULL, 0, 0, 0, OBS_RTT_UNKNOWN);
}

void observe_start(const uint8_t node[32]) {
    observe_stop();
    const char *path = getenv("CONSTELLA_OBSERVE_SOCKET");
    if (!path || !*path) return;
    if (path[0] != '/' || strlen(path) >= sizeof destination.sun_path) {
        log_msg("observatory: disabled; use an absolute private Unix socket path"); return;
    }
    if (getrandom(boot, sizeof boot, 0) != sizeof boot) {
        log_msg("observatory: disabled; boot identity unavailable"); return;
    }
    memcpy(node_id, node, 32);
    share_t g = {0};
    g.version = SHARE_VERSION; g.rsv = NETWORK_MARKER; g.time = GENESIS_TIME; g.bits = GENESIS_BITS;
    share_id(genesis_id, &g); tx_chain_id(chain_id);
    destination.sun_family = AF_UNIX;
    memcpy(destination.sun_path, path, strlen(path) + 1);
    sequence = losses = retry_at = rate_at = hello_at = 0; rate = 0; requested = 1;
    observe_tick();
}

void observe_event(unsigned kind, uint64_t session, const uint8_t peer[32],
    const uint8_t proof[32], uint32_t height, unsigned flags, uint16_t code, uint32_t rtt) {
    if (!requested) return;
    if (sequence == UINT64_MAX) { observe_stop(); return; }
    sequence++;
    uint64_t mono = now_ns(), second = mono / 1000000000ULL;
    if (second != rate_at) { rate_at = second; rate = 0; }
    if (obs_fd < 0 || rate >= 256) { observe_lost(); return; }
    rate++;
    uint8_t out[OBS_SIZE] = {0};
    memcpy(out, "CSTLOBS1", 8); memcpy(out+8, chain_id, 8); memcpy(out+16, genesis_id, 32);
    memcpy(out+48, boot, 16); put64(out+64, sequence); put64(out+72, mono);
    put64(out+80, (uint64_t)now_sec()); out[88] = (uint8_t)kind; out[89] = (uint8_t)flags;
    put32(out+92, height); put64(out+96, session); memcpy(out+104, node_id, 32);
    if (peer) memcpy(out+136, peer, 32);
    if (proof) memcpy(out+168, proof, 32);
    put64(out+200, losses); put32(out+208, rtt); put16(out+212, code);
    ssize_t sent = send(obs_fd, out, sizeof out, MSG_DONTWAIT | MSG_NOSIGNAL);
    if (sent == sizeof out) return;
    observe_lost();
    if (sent < 0 && (errno == ECONNREFUSED || errno == ENOENT || errno == ENOTCONN)) {
        close(obs_fd); obs_fd = -1; retry_at = mono + 5000000000ULL;
    }
}
#endif
