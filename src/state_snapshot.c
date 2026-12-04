// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
#include "state_snapshot.h"
#include "chain.h"
#include "cold_store.h"
#include "recovery.h"
#include "vendor/monocypher.h"
#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

typedef struct {
  int fd;
  crypto_blake2b_ctx hash;
  uint64_t used, budget, count;
  uint8_t previous[32];
} stream;
static void begin(stream *s, int fd, uint64_t budget) {
  memset(s, 0, sizeof *s);
  s->fd = fd;
  s->budget = budget;
  const char domain[] = "CSTL-SNAPSHOT1";
  crypto_blake2b_init(&s->hash, 32);
  crypto_blake2b_update(&s->hash, (const uint8_t *)domain, sizeof domain - 1);
}
static int transfer(stream *s, void *data, size_t n, int write_mode) {
  if (n > s->budget - s->used)
    return -1;
  uint8_t *p = data;
  size_t left = n;
  while (left) {
    ssize_t r = write_mode ? write(s->fd, p, left) : read(s->fd, p, left);
    if (r < 0 && errno == EINTR)
      continue;
    if (r <= 0)
      return -1;
    p += r;
    left -= (size_t)r;
  }
  crypto_blake2b_update(&s->hash, data, n);
  s->used += n;
  return 0;
}
static uint64_t context_start(uint64_t h) {
  uint64_t n = PPLNS_N > SCI_WINDOW ? PPLNS_N : SCI_WINDOW;
  uint64_t lo = h >= n ? h - n + 1 : 1;
  return h ? ((lo - 1) / SCI_EPOCH) * SCI_EPOCH + 1 : 1;
}
static uint64_t contexts(uint64_t h) {
  return h ? h - context_start(h) + 1 : 0;
}
static void header_encode(uint8_t out[STATE_SNAPSHOT_HEADER],
                          const state_snapshot_info *i) {
  const state_checkpoint *c = &i->checkpoint;
  memcpy(out, "CSTLSNP1", 8);
  memcpy(out + 8, c->network, 8);
  memcpy(out + 16, c->genesis, 32);
  memcpy(out + 48, c->tip, 32);
  recovery_put64(out + 80, c->height);
  recovery_put64(out + 88, c->accounts);
  recovery_put64(out + 96, c->records);
  memcpy(out + 104, c->map_root, 32);
  memcpy(out + 136, i->commitment, 32);
  recovery_put64(out + 168, i->totals.escrow);
  recovery_put64(out + 176, i->totals.txs);
  recovery_put64(out + 184, i->totals.sci_paid);
  recovery_put64(out + 192, i->totals.blocks);
  recovery_put64(out + 200, i->totals.sci_claims);
  recovery_put64(out + 208, i->work);
}
static int header_decode(state_snapshot_info *i,
                         const uint8_t in[STATE_SNAPSHOT_HEADER]) {
  memset(i, 0, sizeof *i);
  state_checkpoint *c = &i->checkpoint;
  uint8_t identity[40], commitment[32];
  cold_identity(identity);
  memcpy(c->network, in + 8, 8);
  memcpy(c->genesis, in + 16, 32);
  memcpy(c->tip, in + 48, 32);
  c->height = recovery_read64(in + 80);
  c->accounts = recovery_read64(in + 88);
  c->records = recovery_read64(in + 96);
  memcpy(c->map_root, in + 104, 32);
  memcpy(i->commitment, in + 136, 32);
  i->totals =
      (state_totals){recovery_read64(in + 168), recovery_read64(in + 176),
                     recovery_read64(in + 184), recovery_read64(in + 192),
                     recovery_read64(in + 200)};
  i->work = recovery_read64(in + 208);
  if (memcmp(in, "CSTLSNP1", 8) || memcmp(identity, c->network, 8) ||
      memcmp(identity + 8, c->genesis, 32) || c->height > UINT32_MAX ||
      c->accounts > UINT64_MAX - 513 ||
      c->records != c->accounts + contexts(c->height) + 1 ||
      i->totals.blocks > UINT32_MAX || i->totals.sci_claims > UINT32_MAX ||
      state_checkpoint_value(commitment, c) ||
      memcmp(commitment, i->commitment, 32))
    return -1;
  if (!c->height && (memcmp(c->tip, c->genesis, 32) || c->accounts || i->work ||
                     i->totals.escrow || i->totals.txs || i->totals.sci_paid ||
                     i->totals.blocks || i->totals.sci_claims))
    return -1;
  return 0;
}
static int write_account(const uint8_t address[32], const state_account *a,
                         void *context) {
  stream *s = context;
  if (chain_interrupted())
    return -1;
  if ((s->count && memcmp(address, s->previous, 32) <= 0) ||
      a->shares > UINT32_MAX)
    return -1;
  uint8_t b[56];
  memcpy(b, address, 32);
  recovery_put64(b + 32, a->balance);
  recovery_put64(b + 40, a->nonce);
  recovery_put64(b + 48, a->shares);
  if (transfer(s, b, sizeof b, 1))
    return -1;
  memcpy(s->previous, address, 32);
  s->count++;
  return 0;
}
int state_snapshot_export(state_db *db, const state_snapshot_info *info,
                          const char *path, state_context_reader reader,
                          void *context, uint64_t budget) {
  if (!db || !info || !reader || !path || strlen(path) > 4000 ||
      budget < STATE_SNAPSHOT_HEADER + 40)
    return -1;
  char temporary[4096];
  snprintf(temporary, sizeof temporary, "%s.partial.XXXXXX", path);
  int fd = mkstemp(temporary);
  if (fd < 0)
    return -1;
  fchmod(fd, 0600);
  stream s;
  begin(&s, fd, budget);
  uint8_t header[STATE_SNAPSHOT_HEADER];
  header_encode(header, info);
  state_snapshot_info checked;
  int result = header_decode(&checked, header);
  if (!result)
    result = transfer(&s, header, sizeof header, 1) ||
             state_db_each_account(db, write_account, &s) ||
             s.count != info->checkpoint.accounts;
  uint8_t count[8];
  uint64_t n = contexts(info->checkpoint.height);
  recovery_put64(count, n);
  if (!result)
    result = transfer(&s, count, 8, 1);
  uint8_t previous[32] = {0};
  for (uint64_t h = context_start(info->checkpoint.height);
       !result && h <= info->checkpoint.height; h++) {
    uint8_t raw[32 + STATE_CONTEXT_MAX], record[44];
    size_t length = sizeof raw;
    if (reader(context, (uint32_t)h, raw, &length) || length < 32 ||
        length > sizeof raw) {
      result = -1;
      break;
    }
    share_t share;
    tx_t txs[SHARE_MAX_TX];
    sci_t sci[SHARE_MAX_SCI];
    int ntx, nsci;
    uint8_t id[32], root[32];
    if (chain_parse_msg(raw + 32, length - 32, &share, txs, &ntx, sci, &nsci) ||
        share.height != h) {
      result = -1;
      break;
    }
    share_id(id, &share);
    if (share_root(root, txs, ntx, sci, nsci) ||
        memcmp(root, share.tx_root, 32) ||
        (h == 1 && memcmp(share.prev, info->checkpoint.genesis, 32)) ||
        memcmp(id, raw, 32) ||
        (h > context_start(info->checkpoint.height) &&
         memcmp(share.prev, previous, 32))) {
      result = -1;
      break;
    }
    recovery_put64(record, h);
    memcpy(record + 8, id, 32);
    uint32_t bytes = (uint32_t)(length - 32);
    for (int j = 0; j < 4; j++)
      record[40 + j] = (uint8_t)(bytes >> (8 * j));
    result = transfer(&s, record, sizeof record, 1) ||
             transfer(&s, raw + 32, length - 32, 1);
    memcpy(previous, id, 32);
  }
  if (!result && info->checkpoint.height &&
      memcmp(previous, info->checkpoint.tip, 32))
    result = -1;
  uint8_t sum[32];
  crypto_blake2b_final(&s.hash, sum);
  if (!result) {
    if (s.used > budget - 32 || write(fd, sum, 32) != 32 || fsync(fd))
      result = -1;
  }
  if (close(fd))
    result = -1;
  if (!result && link(temporary, path))
    result = -1;
  if (!result) {
    char parent[4096];
    strcpy(parent, path);
    char *slash = strrchr(parent, '/');
    if (slash) {
      if (slash == parent)
        slash[1] = 0;
      else
        *slash = 0;
    } else
      strcpy(parent, ".");
    int dir = open(parent, O_RDONLY | O_DIRECTORY | O_CLOEXEC | O_NOFOLLOW);
    if (dir < 0 || fsync(dir))
      result = -1;
    if (dir >= 0)
      close(dir);
  }
  if (!result)
    unlink(temporary);
  return result;
}
int state_snapshot_check(const char *path, state_snapshot_info *info,
                         uint64_t budget, uint64_t account_budget) {
  if (!path || !info || !budget || !account_budget)
    return -1;
  int fd = open(path, O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK);
  if (fd < 0)
    return -1;
  struct stat st;
  if (fstat(fd, &st) || !S_ISREG(st.st_mode) ||
      st.st_size < STATE_SNAPSHOT_HEADER + 40 ||
      (uint64_t)st.st_size > budget) {
    close(fd);
    return -1;
  }
  stream s;
  begin(&s, fd, budget);
  uint8_t header[STATE_SNAPSHOT_HEADER];
  int result =
      transfer(&s, header, sizeof header, 0) || header_decode(info, header);
  if (result || info->checkpoint.accounts > account_budget) {
    close(fd);
    return -1;
  }
  char directory[] = "/tmp/constella-snapshot-check-XXXXXX";
  if (!mkdtemp(directory)) {
    close(fd);
    return -1;
  }
  state_db *db = state_db_open(directory, (size_t)2 * 1024 * 1024 * 1024);
  if (!db) {
    close(fd);
    rmdir(directory);
    return -1;
  }
  if (state_db_begin(db, 1))
    result = -1;
  uint8_t previous[32] = {0};
  for (uint64_t index = 0; !result && index < info->checkpoint.accounts;
       index++) {
    uint8_t b[56];
    if (chain_interrupted() || transfer(&s, b, sizeof b, 0)) {
      result = -1;
      break;
    }
    state_account a = {recovery_read64(b + 32), recovery_read64(b + 40),
                       recovery_read64(b + 48)};
    if ((index && memcmp(b, previous, 32) <= 0) || a.shares > UINT32_MAX ||
        state_db_account_set(db, b, &a)) {
      result = -1;
      break;
    }
    memcpy(previous, b, 32);
  }
  uint8_t count[8];
  if (!result && (transfer(&s, count, 8, 0) ||
                  recovery_read64(count) != contexts(info->checkpoint.height)))
    result = -1;
  memset(previous, 0, 32);
  for (uint64_t h = context_start(info->checkpoint.height);
       !result && h <= info->checkpoint.height; h++) {
    uint8_t b[44], raw[STATE_CONTEXT_MAX], key[32], value[32], id[32], root[32];
    if (transfer(&s, b, sizeof b, 0) || recovery_read64(b) != h) {
      result = -1;
      break;
    }
    uint32_t n = (uint32_t)b[40] | (uint32_t)b[41] << 8 |
                 (uint32_t)b[42] << 16 | (uint32_t)b[43] << 24;
    if (n > sizeof raw || transfer(&s, raw, n, 0)) {
      result = -1;
      break;
    }
    share_t share;
    tx_t txs[SHARE_MAX_TX];
    sci_t sci[SHARE_MAX_SCI];
    int ntx, nsci;
    if (chain_parse_msg(raw, n, &share, txs, &ntx, sci, &nsci) ||
        share.height != h || share.version != SHARE_VERSION ||
        (SHARE_VERSION >= 4 && share.rsv != NETWORK_MARKER)) {
      result = -1;
      break;
    }
    share_id(id, &share);
    if (share_root(root, txs, ntx, sci, nsci) ||
        memcmp(root, share.tx_root, 32) ||
        (h == 1 && memcmp(share.prev, info->checkpoint.genesis, 32)) ||
        memcmp(id, b + 8, 32) ||
        (h > context_start(info->checkpoint.height) &&
         memcmp(share.prev, previous, 32))) {
      result = -1;
      break;
    }
    uint8_t logical[32] = {0};
    for (int j = 0; j < 8; j++)
      logical[31 - j] = (uint8_t)(h >> (8 * j));
    if (state_record_key(key, STATE_CONTEXT, logical) ||
        state_context_value(value, h, id, raw, n) ||
        state_db_set(db, key, value)) {
      result = -1;
      break;
    }
    memcpy(previous, id, 32);
  }
  if (!result && info->checkpoint.height &&
      memcmp(previous, info->checkpoint.tip, 32))
    result = -1;
  uint8_t zero[32] = {0}, key[32], value[32], root[32], sum[32], actual[32],
          extra;
  if (!result && (state_record_key(key, STATE_TOTALS, zero) ||
                  state_totals_value(value, &info->totals) ||
                  state_db_set(db, key, value) || state_db_root(db, root) ||
                  memcmp(root, info->checkpoint.map_root, 32)))
    result = -1;
  size_t nodes, accounts;
  if (!result &&
      (state_db_nodes(db, &nodes) || state_db_account_count(db, &accounts) ||
       accounts != info->checkpoint.accounts ||
       nodes != 2 * info->checkpoint.records - 1))
    result = -1;
  crypto_blake2b_final(&s.hash, actual);
  if (!result && (read(fd, sum, 32) != 32 || memcmp(sum, actual, 32) ||
                  read(fd, &extra, 1) != 0))
    result = -1;
  memcpy(info->file_hash, actual, 32);
  state_db_abort(db);
  state_db_close(db);
  close(fd);
  char file[256];
  snprintf(file, sizeof file, "%s/data.mdb", directory);
  unlink(file);
  snprintf(file, sizeof file, "%s/lock.mdb", directory);
  unlink(file);
  rmdir(directory);
  return result;
}
