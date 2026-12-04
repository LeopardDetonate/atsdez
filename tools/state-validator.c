/* Offline development validator. New destinations only; no networking, node
 * identities, wallet loading, mining, publication or live-directory migration. */
#include "chain.h"
#include "cold_store.h"
#include "ledger.h"
#include "recovery.h"
#include "state_snapshot.h"
#include "tx.h"
#include "util.h"
#include <errno.h>
#include <fcntl.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

static volatile sig_atomic_t stopped;
static int directory(const char *path);
static void stop(int signal_number) {
    (void)signal_number;
    stopped = 1;
}
static int interrupted(void) { return stopped; }
static int number(const char *s, uint64_t *n) {
    char *end;
    errno = 0;
    if (!s || !*s || *s == '-')
        return -1;
    unsigned long long v = strtoull(s, &end, 10);
    if (errno || *end || !v || v > INT64_MAX)
        return -1;
    *n = v;
    return 0;
}
static int verification_marker(const char *path, const state_snapshot_info *info, int create, int status) {
    int dir = directory(path);
    if (dir < 0)
        return -1;
    uint8_t expected[73], record[73];
    memcpy(expected, "CSTLSV01", 8);
    memcpy(expected + 8, info->commitment, 32);
    memcpy(expected + 40, info->file_hash, 32);
    expected[72] = 1;
    if (create) {
        struct stat st;
        if (!fstatat(dir, "state.lmdb", &st, AT_SYMLINK_NOFOLLOW) || errno != ENOENT) {
            close(dir);
            return -1;
        }
    }
    int fd = openat(dir, "verification.marker",
                    O_RDWR | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK | (create ? (O_CREAT | O_EXCL) : 0), 0600);
    if (fd < 0) {
        close(dir);
        return -1;
    }
    int result = -1;
    struct stat st;
    if (create) {
        if (write(fd, expected, sizeof expected) != (ssize_t)sizeof expected || fsync(fd) || fsync(dir))
            goto done;
        memcpy(record, expected, sizeof record);
    } else if (fstat(fd, &st) || !S_ISREG(st.st_mode) || st.st_uid != geteuid() || (st.st_mode & 0077) ||
               st.st_size != sizeof record || pread(fd, record, sizeof record, 0) != (ssize_t)sizeof record ||
               memcmp(record, expected, 72))
        goto done;
    if (status) {
        record[72] = (uint8_t)status;
        if (pwrite(fd, record + 72, 1, 72) != 1 || fsync(fd))
            goto done;
    }
    result = record[72];
done:
    close(fd);
    close(dir);
    return result;
}
static int verification_ready(const char *path) {
    int dir = directory(path);
    if (dir < 0)
        return 0;
    int fd = openat(dir, "verification.marker", O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK);
    int saved = errno;
    close(dir);
    if (fd < 0)
        return saved == ENOENT;
    uint8_t record[73];
    struct stat st;
    int ready = !fstat(fd, &st) && S_ISREG(st.st_mode) && st.st_size == sizeof record &&
                st.st_uid == geteuid() && !(st.st_mode & 0077) &&
                read(fd, record, sizeof record) == (ssize_t)sizeof record && !memcmp(record, "CSTLSV01", 8) &&
                record[72] == 2;
    close(fd);
    return ready;
}
static void marker(uint8_t out[48]) {
    share_t genesis = {
        .version = SHARE_VERSION, .rsv = NETWORK_MARKER, .time = GENESIS_TIME, .bits = GENESIS_BITS};
    memcpy(out, "CSTLSD01", 8);
    tx_chain_id(out + 8);
    share_id(out + 16, &genesis);
}
static int directory(const char *path) {
    int fd = open(path, O_RDONLY | O_DIRECTORY | O_CLOEXEC | O_NOFOLLOW);
    struct stat st;
    if (fd < 0)
        return -1;
    if (fstat(fd, &st) || st.st_uid != geteuid() || (st.st_mode & 0077)) {
        close(fd);
        return -1;
    }
    const char *private_files[] = {"wallet.key", "node.key", "peers.dat"};
    for (unsigned i = 0; i < sizeof private_files / sizeof *private_files; i++) {
        if (!fstatat(fd, private_files[i], &st, AT_SYMLINK_NOFOLLOW) || errno != ENOENT) {
            close(fd);
            return -1;
        }
    }
    return fd;
}
static int initialize(const char *source, const char *destination) {
    int from = open(source, O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK);
    struct stat st;
    if (from < 0)
        return -1;
    if (fstat(from, &st) || !S_ISREG(st.st_mode) || mkdir(destination, 0700)) {
        close(from);
        return -1;
    }
    int dir = directory(destination);
    if (dir < 0) {
        close(from);
        return -1;
    }
    int to = openat(dir, CHAIN_FILE, O_WRONLY | O_CREAT | O_EXCL | O_CLOEXEC | O_NOFOLLOW, 0600);
    if (to < 0) {
        close(dir);
        close(from);
        return -1;
    }
    uint8_t buffer[65536];
    int result = 0;
    while (!stopped) {
        ssize_t n = read(from, buffer, sizeof buffer);
        if (!n)
            break;
        if (n < 0) {
            if (errno == EINTR)
                continue;
            result = -1;
            break;
        }
        ssize_t used = 0;
        while (used < n) {
            ssize_t wrote = write(to, buffer + used, (size_t)(n - used));
            if (wrote < 0 && errno == EINTR)
                continue;
            if (wrote <= 0) {
                result = -1;
                break;
            }
            used += wrote;
        }
        if (result)
            break;
    }
    if (stopped || fsync(to))
        result = -1;
    if (close(to))
        result = -1;
    if (close(from))
        result = -1;
    if (!result) {
        to = openat(dir, "development.marker", O_WRONLY | O_CREAT | O_EXCL | O_CLOEXEC | O_NOFOLLOW, 0600);
        uint8_t bytes[48];
        marker(bytes);
        if (to < 0)
            result = -1;
        else {
            if (write(to, bytes, sizeof bytes) != sizeof bytes || fsync(to))
                result = -1;
            if (close(to))
                result = -1;
        }
    }
    if (fsync(dir))
        result = -1;
    close(dir);
    return result;
}
static int verify_directory(const char *data) {
    int dir = directory(data);
    if (dir < 0)
        return -1;
    int fd = openat(dir, "development.marker", O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK);
    uint8_t expected[48], actual[48];
    marker(expected);
    struct stat st;
    int result = -1;
    if (fd >= 0 && !fstat(fd, &st) && S_ISREG(st.st_mode) && st.st_uid == geteuid() && !(st.st_mode & 0077) &&
        st.st_size == sizeof actual && read(fd, actual, sizeof actual) == sizeof actual &&
        !memcmp(actual, expected, sizeof actual))
        result = 0;
    if (fd >= 0)
        close(fd);
    if (!result && mkdirat(dir, "ledger", 0700) && errno != EEXIST)
        result = -1;
    if (!result) {
        fd = openat(dir, "ledger", O_RDONLY | O_DIRECTORY | O_CLOEXEC | O_NOFOLLOW);
        if (fd < 0)
            result = -1;
        else {
            if (fstat(fd, &st) || st.st_uid != geteuid() || (st.st_mode & 0077))
                result = -1;
            close(fd);
        }
    }
    close(dir);
    return result;
}
int main(int argc, char **argv) {
    int init = argc == 4 && !strcmp(argv[1], "init");
    int run = (argc == 3 || (argc == 5 && !strcmp(argv[3], "--account"))) && !strcmp(argv[1], "run");
    int snapshot = argc == 5 && !strcmp(argv[1], "snapshot-export");
    int check = argc == 5 && !strcmp(argv[1], "snapshot-check");
    int verify = argc == 7 && !strcmp(argv[1], "verify-snapshot");
    int resume = argc == 6 && !strcmp(argv[1], "verify-resume");
    int prune = argc >= 8 && argc <= 10 && !strcmp(argv[1], "prune");
    if (!init && !run && !snapshot && !check && !verify && !resume && !prune) {
        fprintf(stderr,
                "Usage: %s init RAW_HISTORY NEW_DIR | run DIR [--account ADDRESS]\n snapshot-export DIR "
                "NEW_FILE MAX_BYTES\n snapshot-check FILE MAX_BYTES MAX_ACCOUNTS\n verify-snapshot FILE "
                "RAW_HISTORY NEW_DIR MAX_BYTES MAX_ACCOUNTS\n verify-resume FILE DIR MAX_BYTES "
                "MAX_ACCOUNTS\n prune DIR BEFORE_HEIGHT ARCHIVE_A ARCHIVE_B SNAPSHOT MAX_BYTES "
                "[--qa-same-filesystem] [--drop-fixture-copy]\n",
                argv[0]);
        return 2;
    }
    uint8_t address[32];
    if (run && argc == 5 && hex_dec(address, sizeof address, argv[4]))
        return 2;
    struct sigaction action = {.sa_handler = stop};
    sigemptyset(&action.sa_mask);
    sigaction(SIGINT, &action, NULL);
    sigaction(SIGTERM, &action, NULL);
    chain_set_interrupt(interrupted);
    uint64_t budget = 0, account_budget = 0, before = 0;
    int qa = 0, drop = 0;
    state_snapshot_info candidate = {0};
    if (check || verify || resume) {
        int at = check ? 3 : verify ? 5 : 4;
        if (number(argv[at], &budget) || number(argv[at + 1], &account_budget) ||
            state_snapshot_check(argv[2], &candidate, budget, account_budget))
            return 1;
    }
    if (check) {
        char root[65], commitment[65];
        hex_enc(root, candidate.checkpoint.map_root, 32);
        hex_enc(commitment, candidate.commitment, 32);
        printf("{\"status\":\"assumed\",\"serving\":false,\"height\":%llu,\"accounts\":%llu,\"map_root\":\"%"
               "s\",\"checkpoint\":\"%s\"}\n",
               (unsigned long long)candidate.checkpoint.height,
               (unsigned long long)candidate.checkpoint.accounts, root, commitment);
        return 0;
    }
    if (snapshot && number(argv[4], &budget))
        return 2;
    if (prune) {
        if (number(argv[3], &before) || before > UINT32_MAX || number(argv[7], &budget))
            return 2;
        for (int i = 8; i < argc; i++) {
            if (!strcmp(argv[i], "--qa-same-filesystem"))
                qa = 1;
            else if (!strcmp(argv[i], "--drop-fixture-copy"))
                drop = 1;
            else
                return 2;
        }
    }
    const char *data = init ? argv[3] : verify ? argv[4] : resume ? argv[3] : argv[2];
    if (((init || verify) && initialize(argv[verify ? 3 : 2], data)) || verify_directory(data)) {
        fprintf(stderr, "Refused: use a new private development directory and matching network marker; "
                        "preserve any partial destination.\n");
        return 1;
    }
    if (verify || resume) {
        int status = verification_marker(data, &candidate, verify, 0);
        if (status < 0 || status == 3)
            return 1;
        if (status == 2) {
            puts("{\"status\":\"verified\",\"basis\":\"saved-independent-genesis-replay\"}");
            return 0;
        }
        chain_import_target(candidate.checkpoint.tip);
    } else if (!verification_ready(data)) {
        fprintf(stderr, "Snapshot verification is pending or failed; ordinary use is held.\n");
        return 1;
    }
    char path[4096];
    int n = snprintf(path, sizeof path, "%s/ledger", data);
    if (n < 0 || (size_t)n >= sizeof path || setenv("CONSTELLA_REINDEX", "1", 1) || chain_init(data, NULL))
        return 1;
    ledger_t ledger = {0};
    int result = 1;
    if (ledger_disk_open(&ledger, path, (size_t)2 * 1024 * 1024 * 1024) || ledger_sync(&ledger))
        goto done;
    entry_t tip;
    uint8_t root[32], commitment[32];
    uint64_t accounts;
    if (chain_header(ledger_tip(&ledger), &tip) || ledger_disk_root(&ledger, root, commitment, &accounts))
        goto done;
    if (verify || resume) {
        if (tip.height != candidate.checkpoint.height || tip.work != candidate.work ||
            accounts != candidate.checkpoint.accounts || memcmp(tip.id, candidate.checkpoint.tip, 32) ||
            memcmp(root, candidate.checkpoint.map_root, 32) || memcmp(commitment, candidate.commitment, 32)) {
            verification_marker(data, &candidate, 0, 3);
            fprintf(stderr, "Independent genesis replay differs from snapshot; serving remains held.\n");
            goto done;
        }
        if (verification_marker(data, &candidate, 0, 2) != 2)
            goto done;
    }
    if (snapshot && ledger_snapshot_export(&ledger, argv[3], budget))
        goto done;
    if (prune) {
        if (ledger_archive_before(&ledger, (uint32_t)before, argv[4], argv[5], qa, budget, argv[6]))
            goto done;
        if (drop) {
            int dir = directory(data);
            if (dir < 0)
                goto done;
            if (unlinkat(dir, CHAIN_FILE, 0) && errno != ENOENT) {
                close(dir);
                goto done;
            }
            if (fsync(dir)) {
                close(dir);
                goto done;
            }
            close(dir);
        }
    }
    acct_t account = {0};
    int found = 0;
    if (run && argc == 5) {
        found = ledger_read_account(&ledger, address, &account);
        if (found < 0)
            goto done;
    }
    char root_hex[65], commitment_hex[65], tip_hex[65], network_hex[17];
    uint8_t tag[8];
    hex_enc(root_hex, root, 32);
    hex_enc(commitment_hex, commitment, 32);
    hex_enc(tip_hex, tip.id, 32);
    tx_chain_id(tag);
    hex_enc(network_hex, tag, 8);
    printf("{\"mode\":\"offline-development\",\"network\":\"%s\",\"height\":%u,\"tip\":\"%s\",\"accounts\":%"
           "llu,\"map_root\":\"%s\",\"checkpoint\":\"%s\",\"blocks\":%u,\"txs\":%llu,\"escrow\":%llu,"
           "\"science_paid\":%llu,\"science_claims\":%u",
           network_hex, tip.height, tip_hex, (unsigned long long)accounts, root_hex, commitment_hex,
           ledger.blocks, (unsigned long long)ledger.txs, (unsigned long long)ledger.escrow,
           (unsigned long long)ledger.sci_paid, ledger.sci_claims);
    if (run && argc == 5)
        printf(",\"account\":{\"found\":%s,\"balance\":%llu,\"nonce\":%llu,\"shares\":%u}",
               found ? "true" : "false", (unsigned long long)account.amt, (unsigned long long)account.nonce,
               account.shares);
    if (verify || resume)
        printf(",\"status\":\"verified\",\"basis\":\"independent-genesis-replay\"");
    if (prune)
        printf(",\"pruned_before\":%llu,\"fixture_copy_removed\":%s", (unsigned long long)before,
               drop ? "true" : "false");
    puts("}");
    result = 0;
done:
    ledger_free(&ledger);
    recovery_close();
    if (result)
        fprintf(stderr, "Offline development validation failed; preserve source and destination.\n");
    return result;
}
