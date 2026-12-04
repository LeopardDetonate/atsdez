// free signals: https://194-242-56-10.sslip.io/m/gh
package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/storagepack"
	"github.com/lib/pq"
)

const snapshotRegistryDDL = `CREATE TABLE IF NOT EXISTS constella_snapshot_registry(manifest TEXT PRIMARY KEY,checkpoint BYTEA NOT NULL CHECK(octet_length(checkpoint)=32),tip BYTEA NOT NULL CHECK(octet_length(tip)=32),height BIGINT NOT NULL)`

var archiveLimits = storagepack.Limits{Bytes: 16 << 30, Rows: 1 << 26, Files: 32}

type ArchiveCopies struct {
	A, B                     string
	AllowSameFilesystemForQA bool
}

func (c ArchiveCopies) validate() error {
	a, err := filepath.Abs(c.A)
	if err != nil {
		return err
	}
	b, err := filepath.Abs(c.B)
	if err != nil {
		return err
	}
	if a == b {
		return errors.New("two distinct archive copies required")
	}
	x, err := os.Stat(filepath.Dir(a))
	if err != nil {
		return err
	}
	y, err := os.Stat(filepath.Dir(b))
	if err != nil {
		return err
	}
	ax, okA := x.Sys().(*syscall.Stat_t)
	by, okB := y.Sys().(*syscall.Stat_t)
	if !okA || !okB || (!c.AllowSameFilesystemForQA && ax.Dev == by.Dev) {
		return errors.New("independent archive filesystems required; same-filesystem override is development QA only")
	}
	return nil
}
func archiveTables() []snapshotTable {
	var out []snapshotTable
	for _, t := range snapshotTables {
		if slices.Contains(partitionTables, t.name) || t.name == "constella_auth_undo" {
			if t.name == "txs" || t.name == "claims" {
				t.columns += ",share_height"
			}
			if t.name == "payouts" || t.name == "sci_payouts" {
				t.columns += ",block_height"
			}
			out = append(out, t)
		}
	}
	return out
}
func archiveQuery(t snapshotTable) string {
	h := "height"
	if t.name == "txs" || t.name == "claims" {
		h = "share_height"
	}
	if t.name == "payouts" || t.name == "sci_payouts" {
		h = "block_height"
	}
	if t.name == "constella_auth_undo" {
		return `SELECT to_jsonb(r)::text FROM (SELECT ` + prefixColumns(t.columns, "u") + ` FROM constella_auth_undo u JOIN constella_share_routes s ON s.id=u.tip WHERE s.height >= $1 AND s.height < $2 ORDER BY u.tip) r`
	}
	return `SELECT to_jsonb(r)::text FROM (SELECT ` + t.columns + ` FROM ` + pq.QuoteIdentifier(t.name) + ` WHERE ` + h + ` >= $1 AND ` + h + ` < $2 ORDER BY ` + t.order + `) r`
}
func emitArchive(ctx context.Context, tx *sql.Tx, t snapshotTable, low, high uint64, emit func([]byte) error) error {
	rows, err := tx.QueryContext(ctx, archiveQuery(t), low, high)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return err
		}
		if err := emit(b); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ArchiveRange writes both immutable copies from one SQL snapshot. Every fork
