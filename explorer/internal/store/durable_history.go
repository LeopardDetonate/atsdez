// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
package store

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/craigderington/constella/explorer/internal/blake2b"
	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
)

// Increment only when validation semantics or the durable encoding change,
// not for an unrelated build or source revision. Incompatible state is refused.
const recoveryValidationVersion = 1

// NewDurableHistory retains the verified ancestry index across process/database
// restarts. The exclusive session lock prevents two recovering indexers from
// publishing conflicting checkpoints. Raw rows and proof acceptance commit in
// the same transaction; the independently committed ledger may lag that tip.
func (s *Store) NewDurableHistory(ctx context.Context) (consensus.History, error) {
	if err := requireVerified(ctx, s.DB); err != nil {
		return nil, err
	}
	base, err := s.NewHistory(ctx)
	if err != nil {
		return nil, err
	}
	h := base.(*verifiedHistory)
	var schema string
	if err := h.conn.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		_ = h.Close()
		return nil, err
	}
	lockHash := blake2b.Sum256([]byte("CONSTELLA-RECOVERY-WRITER1:" + schema))
	h.lockKey = int64(binary.LittleEndian.Uint64(lockHash[:8]))
	var locked bool
	if err := h.conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, h.lockKey).Scan(&locked); err != nil || !locked {
		_ = h.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("another durable indexer owns this database")
	}
	h.durable = true
	h.prefix = pq.QuoteIdentifier(schema) + "."
	h.partitioned, err = partitioned(ctx, h.conn)
	if err != nil {
		h.Close()
		return nil, err
	}
	_, err = h.conn.ExecContext(ctx,
		`CREATE TABLE IF NOT EXISTS `+h.prefix+`constella_verified (LIKE pg_temp.constella_verified INCLUDING ALL);
		CREATE TABLE IF NOT EXISTS `+h.prefix+`constella_canonical (LIKE pg_temp.constella_canonical INCLUDING ALL);`+h.query(`
		CREATE TABLE IF NOT EXISTS pg_temp.constella_history_state (
		 id BOOLEAN PRIMARY KEY CHECK(id), version INTEGER NOT NULL,
		 genesis BYTEA NOT NULL CHECK(octet_length(genesis)=32), chain_id TEXT NOT NULL,
		 tip BYTEA NOT NULL CHECK(octet_length(tip)=32), height BIGINT NOT NULL,
		 known BIGINT NOT NULL, raw_cursor BIGINT NOT NULL,
		 checksum BYTEA NOT NULL CHECK(octet_length(checksum)=32));
		CREATE TABLE IF NOT EXISTS pg_temp.constella_account_checksums (
		 addr BYTEA PRIMARY KEY CHECK(octet_length(addr)=32), checksum BYTEA NOT NULL CHECK(octet_length(checksum)=32));
		CREATE TABLE IF NOT EXISTS pg_temp.constella_ledger_undo (
		 tip BYTEA PRIMARY KEY CHECK(octet_length(tip)=32), record BYTEA NOT NULL,
		 checksum BYTEA NOT NULL CHECK(octet_length(checksum)=32));
		CREATE TABLE IF NOT EXISTS pg_temp.constella_ledger_state (
		 id BOOLEAN PRIMARY KEY CHECK(id), record BYTEA NOT NULL,
		 checksum BYTEA NOT NULL CHECK(octet_length(checksum)=32))`)+`;
		DROP TABLE pg_temp.constella_canonical,pg_temp.constella_verified`)
	if err != nil {
		_ = h.Close()
		return nil, err
	}
	s.recovery = true
	return h, nil
}

func durableHistoryChecksum(genesis, tip proto.Hash, height uint32, known int, cursor int64) proto.Hash {
	b := append([]byte("CONSTELLA-DURABLE-HISTORY1"), genesis[:]...)
	b = append(b, proto.ChainIDHex()...)
	b = binary.LittleEndian.AppendUint32(b, recoveryValidationVersion)
	b = append(b, tip[:]...)
	b = binary.LittleEndian.AppendUint32(b, height)
	b = binary.LittleEndian.AppendUint64(b, uint64(known))
	b = binary.LittleEndian.AppendUint64(b, uint64(cursor))
	return blake2b.Sum256(b)
}

