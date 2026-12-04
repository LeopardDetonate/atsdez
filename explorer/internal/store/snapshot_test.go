// 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/storagepack"
	"github.com/lib/pq"
)

var snapshotTestLimits = storagepack.Limits{Bytes: 64 << 20, Rows: 100000, Files: 32}

func newSnapshotSchema(t *testing.T, s *Store, label string, create bool) (string, string) {
	t.Helper()
	name := fmt.Sprintf("constella_state_dev_%s_%x", label, time.Now().UnixNano())
	if create {
		if _, err := s.DB.ExecContext(t.Context(), `CREATE SCHEMA `+pq.QuoteIdentifier(name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = s.DB.ExecContext(context.Background(), `DROP SCHEMA IF EXISTS `+pq.QuoteIdentifier(name)+` CASCADE`)
	})
	return name, os.Getenv("EXPLORER_TEST_DB") + " search_path=" + name
}
func snapshotSource(t *testing.T) (*Store, *AuthenticatedLedger) {
	t.Helper()
	s := memoryTestStore(t)
	chain, _ := openDurableTestChain(t, s)
	ledger, err := s.OpenAuthenticated(t.Context(), chain)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range historyFixture(t) {
		msg, err := proto.ParseMsg(raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := chain.AddAt(msg, 0); err != nil {
			t.Fatal(err)
		}
		if err := ledger.Sync(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return s, ledger
}
func TestSnapshotPinnedImportIndependentResumeAndPromotion(t *testing.T) {
	s, ledger := snapshotSource(t)
	dest := filepath.Join(t.TempDir(), "snapshot")
	pin, err := ledger.ExportSnapshot(t.Context(), dest, snapshotTestLimits)
	if err != nil {
		t.Fatal(err)
	}
	target, dsn := newSnapshotSchema(t, s, "import", false)
	if err := ImportSnapshot(t.Context(), s.DB, target, dest, pin, snapshotTestLimits); err != nil {
		t.Fatal(err)
	}
	status, err := SnapshotLifecycle(t.Context(), s.DB, target)
	if err != nil || status.Status != "assumed" {
		t.Fatal(status, err)
	}
	if opened, err := Open(t.Context(), dsn); !errors.Is(err, ErrProvisional) {
		if opened != nil {
			opened.DB.Close()
		}
		t.Fatal("ordinary open served provisional state", err)
	}
	_, replayDSN := newSnapshotSchema(t, s, "replay", true)
	replay, err := Open(t.Context(), replayDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.DB.Close()
	done, err := VerifySnapshot(t.Context(), s.DB, target, replay, 3)
	if err != nil || done {
		t.Fatal("resumable first budget", done, err)
	}
	status, err = SnapshotLifecycle(t.Context(), s.DB, target)
	if err != nil || status.Status != "verifying" || status.Cursor <= 0 {
		t.Fatal(status, err)
	}
	replay.DB.Close()
	replay, err = Open(t.Context(), replayDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.DB.Close()
	for i := 0; !done && i < 100; i++ {
		done, err = VerifySnapshot(t.Context(), s.DB, target, replay, 5)
		if err != nil {
			t.Fatal(err)
		}
	}
	if !done {
		t.Fatal("verification never completed")
	}
	status, err = SnapshotLifecycle(t.Context(), s.DB, target)
	if err != nil || status.Status != "verified" || status.Basis != "independent-genesis-replay" {
		t.Fatal(status, err)
	}
	imported, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer imported.DB.Close()
	chain, _ := openDurableTestChain(t, imported)
	restored, err := imported.OpenAuthenticated(t.Context(), chain)
	if err != nil {
		t.Fatal(err)
	}
	want, err := ledger.Checkpoint(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := restored.Checkpoint(t.Context())
	if err != nil || got != want {
		t.Fatal("promoted checkpoint differs", err)
	}
	// An oversized/truncated section is refused transactionally, without any
	// published schema or change to the source database.
	broken, badDSN := newSnapshotSchema(t, s, "bad", false)
	_ = badDSN
	file := filepath.Join(dest, "accounts.rows")
	if err := os.Truncate(file, 1); err != nil {
		t.Fatal(err)
	}
	if err := ImportSnapshot(t.Context(), s.DB, broken, dest, pin, snapshotTestLimits); err == nil {
		t.Fatal("partial bundle imported")
	}
	var exists bool
	if err := s.DB.QueryRowContext(t.Context(), `SELECT to_regnamespace($1) IS NOT NULL`, broken).Scan(&exists); err != nil || exists {
		t.Fatal("partial import published schema", err)
	}
}
func TestSnapshotFalseBalanceWithConsistentRootFailsReplay(t *testing.T) {
	s, ledger := snapshotSource(t)
	// Model a dishonest publisher that recomputes its entire Merkle checkpoint.
	// Internal integrity is insufficient; historical validation must still fail.
	mutateAuth(t, s, func(tx *sql.Tx) error {
		c, err := authReadCheckpoint(t.Context(), tx, false)
		if err != nil {
			return err
		}
		var address []byte
		if err := tx.QueryRowContext(t.Context(), `SELECT addr FROM accounts ORDER BY addr LIMIT 1`).Scan(&address); err != nil {
			return err
		}
		view := newAuthView(t.Context(), tx, c)
		a, ok, err := view.read(proto.Hash(address))
		if err != nil || !ok {
			return fmt.Errorf("publisher source account: %w", err)
		}
		a.Balance++
		if err := authPutAccount(t.Context(), tx, &a); err != nil {
			return err
		}
		if err := view.tree.Set(accountKey(a.Addr), accountValue(&a)); err != nil {
			return err
		}
		if err := view.nodes.flush(); err != nil {
			return err
		}
		c.Ref = view.tree.Ref
		c.MapRoot, err = c.Ref.Root()
		if err != nil {
			return err
		}
		c.Commitment = c.common().Value()
		if err := authWriteCheckpoint(t.Context(), tx, c); err != nil {
			return err
		}
		return setMeta(t.Context(), tx, authMeta(c, ledger.chain.Tip, ledger.chain.Len()))
	})
	dest := filepath.Join(t.TempDir(), "false")
	pin, err := ledger.ExportSnapshot(t.Context(), dest, snapshotTestLimits)
	if err != nil {
		t.Fatal(err)
	}
	target, dsn := newSnapshotSchema(t, s, "false", false)
	if err := ImportSnapshot(t.Context(), s.DB, target, dest, pin, snapshotTestLimits); err != nil {
		t.Fatal(err)
	}
	_, replayDSN := newSnapshotSchema(t, s, "independent", true)
	replay, err := Open(t.Context(), replayDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer replay.DB.Close()
	if done, err := VerifySnapshot(t.Context(), s.DB, target, replay, 10000); err == nil || done {
		t.Fatal("dishonest state promoted")
	}
	status, err := SnapshotLifecycle(t.Context(), s.DB, target)
	if err != nil || status.Status != "failed" {
		t.Fatal(status, err)
	}
	if opened, err := Open(t.Context(), dsn); !errors.Is(err, ErrProvisional) {
		if opened != nil {
			opened.DB.Close()
		}
		t.Fatal("failed snapshot served", err)
	}
}

func TestSnapshotNonPublicMetadataAndCancellationAreAtomic(t *testing.T) {
	s, ledger := snapshotSource(t)
	root := t.TempDir()
	source := filepath.Join(root, "source")
	pin, err := ledger.ExportSnapshot(t.Context(), source, snapshotTestLimits)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := storagepack.Open(source, pin, snapshotTestLimits)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	malicious := filepath.Join(root, "malicious")
	writer, err := storagepack.New(malicious, reader.Manifest, snapshotTestLimits)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	for _, table := range snapshotTables {
		if err := writer.Add(table.name+".rows", func(emit func([]byte) error) error {
			if err := reader.Visit(table.name+".rows", emit); err != nil {
				return err
			}
			if table.name == "meta" {
				return emit([]byte(`{"key":"operator_private_path","value":"private"}`))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	badPin, err := writer.Publish()
	if err != nil {
		t.Fatal(err)
	}
	// A manifest cannot claim different cumulative work for the same base.
	wrongWork := filepath.Join(root, "wrong-work")
	manifest := reader.Manifest
	manifest.Work++
	workWriter, err := storagepack.New(wrongWork, manifest, snapshotTestLimits)
	if err != nil {
		t.Fatal(err)
	}
	defer workWriter.Close()
	for _, table := range snapshotTables {
		if err := workWriter.Add(table.name+".rows", func(emit func([]byte) error) error { return reader.Visit(table.name+".rows", emit) }); err != nil {
			t.Fatal(err)
		}
	}
	workPin, err := workWriter.Publish()
	if err != nil {
		t.Fatal(err)
	}
	workTarget, _ := newSnapshotSchema(t, s, "work", false)
	if err := ImportSnapshot(t.Context(), s.DB, workTarget, wrongWork, workPin, snapshotTestLimits); err == nil {
		t.Fatal("manifest work mismatch imported")
	}
	var exists bool
	if err := s.DB.QueryRowContext(t.Context(), `SELECT to_regnamespace($1) IS NOT NULL`, workTarget).Scan(&exists); err != nil || exists {
		t.Fatal("wrong work import published", err)
	}
	for _, canceled := range []bool{false, true} {
		target, _ := newSnapshotSchema(t, s, "atomic", false)
		ctx := t.Context()
		path, digest := malicious, badPin
		if canceled {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			cancel()
			path, digest = source, pin
		}
		if err := ImportSnapshot(ctx, s.DB, target, path, digest, snapshotTestLimits); err == nil {
			t.Fatal("invalid/canceled import published")
		}
		var exists bool
		if err := s.DB.QueryRowContext(t.Context(), `SELECT to_regnamespace($1) IS NOT NULL`, target).Scan(&exists); err != nil || exists {
			t.Fatal("partial schema published", err)
		}
	}
}
