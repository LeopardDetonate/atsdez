/* Disposable local LMDB fault tests; no live history, wallet or network. */
#include "recovery.h"
#include <assert.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/wait.h>
#include <unistd.h>

static void wait_success(pid_t pid) {
    int status;
    assert(pid > 0 && waitpid(pid, &status, 0) == pid);
    assert(WIFEXITED(status) && WEXITSTATUS(status) == 0);
}

static void clean(const char *dir) {
    char path[256];
    const char *files[] = {"data.mdb", "lock.mdb", "node.lock"};
    for (unsigned i = 0; i < sizeof files / sizeof *files; i++) {
        snprintf(path, sizeof path, "%s/state.lmdb/%s", dir, files[i]);
        unlink(path);
    }
    snprintf(path, sizeof path, "%s/state.lmdb", dir);
    assert(!rmdir(path));
    assert(!rmdir(dir));
}

int main(int argc, char **argv) {
    if (argc == 3 && !strcmp(argv[1], "--try-locked")) {
        return recovery_open(argv[2]) == 0;
    }
    char dir[] = "/tmp/constella-recovery-store-XXXXXX";
    assert(mkdtemp(dir));
    assert(!setenv("CONSTELLA_DB_MAP_MB", "64", 1));
    assert(!recovery_open(dir));
    assert(!recovery_begin());
    assert(!recovery_put(REC_META, "test", 4, "committed", 9, 1));
    assert(!recovery_commit());
    pid_t child = fork();
    if (!child) {
        execl(argv[0], argv[0], "--try-locked", dir, (char *)NULL);
        _exit(99);
    }
    wait_success(child);
    recovery_close();
    child = fork();
    if (!child) {
        assert(!recovery_open(dir));
        assert(!recovery_begin());
        assert(!recovery_put(REC_META, "test", 4, "uncommitted", 11, 0));
        assert(!recovery_put(REC_ENTRIES, "new", 3, "not-durable", 11, 1));
        _exit(0); /* Simulate process loss before transaction commit. */
    }
    wait_success(child);
    assert(!recovery_open(dir));
    char buffer[32]; size_t n = sizeof buffer;
    assert(recovery_get(REC_META, "test", 4, buffer, &n) == 1 && n == 9 && !memcmp(buffer, "committed", 9));
    n = sizeof buffer;
    assert(recovery_get(REC_ENTRIES, "new", 3, buffer, &n) == 0);
    n = 1;
    assert(recovery_get(REC_META, "test", 4, buffer, &n) == -2 && n == 9);
    assert(!recovery_failed());
    unsigned char *large = malloc(1u << 20);
    assert(large); memset(large, 0x5a, 1u << 20);
    assert(!recovery_begin());
    int full = 0;
    for (uint32_t i = 0; i < 100; i++) {
        uint8_t key[4]; recovery_key(key, i);
        if (recovery_put(REC_ENTRIES, key, sizeof key, large, 1u << 20, 1)) { full = 1; break; }
    }
    free(large);
    assert(full && recovery_failed() && recovery_commit() == -1);
    recovery_close();
    assert(!recovery_open(dir));
    n = sizeof buffer;
    assert(recovery_get(REC_META, "test", 4, buffer, &n) == 1 && n == 9 && !memcmp(buffer, "committed", 9));
    uint8_t key[4] = {0}; n = sizeof buffer;
    assert(recovery_get(REC_ENTRIES, key, sizeof key, buffer, &n) == 0);
    recovery_close();
    clean(dir);
    char unsafe[] = "/tmp/constella-recovery-unsafe-XXXXXX", path[256];
    assert(mkdtemp(unsafe));
    snprintf(path, sizeof path, "%s/state.lmdb", unsafe); assert(!mkdir(path, 0700));
    snprintf(path, sizeof path, "%s/state.lmdb/data.mdb", unsafe);
    assert(!symlink("/etc/passwd", path));
    assert(recovery_open(unsafe) == -1);
    clean(unsafe);
    puts("LMDB reopen, crash-before-commit, exclusive writer, map-full rollback and unsafe-path refusal PASS");
    return 0;
}