func (h *verifiedHistory) initializeDurable(genesis proto.Hash) error {
	tx, err := h.conn.BeginTx(h.ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	var savedGenesis, tip, checksum []byte
	var chainID string
	var height, known, cursor int64
	err = tx.QueryRowContext(h.ctx, h.query(`SELECT version,genesis,chain_id,tip,height,known,raw_cursor,checksum
		FROM pg_temp.constella_history_state WHERE id=true FOR UPDATE`)).Scan(&version, &savedGenesis, &chainID, &tip, &height, &known, &cursor, &checksum)
	if errors.Is(err, sql.ErrNoRows) {
		var hasIndex bool
		if err := tx.QueryRowContext(h.ctx, h.query(`SELECT EXISTS(SELECT 1 FROM pg_temp.constella_verified)
			OR EXISTS(SELECT 1 FROM pg_temp.constella_canonical)`)).Scan(&hasIndex); err != nil {
			return err
		}
		if hasIndex {
			return errors.New("durable history progress is missing; preserve data and explicitly rebuild")
		}
		sum := durableHistoryChecksum(genesis, genesis, 0, 1, 0)
		if _, err := tx.ExecContext(h.ctx, h.query(`INSERT INTO pg_temp.constella_history_state
			(id,version,genesis,chain_id,tip,height,known,raw_cursor,checksum) VALUES(true,$1,$2,$3,$2,0,1,0,$4)`),
			recoveryValidationVersion, genesis[:], proto.ChainIDHex(), sum[:]); err != nil {
			return err
		}
		if _, err := tx.ExecContext(h.ctx, h.query(`INSERT INTO pg_temp.constella_canonical(height,id) VALUES(0,$1)`), genesis[:]); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		h.genesis, h.tip, h.known = genesis, genesis, 1
		return nil
	}
	if err != nil {
		return err
	}
	if version != recoveryValidationVersion || !bytes.Equal(savedGenesis, genesis[:]) || chainID != proto.ChainIDHex() {
		return errors.New("incompatible validation version or wrong-network durable history")
	}
	if len(tip) != 32 || height < 0 || height > int64(^uint32(0)) || known < height+1 || known > int64(int(^uint(0)>>1)) || cursor < 0 {
		return errors.New("invalid durable history progress")
	}
	if height == 0 && (!bytes.Equal(tip, genesis[:]) || known != 1 || cursor != 0) {
		return errors.New("inconsistent durable genesis progress")
	}
	want := durableHistoryChecksum(genesis, proto.Hash(tip), uint32(height), int(known), cursor)
	if !bytes.Equal(checksum, want[:]) {
		return errors.New("durable history progress checksum mismatch")
	}
	var canonical []byte
	if err := tx.QueryRowContext(h.ctx, h.query(`SELECT id FROM pg_temp.constella_canonical WHERE height=$1`), height).Scan(&canonical); err != nil || !bytes.Equal(canonical, tip) {
		return errors.New("durable canonical tip does not match committed progress")
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	h.genesis, h.tip, h.height, h.known, h.cursor = genesis, proto.Hash(tip), uint32(height), int(known), cursor
	return nil
}

// RecoveryTip is read only after Initialize has validated network and progress.
func (h *verifiedHistory) RecoveryTip() (proto.Hash, int, error) {
	if h.durable && h.height > 0 {
		tip, err := h.Lookup(h.tip)
		if err != nil || tip == nil || tip.Height != h.height {
			return proto.Hash{}, 0, errors.Join(err, errors.New("durable tip height differs from committed progress"))
		}
	}
	return h.tip, h.known, h.Err()
}

func (h *verifiedHistory) RawCursor() int64 { return h.cursor }

// Check verifies the pinned session that owns the exclusive writer lock. A
// pool reconnect after PostgreSQL restarts must not let an old indexer keep
// writing through unrelated sessions after its lock-owning session is gone.
func (h *verifiedHistory) Check() error {
	if err := h.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(h.ctx, 5*time.Second)
	defer cancel()
	var one int
	if err := h.conn.QueryRowContext(ctx, `SELECT 1`).Scan(&one); err != nil {
		h.bad = fmt.Errorf("recovery writer session lost; restart from committed state: %w", err)
		return h.bad
	}
	return nil
}

func (h *verifiedHistory) updateDurable(tx *sql.Tx, n *consensus.Node, canonical bool) (int64, error) {
	var cursor int64
	var raw []byte
	if err := tx.QueryRowContext(h.ctx, `SELECT seq,raw FROM shares WHERE id=$1`, n.ID[:]).Scan(&cursor, &raw); err != nil {
		return 0, err
	}
	if !bytes.Equal(raw, n.Msg.Raw) {
		return 0, errors.New("persisted raw payload differs from the validated record")
	}
	cursor = max(cursor, h.cursor)
	tip, height := h.tip, h.height
	if canonical {
		tip, height = n.ID, n.Height
	}
	sum := durableHistoryChecksum(h.genesis, tip, height, h.known+1, cursor)
	r, err := tx.ExecContext(h.ctx, h.query(`UPDATE pg_temp.constella_history_state
		SET tip=$1,height=$2,known=$3,raw_cursor=$4,checksum=$5 WHERE id=true AND tip=$6 AND known=$7 AND raw_cursor=$8`),
		tip[:], height, h.known+1, cursor, sum[:], h.tip[:], h.known, h.cursor)
	if err != nil {
		return 0, err
	}
	count, err := r.RowsAffected()
	if err != nil || count != 1 {
		return 0, fmt.Errorf("durable progress changed during validation: %w", errors.Join(err, ErrStateChanged))
	}
	return cursor, nil
}

func (h *verifiedHistory) closeDurable() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Initialization uses temporary table templates. Clear them even if its
	// DDL failed, so a pooled session cannot shadow the permanent indexes.
	_, cleanupErr := h.conn.ExecContext(ctx, `DROP TABLE IF EXISTS pg_temp.constella_canonical,pg_temp.constella_verified`)
	_, unlockErr := h.conn.ExecContext(ctx, `SELECT pg_advisory_unlock($1)`, h.lockKey)
	err := errors.Join(cleanupErr, unlockErr)
	if err != nil {
		// Conn.Close normally returns a session to the pool. Never pool a
		// session that may still own the exclusive recovery writer lock.
		_ = h.conn.Raw(func(any) error { return driver.ErrBadConn })
	}
	closeErr := h.conn.Close()
	h.conn = nil
	return errors.Join(err, closeErr)
}