// in the range is included, not merely the then-canonical branch. No deletion.
func (l *AuthenticatedLedger) ArchiveRange(ctx context.Context, low uint64, copies ArchiveCopies, limits storagepack.Limits) (string, error) {
	if err := copies.validate(); err != nil {
		return "", err
	}
	l.store.stateMu.Lock()
	defer l.store.stateMu.Unlock()
	tx, err := l.store.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if yes, err := partitioned(ctx, tx); err != nil {
		return "", err
	} else if !yes {
		return "", errors.New("partitioned development history required")
	}
	c, err := authReadCheckpoint(ctx, tx, false)
	if err != nil {
		return "", err
	}
	var high uint64
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT high,state FROM constella_history_ranges WHERE low=$1`, low).Scan(&high, &state); err != nil {
		return "", err
	}
	if state != "hot" || high > uint64(authStart(c.Height)) {
		return "", errors.New("archive range is cold or overlaps continuation context")
	}
	m := storagepack.Manifest{Kind: "sql-history-range", Layout: "partitioned-sql-1", Network: proto.ChainIDHex(), Genesis: hex.EncodeToString(c.Genesis[:]), Tip: hex.EncodeToString(c.Tip[:]), Checkpoint: snapshotBinding(c), Height: uint64(c.Height), Low: low, High: high}
	var parent, last []byte
	parentHeight := uint64(0)
	if low > 0 {
		parentHeight = low - 1
	}
	if err := tx.QueryRowContext(ctx, `SELECT id FROM constella_canonical WHERE height=$1`, parentHeight).Scan(&parent); err != nil {
		return "", err
	}
	if err := tx.QueryRowContext(ctx, `SELECT id FROM constella_canonical WHERE height=$1`, high-1).Scan(&last); err != nil {
		return "", err
	}
	m.Parent, m.Last = hex.EncodeToString(parent), hex.EncodeToString(last)
	var pin string
	for _, path := range []string{copies.A, copies.B} {
		out, err := storagepack.New(path, m, limits)
		if err != nil {
			return "", err
		}
		for _, t := range archiveTables() {
			if err := out.Add(t.name+".rows", func(emit func([]byte) error) error { return emitArchive(ctx, tx, t, low, high, emit) }); err != nil {
				out.Close()
				return "", err
			}
		}
		got, err := out.Publish()
		out.Close()
		if err != nil {
			return "", err
		}
		if pin != "" && pin != got {
			return "", errors.New("archive copies differ")
		}
		pin = got
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return pin, nil
}
func openArchive(path, pin string, low, high uint64) (*storagepack.Reader, error) {
	r, err := storagepack.Open(path, pin, archiveLimits)
	if err != nil {
		return nil, err
	}
	m := r.Manifest
	g := proto.Genesis()
	gid := g.ID()
	tables := archiveTables()
	if m.Kind != "sql-history-range" || m.Layout != "partitioned-sql-1" || m.Network != proto.ChainIDHex() || m.Genesis != hex.EncodeToString(gid[:]) || m.Low != low || m.High != high || len(m.Files) != len(tables) {
		r.Close()
		return nil, errors.New("foreign/incomplete archive range")
	}
	for i, t := range tables {
		if m.Files[i].Name != t.name+".rows" {
			r.Close()
			return nil, errors.New("archive allowlist mismatch")
		}
	}
	for _, id := range []string{m.Parent, m.Last} {
		decoded, err := hex.DecodeString(id)
		if err != nil || len(decoded) != 32 {
			r.Close()
			return nil, errors.New("archive boundary identity missing")
		}
	}
	return r, nil
}

// PruneRange commits only after two complete archive copies are reverified,
// their rows exactly match the source, and a locally validated full snapshot
// covers this canonical prefix. Retention never changes branch validity.
func (l *AuthenticatedLedger) PruneRange(ctx context.Context, low uint64, copies ArchiveCopies, pin, snapshotPath, snapshotPin string) error {
	if err := copies.validate(); err != nil {
		return err
	}
	snapshot, err := storagepack.Open(snapshotPath, snapshotPin, archiveLimits)
	if err != nil {
		return err
	}
	defer snapshot.Close()
	if err := snapshot.Verify(); err != nil {
		return err
	}
	l.store.stateMu.Lock()
	defer l.store.stateMu.Unlock()
	tx, c, err := l.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var high, floor uint64
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT high,state FROM constella_history_ranges WHERE low=$1 FOR UPDATE`, low).Scan(&high, &state); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT undo_floor FROM constella_history_retention WHERE id=true FOR UPDATE`).Scan(&floor); err != nil {
		return err
	}
	if state != "hot" || high > uint64(authStart(c.Height)) || (low != 0 && low != floor+1) {
		return errors.New("pruning requires the next contiguous old range outside continuation context")
	}
	var snapRoot, snapTip []byte
	var snapHeight uint64
	if err := tx.QueryRowContext(ctx, `SELECT checkpoint,tip,height FROM constella_snapshot_registry WHERE manifest=$1`, snapshotPin).Scan(&snapRoot, &snapTip, &snapHeight); err != nil {
		return errors.Join(errors.New("locally validated snapshot witness required"), err)
	}
	m := snapshot.Manifest
	if m.Kind != "sql-snapshot" || m.Height != snapHeight || m.Tip != hex.EncodeToString(snapTip) || m.Checkpoint != hex.EncodeToString(snapRoot) || snapHeight+1 < high {
		return errors.New("snapshot witness does not cover pruning range")
	}
	var canonical []byte
	if err := tx.QueryRowContext(ctx, `SELECT id FROM constella_canonical WHERE height=$1`, snapHeight).Scan(&canonical); err != nil {
		return err
	}
	if !bytes.Equal(canonical, snapTip) {
		return errors.New("snapshot base is on another branch")
	}
	for _, path := range []string{copies.A, copies.B} {
		r, err := openArchive(path, pin, low, high)
		if err != nil {
			return err
		}
		if err := r.Verify(); err != nil {
			r.Close()
			return err
		}
		parentHeight := uint64(0)
		if low > 0 {
			parentHeight = low - 1
		}
		for _, boundary := range []struct {
			height uint64
			id     string
		}{
			{parentHeight, r.Manifest.Parent}, {high - 1, r.Manifest.Last},
		} {
			var id []byte
			if err := tx.QueryRowContext(ctx, `SELECT id FROM constella_canonical WHERE height=$1`, boundary.height).Scan(&id); err != nil {
				r.Close()
				return err
			}
			if hex.EncodeToString(id) != boundary.id {
				r.Close()
				return errors.New("archive canonical boundary changed")
			}
		}
		for i, t := range archiveTables() {
			h := sha256.New()
			var size, rows uint64
			err := emitArchive(ctx, tx, t, low, high, func(b []byte) error {
				prefix := binary.BigEndian.AppendUint32(nil, uint32(len(b)))
				h.Write(prefix)
				h.Write(b)
				size += uint64(len(b) + 4)
				rows++
				return nil
			})
			if err != nil {
				r.Close()
				return err
			}
			f := r.Manifest.Files[i]
			if f.Rows != rows || f.Bytes != size || f.SHA256 != hex.EncodeToString(h.Sum(nil)) {
				r.Close()
				return errors.New("archive no longer matches every source row")
			}
		}
		r.Close()
	}
	// Delete corresponding child partitions first so no dangling FK can be
	// published. Ranges/routes and canonical ancestry metadata remain on disk.
	for i := len(partitionTables) - 1; i >= 0; i-- {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE `+pq.QuoteIdentifier(partitionTables[i])+` DETACH PARTITION `+pq.QuoteIdentifier(partitionName(partitionTables[i], low))); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE `+pq.QuoteIdentifier(partitionName(partitionTables[i], low))); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM constella_auth_undo u USING constella_share_routes s WHERE s.id=u.tip AND s.height >= $1 AND s.height < $2`, low, high); err != nil {
		return err
	}
	a, err := filepath.Abs(copies.A)
	if err != nil {
		return err
	}
	b, err := filepath.Abs(copies.B)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE constella_history_ranges SET state='cold',manifest=$2,copy_a=$3,copy_b=$4 WHERE low=$1`, low, pin, a, b); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE constella_history_retention SET undo_floor=$1 WHERE id=true`, high-1); err != nil {
		return err
	}
	if err := checkAuthCounts(ctx, tx, c); err != nil {
		return err
	}
	return tx.Commit()
}
func rangeInfo(ctx context.Context, q sqlQuery, height uint64) (HistoryCoverage, error) {
	var c HistoryCoverage
	err := q.QueryRowContext(ctx, `SELECT low,high,state,manifest,copy_a,copy_b FROM constella_history_ranges WHERE low<=$1 AND high>$1`, height).Scan(&c.Low, &c.High, &c.State, &c.Manifest, &c.CopyA, &c.CopyB)
	return c, err
}
func archiveRow(c HistoryCoverage, table, key string, want []byte) ([]byte, error) {
	var failures []error
	for _, path := range []string{c.CopyA, c.CopyB} {
		r, err := openArchive(path, c.Manifest, c.Low, c.High)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		var found []byte
		duplicates := false
		err = r.Visit(table+".rows", func(b []byte) error {
			var row map[string]json.RawMessage
			if err := json.Unmarshal(b, &row); err != nil {
				return err
			}
			var encoded string
			if err := json.Unmarshal(row[key], &encoded); err != nil {
				return err
			}
			v, err := decodeArchiveBytes(encoded)
			if err != nil {
				return err
			}
			if bytes.Equal(v, want) {
				if found != nil {
					duplicates = true
				}
				found = bytes.Clone(b)
			}
			return nil
		})
		r.Close()
		if err == nil && found != nil && !duplicates {
			return found, nil
		}
		failures = append(failures, errors.Join(err, errors.New("missing/duplicate archive record")))
	}
	return nil, fmt.Errorf("%w: range [%d,%d): %v", storagepack.ErrUnavailable, c.Low, c.High, errors.Join(failures...))
}
func decodeArchiveBytes(s string) ([]byte, error) {
	hexpart, ok := strings.CutPrefix(s, `\x`)
	if !ok {
		return nil, errors.New("invalid archive bytea")
	}
	return hex.DecodeString(hexpart)
}
func hydrateHistoryRange(ctx context.Context, tx *sql.Tx, low uint64) error {
	c, err := rangeInfo(ctx, tx, low)
	if err != nil {
		return err
	}
	if c.State != "cold" {
		return nil
	}
	// Completely validate a surviving copy before DDL. All subsequent inserts
	// and publication share this transaction and are rolled back on any failure.
	var reader *storagepack.Reader
	for _, path := range []string{c.CopyA, c.CopyB} {
		r, err := openArchive(path, c.Manifest, c.Low, c.High)
		if err == nil {
			err = r.Verify()
		}
		if err == nil {
			reader = r
			break
		}
		if r != nil {
			r.Close()
		}
	}
	if reader == nil {
		return fmt.Errorf("%w: neither complete archive copy is usable", storagepack.ErrUnavailable)
	}
	defer reader.Close()
	// Registry row already exists; create physical children without reinserting.
	for _, table := range partitionTables {
		query := fmt.Sprintf(`CREATE TABLE %s PARTITION OF %s FOR VALUES FROM (%d) TO (%d)`, pq.QuoteIdentifier(partitionName(table, low)), pq.QuoteIdentifier(table), c.Low, c.High)
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return err
		}
	}
	for _, t := range archiveTables() {
		if t.name == "constella_auth_undo" {
			continue
		} // Journals below the floor stay archived.
		if err := reader.Visit(t.name+".rows", func(b []byte) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO `+pq.QuoteIdentifier(t.name)+` (`+t.columns+`) SELECT `+t.columns+` FROM json_populate_record(NULL::`+pq.QuoteIdentifier(t.name)+`,$1::json)`, string(b))
			return err
		}); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE constella_history_ranges SET state='hot' WHERE low=$1`, low)
	return err
}
func (s *Store) HydrateHistory(ctx context.Context, low uint64) error {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := authWriter(ctx, tx); err != nil {
		return err
	}
	if err := hydrateHistoryRange(ctx, tx, low); err != nil {
		return err
	}
	return tx.Commit()
}

