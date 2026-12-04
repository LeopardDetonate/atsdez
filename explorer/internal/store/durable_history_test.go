package store

import (
	"bytes"
	"testing"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
)

func openDurableTestChain(t *testing.T, s *Store) (*consensus.Chain, *verifiedHistory) {
	t.Helper()
	history, err := s.NewDurableHistory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	chain, err := consensus.NewDiskChain(history, 2)
	if err != nil {
		_ = history.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = chain.Close() })
	return chain, history.(*verifiedHistory)
}

func TestDurableHistoryRefusesLostWriterSession(t *testing.T) {
	s := memoryTestStore(t)
	chain, history := openDurableTestChain(t, s)
	if err := history.Check(); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := history.conn.QueryRowContext(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	var terminated bool
	if err := s.DB.QueryRowContext(t.Context(), `SELECT pg_terminate_backend($1)`, pid).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate own fixture session: %v", err)
	}
	if err := history.Check(); err == nil || chain.Err() == nil {
		t.Fatal("lost exclusive-writer session was silently replaced")
	}
	_ = chain.Close()
	_, replacement := openDurableTestChain(t, s)
	if err := replacement.Check(); err != nil {
		t.Fatal(err)
	}
}

func TestDurableHistoryRestoresWithoutRevalidatingOldProofs(t *testing.T) {
	s := memoryTestStore(t)
	chain, history := openDurableTestChain(t, s)
	oracle := consensus.NewChain()
	for _, raw := range historyFixture(t) {
		m, _ := proto.ParseMsg(raw)
		if _, _, err := chain.AddAt(m, 0); err != nil {
			t.Fatal(err)
		}
		m, _ = proto.ParseMsg(raw)
		if _, _, err := oracle.AddAt(m, 0); err != nil {
			t.Fatal(err)
		}
	}
	if history.RawCursor() < int64(chain.Len()-1) {
		t.Fatal("raw input was not durably committed with proof acceptance")
	}
	var indexed int
	if err := history.conn.QueryRowContext(t.Context(), `SELECT count(*) FROM constella_verified`).Scan(&indexed); err != nil || indexed != chain.Len()-1 {
		t.Fatalf("temporary initialization tables shadow durable history: %d %v", indexed, err)
	}
	if err := chain.Close(); err != nil {
		t.Fatal(err)
	}
	// A restart must not insert or reconstruct this already validated index.
	if _, err := s.DB.ExecContext(t.Context(), `CREATE FUNCTION refuse_revalidation() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'unexpected proof replay'; END $$;
		CREATE TRIGGER refuse_revalidation BEFORE INSERT ON constella_verified FOR EACH ROW EXECUTE FUNCTION refuse_revalidation()`); err != nil {
		t.Fatal(err)
	}
	restored, _ := openDurableTestChain(t, s)
	if restored.Len() != oracle.Len() || restored.Tip.ID != oracle.Tip.ID || restored.Tip.Work != oracle.Tip.Work || restored.CacheLen() > 2 {
		t.Fatal("durable restart changed chain identity, work, count, or cache bound")
	}
	compareHistoryLocators(t, restored, oracle)
	for _, raw := range historyFixture(t) {
		m, _ := proto.ParseMsg(raw)
		var saved []byte
		id := m.Share.ID()
		if err := s.DB.QueryRowContext(t.Context(), `SELECT raw FROM shares WHERE id=$1`, id[:]).Scan(&saved); err != nil || !bytes.Equal(saved, raw) {
			t.Fatalf("raw/proof atomicity changed persisted history: %v", err)
		}
	}
}

func TestDurableHistoryFailedAcceptanceRollsBackRawAndProgress(t *testing.T) {
	s := memoryTestStore(t)
	chain, history := openDurableTestChain(t, s)
	if _, err := s.DB.ExecContext(t.Context(), `CREATE FUNCTION refuse_durable_tip() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.height>0 THEN RAISE EXCEPTION 'injected disk/write failure'; END IF; RETURN NEW; END $$;
		CREATE TRIGGER refuse_durable_tip BEFORE INSERT ON constella_canonical FOR EACH ROW EXECUTE FUNCTION refuse_durable_tip()`); err != nil {
		t.Fatal(err)
	}
	m, _ := proto.ParseMsg(historyFixture(t)[0])
	if _, _, err := chain.AddAt(m, 0); err == nil {
		t.Fatal("accepted failed durable transaction")
	}
	var raws, verified int
	if err := s.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM shares`).Scan(&raws); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM constella_verified`).Scan(&verified); err != nil {
		t.Fatal(err)
	}
	if raws != 0 || verified != 0 || chain.Len() != 1 || history.RawCursor() != 0 {
		t.Fatal("failed transaction exposed partial source/index/progress")
	}
	if err := chain.Close(); err != nil {
		t.Fatal(err)
	}
	restored, _ := openDurableTestChain(t, s)
	if restored.Tip.ID != restored.Genesis.ID || restored.Len() != 1 {
		t.Fatal("restart after failed commit changed the last complete state")
	}
}

func TestDurableHistoryRejectsConcurrentWriterAndCorruptProgress(t *testing.T) {
	s := memoryTestStore(t)
	chain, _ := openDurableTestChain(t, s)
	if duplicate, err := s.NewDurableHistory(t.Context()); err == nil {
		_ = duplicate.Close()
		t.Fatal("two durable writers acquired the same schema")
	}
	if err := chain.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(t.Context(), `UPDATE constella_history_state SET known=known+1`); err != nil {
		t.Fatal(err)
	}
	history, err := s.NewDurableHistory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer history.Close()
	if _, err := consensus.NewDiskChain(history, 2); err == nil {
		t.Fatal("accepted corrupt recovery progress or silently reset history")
	}
	var known int
	if err := s.DB.QueryRowContext(t.Context(), `SELECT known FROM constella_history_state`).Scan(&known); err != nil || known != 2 {
		t.Fatal("recovery refusal overwrote diagnostic evidence")
	}
}
