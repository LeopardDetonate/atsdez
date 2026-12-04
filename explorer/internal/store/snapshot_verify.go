package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/lib/pq"
)

// VerifySnapshot resumes an isolated genesis replay. maxRecords bounds this
// invocation's work, not historical validity. An interrupted call is safe to
// retry with the SAME replay schema; no imported proof cache is used.
func VerifySnapshot(ctx context.Context, admin *sql.DB, source string, replay *Store, maxRecords int) (bool, error) {
	if !developmentSchema.MatchString(source) || replay == nil || maxRecords < 1 {
		return false, errors.New("explicit isolated replay and positive work budget required")
	}
	var name string
	if err := replay.DB.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&name); err != nil {
		return false, err
	}
	if !developmentSchema.MatchString(name) || name == source {
		return false, errors.New("snapshot replay requires a distinct development schema")
	}
	status, err := SnapshotLifecycle(ctx, admin, source)
	if err != nil {
		return false, err
	}
	if status.Status == "verified" {
		return true, nil
	}
	if status.Status == "failed" {
		return false, fmt.Errorf("snapshot historical verification failed: %s", status.Failure)
	}
	if status.ReplaySchema == "" {
		var dirty bool
		if err := replay.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM shares) OR EXISTS(SELECT 1 FROM meta)`).Scan(&dirty); err != nil {
			return false, err
		}
		if dirty {
			return false, errors.New("independent replay must start in an empty schema")
		}
		for _, table := range []string{"constella_verified", "constella_ledger_state", "constella_auth_checkpoint"} {
			var exists bool
			if err := replay.DB.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil {
				return false, err
			}
			if exists {
				if err := replay.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+pq.QuoteIdentifier(table)+`)`).Scan(&dirty); err != nil {
					return false, err
				}
				if dirty {
					return false, errors.New("independent replay has pre-existing validated state")
				}
			}
		}
	}
	table := pq.QuoteIdentifier(source) + `.constella_storage_lifecycle`
	result, err := admin.ExecContext(ctx, `UPDATE `+table+` SET status='verifying',replay_schema=$1 WHERE id=true AND status IN ('assumed','verifying') AND (replay_schema='' OR replay_schema=$1)`, name)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		return false, errors.New("snapshot replay schema already bound to another worker")
	}
	history, err := replay.NewDurableHistory(ctx)
	if err != nil {
		return false, err
	}
	chain, err := consensus.NewDiskChain(history, 512)
	if err != nil {
		history.Close()
		return false, err
	}
	defer chain.Close()
	ledger, err := replay.OpenAuthenticated(ctx, chain)
	if err != nil {
		return false, err
	}
	if err := ledger.Sync(ctx); err != nil {
		return false, err
	}
	cursor := status.Cursor
	fail := func(cause error) (bool, error) {
		// Cancellation/availability/SQL errors are resumable, never evidence that a
		// history is invalid. Only deterministic proof/state mismatch calls fail.
		message := cause.Error()
		if len(message) > 1024 {
			message = message[:1024]
		}
		_, err := admin.ExecContext(ctx, `UPDATE `+table+` SET status='failed',failure=$1 WHERE id=true AND status='verifying'`, message)
		return false, errors.Join(cause, err)
	}
	for range maxRecords {
		var seq int64
		var raw []byte
		err := admin.QueryRowContext(ctx, `SELECT seq,raw FROM `+pq.QuoteIdentifier(source)+`.shares WHERE seq>$1 ORDER BY seq LIMIT 1`, cursor).Scan(&seq, &raw)
		if errors.Is(err, sql.ErrNoRows) {
			tx, err := admin.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
			if err != nil {
				return false, err
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, `SELECT set_config('search_path',$1,true)`, pq.QuoteIdentifier(source)); err != nil {
				return false, err
			}
			imported, err := authReadCheckpoint(ctx, tx, false)
			if err != nil {
				return fail(err)
			}
			verified, err := ledger.Checkpoint(ctx)
			if err != nil {
				return false, err
			}
			if imported != verified || imported.Commitment != status.Checkpoint {
				return fail(errors.New("independent genesis replay checkpoint mismatch"))
			}
			var version int
			var genesis, tip, checksum []byte
			var cid string
			var height, known, rawCursor, maxSeq int64
			if err := tx.QueryRowContext(ctx, `SELECT version,genesis,chain_id,tip,height,known,raw_cursor,checksum FROM constella_history_state WHERE id=true`).Scan(&version, &genesis, &cid, &tip, &height, &known, &rawCursor, &checksum); err != nil {
				return fail(err)
			}
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(seq),0) FROM shares`).Scan(&maxSeq); err != nil {
				return false, err
			}
			wanted := durableHistoryChecksum(imported.Genesis, imported.Tip, imported.Height, chain.Len(), rawCursor)
			if version != recoveryValidationVersion || !bytes.Equal(genesis, imported.Genesis[:]) || cid != proto.ChainIDHex() || !bytes.Equal(tip, imported.Tip[:]) || height != int64(imported.Height) || known != int64(chain.Len()) || rawCursor != maxSeq || !bytes.Equal(checksum, wanted[:]) {
				return fail(errors.New("snapshot durable proof progress differs from independent replay"))
			}
			metadata, err := readMeta(ctx, tx)
			if err != nil {
				return false, err
			}
			expectedMeta := authMeta(imported, chain.Tip, chain.Len())
			for _, key := range []string{"tip", "height", "bits", "escrow", "txs", "sci_paid", "blocks", "sci_claims", "network", "chain_id", "known", "state_backend", "state_root", "state_checkpoint"} {
				if metadata[key] != expectedMeta[key] {
					return fail(fmt.Errorf("snapshot reporting metadata differs: %s", key))
				}
			}
			if err := fullAuthIntegrity(ctx, tx, imported); err != nil {
				return fail(err)
			}
			// Verify every historical outcome and reporting field too. Sequence holes
			// and timestamps in meta are ingestion details, not logical history.
			for _, entry := range snapshotTables {
				if entry.name == "meta" || entry.name == "constella_history_state" {
					continue
				}
				cols := entry.columns
				if entry.name == "shares" {
					cols = strings.TrimPrefix(cols, "seq,")
				}
				a := `SELECT ` + cols + ` FROM ` + pq.QuoteIdentifier(source) + `.` + pq.QuoteIdentifier(entry.name)
				b := `SELECT ` + cols + ` FROM ` + pq.QuoteIdentifier(name) + `.` + pq.QuoteIdentifier(entry.name)
				var differs bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS((`+a+` EXCEPT ALL `+b+`) UNION ALL (`+b+` EXCEPT ALL `+a+`))`).Scan(&differs); err != nil {
					return false, err
				}
				if differs {
					return fail(fmt.Errorf("independent replay differs in %s", entry.name))
				}
			}
			var manifest string
			if err := tx.QueryRowContext(ctx, `SELECT manifest FROM constella_storage_lifecycle WHERE id=true FOR UPDATE`).Scan(&manifest); err != nil {
				return false, err
			}
			if manifest != status.Manifest {
				// Release this transaction's lifecycle lock before recording failure
				// through the admin connection.
				_ = tx.Rollback()
				return fail(errors.New("snapshot manifest changed during verification"))
			}
			promoted, err := tx.ExecContext(ctx, `UPDATE constella_storage_lifecycle SET status='verified',basis='independent-genesis-replay',cursor=$1 WHERE id=true AND status='verifying' AND replay_schema=$2`, cursor, name)
			if err != nil {
				return false, err
			}
			if n, err := promoted.RowsAffected(); err != nil || n != 1 {
				return false, errors.New("snapshot lifecycle changed before promotion")
			}
			return true, tx.Commit()
		}
		if err != nil {
			return false, err
		}
		msg, err := proto.ParseMsg(raw)
		if err != nil {
			return fail(err)
		}
		if _, _, err := chain.AddAt(msg, 0); err != nil {
			if chain.Err() != nil {
				return false, err
			}
			return fail(err)
		}
		if err := ledger.Sync(ctx); err != nil {
			return false, err
		}
		if _, err := admin.ExecContext(ctx, `UPDATE `+table+` SET cursor=$1 WHERE id=true AND status='verifying' AND replay_schema=$2`, seq, name); err != nil {
			return false, err
		}
		cursor = seq
	}
	return false, nil
}

func snapshotBinding(c AuthenticatedState) string { return hex.EncodeToString(c.Commitment[:]) }
