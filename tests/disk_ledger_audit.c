// 📡 Signals → https://194-242-56-10.sslip.io/m/gh
/* Test-only audit of a cloned, marked offline development directory. The
 * frozen original ledger is the account/totals oracle; JSONL permits a fully
 * independent Python rebuild of every committed leaf and checkpoint digest. */
#include "ledger.h"
#include "chain.h"
#include "recovery.h"
#include "state_commitment.h"
#include "tx.h"
#include "util.h"
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

int reference_ledger_build(ledger_t *);
void reference_ledger_free(ledger_t *);

int main(int argc, char **argv) {
    if (argc != 2) return 2;
    int dir = open(argv[1], O_RDONLY | O_DIRECTORY | O_CLOEXEC | O_NOFOLLOW);
    if (dir < 0) return 2;
    int fd = openat(dir, "development.marker", O_RDONLY | O_CLOEXEC | O_NOFOLLOW);
    uint8_t marker[48], network[8]; tx_chain_id(network); struct stat st;
    int allowed = fd >= 0 && !fstat(fd, &st) && S_ISREG(st.st_mode) && st.st_size == 48 &&
        read(fd, marker, sizeof marker) == sizeof marker && !memcmp(marker, "CSTLSD01", 8) && !memcmp(marker + 8, network, 8);
    if (fd >= 0) close(fd);
    close(dir); if (!allowed) return 2;
    unsetenv("CONSTELLA_REINDEX");
    if (chain_init(argv[1], NULL)) return 3;
    ledger_t actual = {0}, expected = {0}; int result = 1;
    char path[4096]; int n = snprintf(path, sizeof path, "%s/ledger", argv[1]);
    if (n < 0 || (size_t)n >= sizeof path || ledger_disk_open(&actual, path, (size_t)2 * 1024 * 1024 * 1024) ||
        ledger_sync(&actual) || reference_ledger_build(&expected)) goto done;
    uint8_t root[32], checkpoint[32]; uint64_t accounts;
    if (actual.a || actual.idx || actual.n || ledger_disk_root(&actual, root, checkpoint, &accounts) ||
        accounts != (uint64_t)expected.n || actual.escrow != expected.escrow || actual.txs != expected.txs ||
        actual.sci_paid != expected.sci_paid || actual.blocks != expected.blocks || actual.sci_claims != expected.sci_claims) goto done;
    entry_t genesis, tip;
    if (chain_header(0, &genesis) || chain_header(chain_tip(), &tip)) goto done;
    char root_hex[65], cp_hex[65], genesis_hex[65], tip_hex[65], net_hex[17];
    hex_enc(root_hex, root, 32); hex_enc(cp_hex, checkpoint, 32); hex_enc(genesis_hex, genesis.id, 32);
    hex_enc(tip_hex, tip.id, 32); hex_enc(net_hex, network, 8);
    printf("{\"kind\":\"checkpoint\",\"network\":\"%s\",\"genesis\":\"%s\",\"tip\":\"%s\",\"height\":%u,\"accounts\":%llu,\"map_root\":\"%s\",\"checkpoint\":\"%s\",\"escrow\":%llu,\"txs\":%llu,\"science_paid\":%llu,\"blocks\":%u,\"science_claims\":%u}\n",
        net_hex, genesis_hex, tip_hex, tip.height, (unsigned long long)accounts, root_hex, cp_hex,
        (unsigned long long)actual.escrow, (unsigned long long)actual.txs, (unsigned long long)actual.sci_paid, actual.blocks, actual.sci_claims);
    for (int i = 0; i < expected.n; i++) {
        acct_t value, *ref = &expected.a[i];
        if (ledger_read_account(&actual, ref->addr, &value) != 1 || value.amt != ref->amt ||
            value.nonce != ref->nonce || value.shares != ref->shares) goto done;
        char address[65]; hex_enc(address, value.addr, 32);
        printf("{\"kind\":\"account\",\"address\":\"%s\",\"balance\":%llu,\"nonce\":%llu,\"shares\":%u}\n",
            address, (unsigned long long)value.amt, (unsigned long long)value.nonce, value.shares);
    }
    uint32_t lo = tip.height >= (PPLNS_N > SCI_WINDOW ? PPLNS_N : SCI_WINDOW) ?
        tip.height - (PPLNS_N > SCI_WINDOW ? PPLNS_N : SCI_WINDOW) + 1 : 1;
    uint32_t start = sci_epoch(lo) + 1;
    for (int index = chain_tip();;) {
        entry_t entry; uint8_t raw[SHARE_MSG_MAX];
        if (chain_header(index, &entry)) goto done;
        if (entry.height < start) break;
        size_t length = chain_msg(index, raw, sizeof raw); if (!length) goto done;
        char id[65], encoded[SHARE_MSG_MAX * 2 + 1]; hex_enc(id, entry.id, 32); hex_enc(encoded, raw, length);
        printf("{\"kind\":\"context\",\"height\":%u,\"id\":\"%s\",\"raw\":\"%s\"}\n", entry.height, id, encoded);
        index = entry.parent;
    }
    puts("{\"kind\":\"verified\",\"oracle\":\"frozen pre-owned C ledger\",\"all_accounts\":true}");
    result = ferror(stdout) ? 1 : 0;
done:
    reference_ledger_free(&expected); ledger_free(&actual); recovery_close();
    return result;
}