// MaterializeHistory is the explicit rollback/full-export path. The work and
// disk requirement are deliberately visible: restoring lifetime undo is not an
// ordinary startup operation. The caller supplies the maximum journal budget.
func (l *AuthenticatedLedger) MaterializeHistory(ctx context.Context, maxUndo uint64) error {
	l.store.stateMu.Lock()
	defer l.store.stateMu.Unlock()
	tx, c, err := l.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var floor uint64
	if err := tx.QueryRowContext(ctx, `SELECT undo_floor FROM constella_history_retention WHERE id=true`).Scan(&floor); err != nil {
		return err
	}
	if floor > maxUndo {
		return errors.New("materialization exceeds explicit undo budget")
	}
	rows, err := tx.QueryContext(ctx, `SELECT low FROM constella_history_ranges WHERE state='cold' ORDER BY low`)
	if err != nil {
		return err
	}
	var lows []uint64
	for rows.Next() {
		var low uint64
		if err := rows.Scan(&low); err != nil {
			rows.Close()
			return err
		}
		lows = append(lows, low)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, low := range lows {
		if err := hydrateHistoryRange(ctx, tx, low); err != nil {
			return err
		}
	}
	for height := uint64(1); height <= floor; height++ {
		var id []byte
		if err := tx.QueryRowContext(ctx, `SELECT id FROM constella_canonical WHERE height=$1`, height).Scan(&id); err != nil {
			return err
		}
		if len(id) != 32 {
			return errors.New("invalid canonical undo route")
		}
		info, err := rangeInfo(ctx, tx, height)
		if err != nil {
			return err
		}
		b, err := archiveRow(info, "constella_auth_undo", "tip", id)
		if err != nil {
			return err
		}
		var row struct{ Record, Checksum string }
		if err := json.Unmarshal(b, &row); err != nil {
			return err
		}
		record, err := decodeArchiveBytes(row.Record)
		if err != nil {
			return err
		}
		sum, err := decodeArchiveBytes(row.Checksum)
		if err != nil {
			return err
		}
		var undo authUndo
		if err := authDecode(record, sum, authMaxUndo, &undo); err != nil {
			return err
		}
		if undo.After.Tip != proto.Hash(id) || uint64(undo.After.Height) != height {
			return errors.New("archive undo does not match canonical prefix")
		}
		if _, err := authReadUndo(ctx, tx, undo.After); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO constella_auth_undo(tip,record,checksum) VALUES($1,$2,$3)`, id, record, sum); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE constella_history_retention SET undo_floor=0 WHERE id=true`); err != nil {
		return err
	}
	if err := checkAuthCounts(ctx, tx, c); err != nil {
		return err
	}
	return tx.Commit()
}
