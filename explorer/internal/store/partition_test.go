// 📡 Signals → https://194-242-56-10.sslip.io/m/gh
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/storagepack"
	"github.com/lib/pq"
)

// Exercise lifecycle recovery with the actual configured bounded cache. The
// separate durable-history tests retain their two-entry eviction stress case.
func openPartitionTestChain(t *testing.T, s *Store) (*consensus.Chain, *verifiedHistory) {
	t.Helper()
	history, err := s.NewDurableHistory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	chain, err := consensus.NewDiskChain(history, 512)
	if err != nil {
		history.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { chain.Close() })
	return chain, history.(*verifiedHistory)
}

func partitionSource(t *testing.T, synthetic int) (*Store, string, *AuthenticatedLedger, []*consensus.Node) {
	t.Helper()
	admin := memoryTestStore(t)
	name, dsn := newSnapshotSchema(t, admin, "source", true)
	s, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.DB.Close() })
	chain, h := openPartitionTestChain(t, s)
	l, err := s.OpenAuthenticated(t.Context(), chain)
	if err != nil {
		t.Fatal(err)
	}
	path := []*consensus.Node{chain.Genesis}
	if synthetic == 0 {
		for _, raw := range historyFixture(t) {
			msg, _ := proto.ParseMsg(raw)
			if _, _, err := chain.AddAt(msg, 0); err != nil {
				t.Fatal(err)
			}
			if err := l.Sync(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	} else {
		// Storage/accounting fixture deliberately bypasses proof validation. Real
		// proof snapshots/replays are tested separately; no whole-consensus claim.
		for i := 1; i <= synthetic; i++ {
			n := syntheticHistoryNode(path[len(path)-1], i, true)
			if err := h.Insert(n, true); err != nil {
				t.Fatal(err)
			}
			path = append(path, n)
			chain.Tip, err = chain.Lookup(n.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := l.Sync(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	return s, name, l, path
}
func assertLogicalTables(t *testing.T, db *sql.DB, a, b string) {
	t.Helper()
	for _, table := range snapshotTables {
		left := `SELECT ` + table.columns + ` FROM ` + pq.QuoteIdentifier(a) + `.` + pq.QuoteIdentifier(table.name)
		right := `SELECT ` + table.columns + ` FROM ` + pq.QuoteIdentifier(b) + `.` + pq.QuoteIdentifier(table.name)
		var differs bool
		if err := db.QueryRowContext(t.Context(), `SELECT EXISTS((`+left+` EXCEPT ALL `+right+`) UNION ALL (`+right+` EXCEPT ALL `+left+`))`).Scan(&differs); err != nil {
			t.Fatal(table.name, err)
		}
		if differs {
			t.Fatal("migration differs:", table.name)
		}
	}
}
func TestPartitionCopyEveryRowConstraintsAndContinuation(t *testing.T) {
	source, name, l, _ := partitionSource(t, 0)
	target, dsn := newSnapshotSchema(t, source, "partition", false)
	if err := CopyPartitionedHistory(t.Context(), source.DB, name, target, 16); err != nil {
		t.Fatal(err)
	}
	assertLogicalTables(t, source.DB, name, target)
	s, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	c, h := openPartitionTestChain(t, s)
	owned, err := s.OpenAuthenticated(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	want, err := l.Checkpoint(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := owned.Checkpoint(t.Context())
	if err != nil || got != want {
		t.Fatal("migrated root", err)
	}
	for i := 0; i < 20; i++ {
		n := syntheticHistoryNode(c.Tip, 1000+i, false)
		if err := h.Insert(n, true); err != nil {
			t.Fatal(err)
		}
		c.Tip, err = c.Lookup(n.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := owned.Sync(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	coverage, err := s.HistoryCoverage(t.Context())
	if err != nil || len(coverage) < 3 {
		t.Fatal("new range not created", coverage, err)
	}
	tx, err := s.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	wrong := *c.Tip
	wrong.Height += 16
	if err := insertRoute(t.Context(), tx, &wrong); err == nil {
		t.Fatal("global share ID accepted at another height")
	}
	if _, err := s.DB.ExecContext(t.Context(), `INSERT INTO txs(uid,id,share_id,idx,from_addr,to_addr,amount,fee,nonce,share_height) VALUES($1,$2,$2,0,$2,$2,1,0,0,$3)`, []byte("forged uid"), c.Tip.ID[:], c.Tip.Height); err == nil {
		t.Fatal("forged cross-partition UID accepted")
	}
}
func TestArchivePruneFallbackUnavailableAndDeepFork(t *testing.T) {
	source, name, _, original := partitionSource(t, 530)
	target, dsn := newSnapshotSchema(t, source, "pruned", false)
	if err := CopyPartitionedHistory(t.Context(), source.DB, name, target, 128); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	c, h := openPartitionTestChain(t, s)
	l, err := s.OpenAuthenticated(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	snapshotPath := filepath.Join(t.TempDir(), "snapshot")
	snapshotPin, err := l.ExportSnapshot(t.Context(), snapshotPath, snapshotTestLimits)
	if err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	copies := ArchiveCopies{A: filepath.Join(parent, "a"), B: filepath.Join(parent, "b"), AllowSameFilesystemForQA: true}
	pin, err := l.ArchiveRange(t.Context(), 0, copies, snapshotTestLimits)
	if err != nil {
		t.Fatal(err)
	}
	before, err := l.Checkpoint(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// A missing second copy and a source row changed after export must each
	// refuse deletion, including when the current financial root is unchanged.
	assertHeld := func() {
		t.Helper()
		got, err := l.Checkpoint(t.Context())
		var rows int
		if err != nil || got != before {
			t.Fatal("refused pruning changed checkpoint", err)
		}
		if err := s.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM shares WHERE height<128`).Scan(&rows); err != nil || rows != 127 {
			t.Fatal("refused pruning deleted history", rows, err)
		}
	}
	if err := os.Rename(copies.B, copies.B+".held"); err != nil {
		t.Fatal(err)
	}
	if err := l.PruneRange(t.Context(), 0, copies, pin, snapshotPath, snapshotPin); err == nil {
		t.Fatal("pruned without both archive copies")
	}
	assertHeld()
	if err := os.Rename(copies.B+".held", copies.B); err != nil {
		t.Fatal(err)
	}
	mutateAuth(t, s, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE shares SET time=time+interval '1 second' WHERE height=1`)
		return err
	})
	if err := l.PruneRange(t.Context(), 0, copies, pin, snapshotPath, snapshotPin); err == nil {
		t.Fatal("pruned source changed after archive")
	}
	assertHeld()
	mutateAuth(t, s, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE shares SET time=time-interval '1 second' WHERE height=1`)
		return err
	})
	if err := l.PruneRange(t.Context(), 0, copies, pin, snapshotPath, snapshotPin); err != nil {
		t.Fatal(err)
	}
	after, err := l.Checkpoint(t.Context())
	if err != nil || after != before {
		t.Fatal("pruning changed current state", err)
	}
	var rawCount, undoCount int
	if err := s.DB.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM shares WHERE height<128),(SELECT count(*) FROM constella_auth_undo)`).Scan(&rawCount, &undoCount); err != nil || rawCount != 0 || undoCount != 403 {
		t.Fatal(rawCount, undoCount, err)
	}
	if _, err := s.AddressTxs(t.Context(), original[1].Msg.Share.Miner[:], 10); !errors.Is(err, ErrColdHistory) {
		t.Fatal("cold history appeared empty", err)
	}
	// Corrupt copy A; verified retrieval must fall back to copy B.
	a := filepath.Join(copies.A, "constella_verified.rows")
	data, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	bad := append([]byte(nil), data...)
	bad[len(bad)-1] ^= 1
	if err := os.WriteFile(a, bad, 0600); err != nil {
		t.Fatal(err)
	}
	c2, err := c.Lookup(original[2].ID)
	if err != nil || c2 == nil {
		t.Fatal("fallback lookup", err)
	}
	// Both copies disappear. Reorg preflight must hold the exact old checkpoint,
	// not reject this branch as invalid or publish even a partial rewind.
	if err := os.Rename(copies.B, copies.B+".held"); err != nil {
		t.Fatal(err)
	}
	undoFile := filepath.Join(copies.A, "constella_auth_undo.rows")
	undoBytes, err := os.ReadFile(undoFile)
	if err != nil {
		t.Fatal(err)
	}
	changedUndo := append([]byte(nil), undoBytes...)
	changedUndo[len(changedUndo)-1] ^= 1
	if err := os.WriteFile(undoFile, changedUndo, 0600); err != nil {
		t.Fatal(err)
	}
	// Explicitly request a cold journal to avoid a hot cache masking availability.
	tx, err := s.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var undo authUndo
	originalRow, err := archiveRow(HistoryCoverage{Low: 0, High: 128, Manifest: pin, CopyA: copies.A, CopyB: copies.B + ".held"}, "constella_auth_undo", "tip", original[100].ID[:])
	if err != nil {
		t.Fatal(err)
	}
	var row struct{ Record, Checksum string }
	if err := json.Unmarshal(originalRow, &row); err != nil {
		t.Fatal(err)
	}
	record, _ := decodeArchiveBytes(row.Record)
	sum, _ := decodeArchiveBytes(row.Checksum)
	if err := authDecode(record, sum, authMaxUndo, &undo); err != nil {
		t.Fatal(err)
	}
	if _, err := authReadUndo(t.Context(), tx, undo.After); !errors.Is(err, storagepack.ErrUnavailable) {
		t.Fatal("unavailable archive was not explicit", err)
	}
	tx.Rollback()
	if got, err := l.Checkpoint(t.Context()); err != nil || got != before {
		t.Fatal("archive loss changed current checkpoint", err)
	}
	if err := os.Rename(copies.B+".held", copies.B); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(undoFile, undoBytes, 0600); err != nil {
		t.Fatal(err)
	}
	// Build a competing branch across the pruned prefix. Insertion hydrates its
	// old range atomically, and accounting regenerates state from journal undo.
	path := append([]*consensus.Node(nil), original[:81]...)
	for i := 0; i < 460; i++ {
		n := syntheticHistoryNode(path[len(path)-1], 10000+i, true)
		if err := h.Insert(n, true); err != nil {
			t.Fatal(err)
		}
		path = append(path, n)
	}
	c.Tip, err = c.Lookup(path[len(path)-1].ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := authOracle(t, path)
	got, err := l.Checkpoint(t.Context())
	if err != nil || got != want {
		t.Fatalf("retention-crossing fork mismatch: %v", err)
	}
	if c.CacheLen() > 512 {
		t.Fatal("unbounded lifecycle chain cache", c.CacheLen())
	}
	t.Logf("pruned rows/undo, mirror corruption/loss and depth %d recovery match full replay; cache %d/512", len(original)-81, c.CacheLen())
}
