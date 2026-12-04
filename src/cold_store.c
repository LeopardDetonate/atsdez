// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
#include "cold_store.h"
#include "chain.h"
#include "share.h"
#include "tx.h"
#include "vendor/monocypher.h"
#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

enum { HEADER = 64, INDEX = 1 + 1 + 4 + 8 + COLD_KEY_MAX + 32 };
struct cold_writer {
  int a, b, fd;
  FILE *index;
  uint8_t identity[40];
  char temporary[64];
  int failed, published;
  uint64_t budget, count;
};
void cold_identity(uint8_t out[40]) {
  share_t genesis = {.version = SHARE_VERSION,
                     .time = GENESIS_TIME,
                     .bits = GENESIS_BITS,
                     .rsv = NETWORK_MARKER};
  tx_chain_id(out);
  share_id(out + 8, &genesis);
}
static void put64(uint8_t *p, uint64_t n) {
  for (int i = 0; i < 8; i++)
    p[i] = (uint8_t)(n >> (8 * i));
}
static uint64_t get64(const uint8_t *p) {
  uint64_t n = 0;
  for (int i = 0; i < 8; i++)
    n |= (uint64_t)p[i] << (8 * i);
  return n;
}
static void put32(uint8_t *p, uint32_t n) {
  for (int i = 0; i < 4; i++)
    p[i] = (uint8_t)(n >> (8 * i));
}
static uint32_t get32(const uint8_t *p) {
  return (uint32_t)get64((uint8_t[8]){p[0], p[1], p[2], p[3], 0, 0, 0, 0});
}
static int write_all(int fd, const void *v, size_t n) {
  const uint8_t *p = v;
  while (n) {
    ssize_t r = write(fd, p, n);
    if (r < 0 && errno == EINTR)
      continue;
    if (r <= 0)
      return -1;
    p += r;
    n -= (size_t)r;
  }
  return 0;
}
static int read_at(int fd, void *v, size_t n, uint64_t offset) {
  uint8_t *p = v;
  if (offset > INT64_MAX || n > (uint64_t)INT64_MAX - offset)
    return -1;
  while (n) {
    ssize_t r = pread(fd, p, n, (off_t)offset);
    if (r < 0 && errno == EINTR)
      continue;
    if (r <= 0)
      return -1;
    p += r;
    offset += (uint64_t)r;
    n -= (size_t)r;
  }
  return 0;
}
static int private_dir(const char *path) {
  int fd = open(path, O_RDONLY | O_DIRECTORY | O_CLOEXEC | O_NOFOLLOW);
  struct stat st;
  if (fd < 0)
    return -1;
  if (fstat(fd, &st) || st.st_uid != geteuid() || (st.st_mode & 0077)) {
    close(fd);
    return -1;
  }
  return fd;
}
static void digest(uint8_t out[32], const char *domain, const void *b,
                   size_t n) {
  crypto_blake2b_ctx c;
  crypto_blake2b_init(&c, 32);
  crypto_blake2b_update(&c, (const uint8_t *)domain, strlen(domain));
  crypto_blake2b_update(&c, b, n);
  crypto_blake2b_final(&c, out);
}
static int file_hash(int fd, uint8_t out[32]) {
  crypto_blake2b_ctx c;
  crypto_blake2b_init(&c, 32);
  uint8_t buffer[65536];
  uint64_t offset = 0;
  struct stat st;
  if (fstat(fd, &st) || !S_ISREG(st.st_mode) || st.st_size < HEADER)
    return -1;
  uint8_t header[HEADER];
  if (read_at(fd, header, HEADER, 0) || memcmp(header, "CSTLCOL1", 8) ||
      get64(header + 56) != (uint64_t)st.st_size)
    return -1;
  uint64_t at = HEADER, count = 0;
  while (at < (uint64_t)st.st_size) {
    if (chain_interrupted())
      return -1;
    uint8_t frame[6];
    if (read_at(fd, frame, sizeof frame, at) || !frame[1] ||
        frame[1] > COLD_KEY_MAX)
      return -1;
    uint32_t n = get32(frame + 2);
    if (!n || n > COLD_VALUE_MAX ||
        6u + frame[1] + (uint64_t)n > (uint64_t)st.st_size - at)
      return -1;
    at += 6u + frame[1] + (uint64_t)n;
    count++;
  }
  if (count != get64(header + 48))
    return -1;
  while (offset < (uint64_t)st.st_size) {
    if (chain_interrupted())
      return -1;
    size_t n = (uint64_t)st.st_size - offset > sizeof buffer
                   ? sizeof buffer
                   : (size_t)((uint64_t)st.st_size - offset);
    if (read_at(fd, buffer, n, offset))
      return -1;
    crypto_blake2b_update(&c, buffer, n);
    offset += n;
  }
  crypto_blake2b_final(&c, out);
  return 0;
}
static void name_for(char out[69], const uint8_t hash[32]) {
  static const char hex[] = "0123456789abcdef";
  for (int i = 0; i < 32; i++) {
    out[2 * i] = hex[hash[i] >> 4];
    out[2 * i + 1] = hex[hash[i] & 15];
  }
  memcpy(out + 64, ".bin", 5);
}
static void record_hash(uint8_t out[32], const uint8_t identity[40],
                        unsigned space, const void *key, size_t keylen,
                        const void *value, size_t length) {
  crypto_blake2b_ctx c;
  crypto_blake2b_init(&c, 32);
  const char domain[] = "CSTL-COLD-RECORD1";
  uint8_t header[6] = {(uint8_t)space, (uint8_t)keylen};
  put32(header + 2, (uint32_t)length);
  crypto_blake2b_update(&c, (const uint8_t *)domain, sizeof domain - 1);
  crypto_blake2b_update(&c, identity, 40);
  crypto_blake2b_update(&c, header, 6);
  crypto_blake2b_update(&c, key, keylen);
  crypto_blake2b_update(&c, value, length);
  crypto_blake2b_final(&c, out);
}
int cold_roots(uint8_t out[COLD_ROOT_BYTES], const char *a, const char *b,
               const uint8_t id[40], size_t *length) {
  if (!a || !b || a[0] != '/' || b[0] != '/' || !length)
    return -1;
  size_t na = strlen(a) + 1, nb = strlen(b) + 1;
  if (na + nb + 80 > COLD_ROOT_BYTES || na > UINT16_MAX || nb > UINT16_MAX)
    return -1;
  memcpy(out, "CRT1", 4);
  memcpy(out + 4, id, 40);
  out[44] = (uint8_t)na;
  out[45] = (uint8_t)(na >> 8);
  out[46] = (uint8_t)nb;
  out[47] = (uint8_t)(nb >> 8);
  memcpy(out + 48, a, na);
  memcpy(out + 48 + na, b, nb);
  digest(out + 48 + na + nb, "CSTL-COLD-ROOTS1", out, 48 + na + nb);
  *length = 80 + na + nb;
  return 0;
}
static int immutable_link(int directory, const char *temporary,
                          const char *name, const uint8_t expected[32]) {
  if (!linkat(directory, temporary, directory, name, 0))
    return 0;
  if (errno != EEXIST)
    return -1;
  int fd =
      openat(directory, name, O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK);
  uint8_t hash[32];
  int result = fd < 0 || file_hash(fd, hash) || memcmp(hash, expected, 32);
  if (fd >= 0)
    close(fd);
  return result ? -1 : 0;
}
cold_writer *cold_begin(const char *a, const char *b,
                        const uint8_t identity[40], int qa, uint64_t budget) {
  cold_writer *w = calloc(1, sizeof *w);
  if (!w)
    return NULL;
  w->a = w->b = w->fd = -1;
  w->budget = budget;
  if (budget < HEADER + 8)
    goto fail;
  w->a = private_dir(a);
  w->b = private_dir(b);
  struct stat sa, sb;
  if (w->a < 0 || w->b < 0 || fstat(w->a, &sa) || fstat(w->b, &sb) ||
      (sa.st_dev == sb.st_dev && sa.st_ino == sb.st_ino) ||
      (!qa && sa.st_dev == sb.st_dev))
    goto fail;
  memcpy(w->identity, identity, 40);
  uint8_t random[16];
  int r = open("/dev/urandom", O_RDONLY | O_CLOEXEC);
  if (r < 0 || read(r, random, sizeof random) != (ssize_t)sizeof random) {
    if (r >= 0)
      close(r);
    goto fail;
  }
  close(r);
  char hex[69];
  uint8_t seed[32] = {0};
  memcpy(seed, random, 16);
  name_for(hex, seed);
  snprintf(w->temporary, sizeof w->temporary, ".stage-%.32s", hex);
  w->fd = openat(w->a, w->temporary,
                 O_CREAT | O_EXCL | O_RDWR | O_CLOEXEC | O_NOFOLLOW, 0600);
  if (w->fd < 0)
    goto fail;
  uint8_t header[HEADER] = {0};
  memcpy(header, "CSTLCOL1", 8);
  memcpy(header + 8, identity, 40);
  if (write_all(w->fd, header, sizeof header))
    goto fail;
  w->index = tmpfile();
  if (!w->index)
    goto fail;
  return w;
fail:
  cold_close(w);
  return NULL;
}
int cold_append(cold_writer *w, unsigned space, const void *key, size_t keylen,
                const void *value, size_t n) {
  if (!w || w->failed || w->published || space > 255 || !key || !keylen ||
      keylen > COLD_KEY_MAX || !value || !n || n > COLD_VALUE_MAX)
    return -1;
  off_t off = lseek(w->fd, 0, SEEK_CUR);
  if (off < 0 || (uint64_t)off > w->budget ||
      6 + keylen + n > w->budget - (uint64_t)off) {
    w->failed = 1;
    return -1;
  }
  uint8_t index[INDEX] = {0};
  index[0] = (uint8_t)space;
  index[1] = (uint8_t)keylen;
  put32(index + 2, (uint32_t)n);
  put64(index + 6, (uint64_t)off + 6 + keylen);
  memcpy(index + 14, key, keylen);
  record_hash(index + 14 + COLD_KEY_MAX, w->identity, space, key, keylen, value,
              n);
  uint8_t head[6] = {(uint8_t)space, (uint8_t)keylen};
  put32(head + 2, (uint32_t)n);
  if (write_all(w->fd, head, 6) || write_all(w->fd, key, keylen) ||
      write_all(w->fd, value, n) ||
      fwrite(index, 1, sizeof index, w->index) != sizeof index) {
    w->failed = 1;
    return -1;
  }
  w->count++;
  return 0;
}
int cold_publish(cold_writer *w, cold_replace replace, void *context) {
  if (chain_interrupted() || !w || w->failed || w->published || !replace ||
      fsync(w->fd) || fflush(w->index))
    return -1;
  uint8_t hash[32], check[32];
  off_t total = lseek(w->fd, 0, SEEK_CUR);
  uint8_t counts[16];
  put64(counts, w->count);
  put64(counts + 8, (uint64_t)total);
  if (total < HEADER ||
      pwrite(w->fd, counts, sizeof counts, 48) != (ssize_t)sizeof counts ||
      fsync(w->fd))
    return -1;
  if (file_hash(w->fd, hash))
    return -1;
  char name[69];
  name_for(name, hash);
  int copy = openat(w->b, w->temporary,
                    O_CREAT | O_EXCL | O_RDWR | O_CLOEXEC | O_NOFOLLOW, 0600);
  if (copy < 0)
    return -1;
  struct stat st;
  int result = fstat(w->fd, &st);
  uint8_t buffer[65536];
  uint64_t offset = 0;
  while (!result && offset < (uint64_t)st.st_size) {
    if (chain_interrupted()) {
      result = -1;
      break;
    }
    size_t n = (uint64_t)st.st_size - offset > sizeof buffer
                   ? sizeof buffer
                   : (size_t)((uint64_t)st.st_size - offset);
    result = read_at(w->fd, buffer, n, offset) || write_all(copy, buffer, n);
    offset += n;
  }
  if (!result)
    result = fsync(copy) || file_hash(copy, check) || memcmp(hash, check, 32);
  close(copy);
  if (result || immutable_link(w->b, w->temporary, name, hash) ||
      immutable_link(w->a, w->temporary, name, hash) || fsync(w->a) ||
      fsync(w->b))
    return -1;
  // Reverify A after publication too. Acknowledging an upload is insufficient.
  if (file_hash(w->fd, check) || memcmp(hash, check, 32))
    return -1;
  w->published = 1;
  if (fseek(w->index, 0, SEEK_SET))
    return -1;
  uint8_t index[INDEX];
  while (fread(index, 1, sizeof index, w->index) == sizeof index) {
    uint8_t ref[COLD_REF_BYTES];
    memcpy(ref, "CLD1", 4);
    memcpy(ref + 4, hash, 32);
    memcpy(ref + 36, index + 6, 8);
    memcpy(ref + 44, index + 2, 4);
    memcpy(ref + 48, index + 14 + COLD_KEY_MAX, 32);
    if (chain_interrupted() ||
        replace(context, index[0], index + 14, index[1], ref))
      return -1;
  }
  return ferror(w->index) ? -1 : 0;
}
void cold_close(cold_writer *w) {
  if (!w)
    return;
  if (w->index)
    fclose(w->index);
  if (w->fd >= 0)
    close(w->fd);
  if (w->a >= 0) {
    if (w->temporary[0] && w->published)
      unlinkat(w->a, w->temporary, 0);
    close(w->a);
  }
  if (w->b >= 0) {
    if (w->temporary[0] && w->published)
      unlinkat(w->b, w->temporary, 0);
    close(w->b);
  }
  free(w);
}
int cold_reference(const void *v, size_t n) {
  return n == COLD_REF_BYTES && !memcmp(v, "CLD1", 4);
}
int cold_read(const uint8_t *roots, size_t size, const uint8_t identity[40],
              unsigned space, const void *key, size_t keylen,
              const uint8_t ref[COLD_REF_BYTES], void *out, size_t *length) {
  if (!roots || !length || !key || space > 255 || size < 82 ||
      size > COLD_ROOT_BYTES || memcmp(roots, "CRT1", 4) ||
      memcmp(roots + 4, identity, 40) || !cold_reference(ref, COLD_REF_BYTES) ||
      !keylen || keylen > COLD_KEY_MAX)
    return -3;
  size_t na = (size_t)roots[44] | (size_t)roots[45] << 8,
         nb = (size_t)roots[46] | (size_t)roots[47] << 8;
  uint8_t hash[32];
  if (!na || !nb || na + nb + 80 != size || roots[48 + na - 1] ||
      roots[48 + na + nb - 1] || memchr(roots + 48, 0, na - 1) ||
      memchr(roots + 48 + na, 0, nb - 1))
    return -3;
  digest(hash, "CSTL-COLD-ROOTS1", roots, size - 32);
  if (memcmp(hash, roots + size - 32, 32))
    return -3;
  uint32_t n = get32(ref + 44);
  if (!n || n > COLD_VALUE_MAX)
    return -3;
  if (!out || *length < n) {
    *length = n;
    return -2;
  }
  char name[69];
  name_for(name, ref + 4);
  const char *paths[2] = {(const char *)roots + 48,
                          (const char *)roots + 48 + na};
  for (int i = 0; i < 2; i++) {
    int dir = private_dir(paths[i]);
    if (dir < 0)
      continue;
    int fd = openat(dir, name, O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK);
    close(dir);
    if (fd < 0)
      continue;
    struct stat st;
    uint8_t header[HEADER];
    int bad = fstat(fd, &st) || !S_ISREG(st.st_mode) ||
              read_at(fd, header, HEADER, 0) || memcmp(header, "CSTLCOL1", 8) ||
              memcmp(header + 8, identity, 40) ||
              get64(header + 56) != (uint64_t)st.st_size ||
              !get64(header + 48) || read_at(fd, out, n, get64(ref + 36));
    close(fd);
    if (bad)
      continue;
    record_hash(hash, identity, space, key, keylen, out, n);
    if (!memcmp(hash, ref + 48, 32)) {
      *length = n;
      return 1;
    }
  }
  return -3;
}
