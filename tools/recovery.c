/* Offline v5 history export/reindex. No wallet, mining or network activity.
 * Reindex ALWAYS requires a new directory; export never overwrites a file. */
#include "chain.h"
#include "ledger.h"
#include "params.h"
#include "recovery.h"
#include <errno.h>
#include <fcntl.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

static volatile sig_atomic_t stopped;
static void stop(int signal_number) { (void)signal_number; stopped = 1; }
static int interrupted(void) { return stopped; }
static int sync_directory(const char *path) {
    int fd = open(path, O_RDONLY | O_DIRECTORY | O_CLOEXEC | O_NOFOLLOW);
    if (fd < 0) return -1;
    int result = fsync(fd); close(fd); return result;
}
static int copy_source(const char *input, const char *directory) {
    int from = open(input, O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK);
    struct stat stat;
    if (from < 0) return -1;
    if (fstat(from, &stat) || !S_ISREG(stat.st_mode) || mkdir(directory, 0700)) { close(from); return -1; }
    int dir = open(directory, O_RDONLY | O_DIRECTORY | O_CLOEXEC | O_NOFOLLOW);
    if (dir < 0) { close(from); return -1; }
    int to = openat(dir, CHAIN_FILE, O_WRONLY | O_CREAT | O_EXCL | O_CLOEXEC | O_NOFOLLOW, 0600);
    if (to < 0) { close(dir); close(from); return -1; }
    uint8_t buffer[65536]; int result = 0;
    while (!stopped) {
        ssize_t n = read(from, buffer, sizeof buffer);
        if (!n) break;
        if (n < 0) { if (errno == EINTR) continue; result = -1; break; }
        ssize_t off = 0;
        while (off < n) {
            ssize_t written = write(to, buffer + off, (size_t)(n - off));
            if (written < 0 && errno == EINTR) continue;
            if (written <= 0) { result = -1; break; }
            off += written;
        }
        if (result) break;
    }
    if (stopped || fsync(to) || fsync(dir)) result = -1;
    if (close(to)) result = -1;
    close(dir); close(from);
    return result;
}
static int export_history(const char *directory, const char *output) {
    /* An offline export must not initiate an implicit migration of its source. */
    unsetenv("CONSTELLA_REINDEX");
    if (chain_init(directory, NULL)) return -1;
    int fd = open(output, O_WRONLY | O_CREAT | O_EXCL | O_CLOEXEC | O_NOFOLLOW, 0600);
    if (fd < 0) return -1;
    FILE *stream = fdopen(fd, "wb");
    if (!stream) { close(fd); return -1; }
    int result = 0;
    for (int i = 1; i < chain_count(); i++) {
        uint8_t raw[SHARE_MSG_MAX], header[2];
        size_t n = chain_msg(i, raw, sizeof raw);
        if (stopped || !n) { result = -1; break; }
        header[0] = (uint8_t)n; header[1] = (uint8_t)(n >> 8);
        if (fwrite(header, 1, sizeof header, stream) != sizeof header || fwrite(raw, 1, n, stream) != n) { result = -1; break; }
    }
    if (fflush(stream) || fsync(fd)) result = -1;
    if (fclose(stream)) result = -1;
    /* Sync the destination directory too; successful return includes the name. */
    char *parent = strdup(output);
    if (!parent) return -1;
    char *slash = strrchr(parent, '/');
    if (slash) { if (slash == parent) slash[1] = 0; else *slash = 0; }
    if (sync_directory(slash ? parent : ".")) result = -1;
    free(parent);
    return result;
}
int main(int argc, char **argv) {
    if (argc != 4 || (strcmp(argv[1], "export") && strcmp(argv[1], "reindex"))) {
        fprintf(stderr, "Usage: %s export STOPPED_DATA_DIR NEW_RAW_FILE\n       %s reindex RAW_FILE NEW_DATA_DIR\n", argv[0], argv[0]);
        return 2;
    }
    struct sigaction action = {.sa_handler = stop};
    sigemptyset(&action.sa_mask); sigaction(SIGTERM, &action, NULL); sigaction(SIGINT, &action, NULL);
    chain_set_interrupt(interrupted);
    int result;
    if (!strcmp(argv[1], "export")) result = export_history(argv[2], argv[3]);
    else {
        result = copy_source(argv[2], argv[3]);
        if (!result) {
            if (setenv("CONSTELLA_REINDEX", "1", 1)) result = -1;
            else result = chain_init(argv[3], NULL);
            if (!result) { ledger_t ledger = {0}; result = ledger_sync(&ledger); ledger_free(&ledger); }
        }
    }
    recovery_close();
    if (result) fprintf(stderr, "Recovery operation failed%s; preserve the source and inspect the destination before retrying.\n", stopped ? " (interrupted)" : "");
    return result ? 1 : 0;
}
