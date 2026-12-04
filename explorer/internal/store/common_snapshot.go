// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"github.com/craigderington/constella/explorer/internal/proto"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/crypto/blake2b"
)

// ExportCommonSnapshot is the compact C/Go CSTLSNP1 interchange. It contains
// complete common current state and continuation, not Explorer reporting or
// historical proof caches. Its digest is integrity, never snapshot trust.
func (l *AuthenticatedLedger) ExportCommonSnapshot(ctx context.Context, path string, maxBytes, maxAccounts uint64) (string, error) {
	l.store.stateMu.Lock()
	defer l.store.stateMu.Unlock()
	tx, err := l.store.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := requireVerified(ctx, tx); err != nil {
		return "", err
	}
	c, err := authReadCheckpoint(ctx, tx, false)
	if err != nil {
		return "", err
	}
	if c.Accounts > maxAccounts || maxBytes < 256 {
		return "", errors.New("common snapshot exceeds explicit limits")
	}
	checked := &AuthenticatedLedger{store: l.store, chain: l.chain}
	if err := checked.restore(ctx, tx, c); err != nil {
		return "", err
	}
	if c.Tip != l.chain.Tip.ID {
		return "", errors.New("common snapshot proof/accounting tips differ")
	}
	if err := fullAuthIntegrity(ctx, tx, c); err != nil {
		return "", err
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	parent := filepath.Dir(absolute)
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil || resolved != parent {
		return "", errors.New("snapshot parent must exist without symlinks")
	}
	if _, err := os.Lstat(absolute); !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("new common snapshot file required")
	}
	f, err := os.CreateTemp(parent, ".constella-common-")
	if err != nil {
		return "", err
	}
	defer f.Close()
	h, err := blake2b.New256(nil)
	if err != nil {
		return "", err
	}
	h.Write([]byte("CSTL-SNAPSHOT1"))
	writer := io.MultiWriter(f, h)
	var used uint64
	emit := func(b []byte) error {
		if uint64(len(b)) > maxBytes-used {
			return errors.New("common snapshot byte budget exhausted")
		}
		_, err := writer.Write(b)
		used += uint64(len(b))
		return err
	}
	b := append([]byte("CSTLSNP1"), c.Network[:]...)
	b = append(b, c.Genesis[:]...)
	b = append(b, c.Tip[:]...)
	for _, v := range []uint64{uint64(c.Height), c.Accounts, c.Records} {
		b = binary.LittleEndian.AppendUint64(b, v)
	}
	b = append(b, c.MapRoot[:]...)
	b = append(b, c.Commitment[:]...)
	for _, v := range []uint64{c.Escrow, c.Txs, c.SciPaid, uint64(c.Blocks), uint64(c.SciClaims), checked.acc.Tip().Work} {
		b = binary.LittleEndian.AppendUint64(b, v)
	}
	if len(b) != 216 {
		return "", errors.New("common snapshot header size")
	}
	if err := emit(b); err != nil {
		return "", err
	}
	rows, err := tx.QueryContext(ctx, `SELECT a.addr,a.balance::text,a.nonce::text,a.shares,a.blocks,a.earned::text,s.checksum FROM accounts a LEFT JOIN constella_auth_accounts s ON s.addr=a.addr ORDER BY a.addr`)
	if err != nil {
		return "", err
	}
	var count uint64
	for rows.Next() {
		a, _, err := scanAccount(rows)
		if err != nil {
			rows.Close()
			return "", err
		}
		b := append([]byte{}, a.Addr[:]...)
		for _, v := range []uint64{a.Balance, a.Nonce, uint64(a.Shares)} {
			b = binary.LittleEndian.AppendUint64(b, v)
		}
		if err := emit(b); err != nil {
			rows.Close()
			return "", err
		}
		count++
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", err
	}
	if count != c.Accounts {
		return "", errors.New("common snapshot account coverage mismatch")
	}
	if err := emit(binary.LittleEndian.AppendUint64(nil, authContextCount(c.Height))); err != nil {
		return "", err
	}
	for height := authStart(c.Height); height <= c.Height && height > 0; height++ {
		var raw []byte
		if err := tx.QueryRowContext(ctx, `SELECT raw FROM constella_auth_context WHERE height=$1`, height).Scan(&raw); err != nil {
			return "", err
		}
		msg, err := proto.ParseMsg(raw)
		if err != nil {
			return "", err
		}
		id := msg.Share.ID()
		b := binary.LittleEndian.AppendUint64(nil, uint64(height))
		b = append(b, id[:]...)
		b = binary.LittleEndian.AppendUint32(b, uint32(len(raw)))
		b = append(b, raw...)
		if err := emit(b); err != nil {
			return "", err
		}
	}
	sum := h.Sum(nil)
	if used > maxBytes-32 {
		return "", errors.New("common snapshot trailer exceeds budget")
	}
	if _, err := f.Write(sum); err != nil {
		return "", err
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	if err := os.Link(f.Name(), absolute); err != nil {
		return "", err
	}
	dir, err := os.Open(parent)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return "", err
	}
	if err := os.Remove(f.Name()); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum), nil
}
