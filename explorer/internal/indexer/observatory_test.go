package indexer

import (
	"database/sql"
	"encoding/hex"
	"testing"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/observatory"
	"github.com/craigderington/constella/explorer/internal/p2p"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/store"
)

func TestObservatoryFailedAppendPublishesNoCanonicalSuccess(t *testing.T) {
	db, err := sql.Open("postgres", "")
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	x := New(&store.Store{DB: db}, p2p.New("unused:1"))
	x.accounting, err = consensus.NewAccumulator(x.chain.Genesis, consensus.Build(checkedPath(t, x.chain)))
	if err != nil {
		t.Fatal(err)
	}
	x.ledger = x.accounting.Ledger()
	h := observatory.New()
	x.Observe(h)
	h.Commit(hex.EncodeToString(x.chain.Genesis.ID[:]), 0, nil, true)
	before := h.Snapshot().Cursor
	m, err := proto.ParseMsg(replayFixture(t)[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = x.chain.AddAt(m, 0); err != nil {
		t.Fatal(err)
	}
	x.dirty = true
	x.flush(t.Context())
	if h.Snapshot().Cursor != before || x.accounting.Tip().Height != 0 {
		t.Fatal("failed accounting produced a successful Observatory update")
	}
}

func TestObservatorySQLCommitFailureAndRealFork(t *testing.T) {
	s := indexerMemoryStore(t)
	x := newRecoveryTestIndexer(t, s)
	h := observatory.New()
	x.Observe(h)
	refresh := func() {
		t.Helper()
		p, err := s.ObservatorySnapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		h.Commit(p.Tip, p.Height, p.Proofs, true)
	}
	refresh()
	initial := h.Snapshot().Tip
	raw := forkFirstFixture(t)[0]
	x.onShare(t.Context(), raw)
	if _, err := s.DB.ExecContext(t.Context(), `CREATE FUNCTION obs_fail_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected commit failure'; END $$;
	CREATE TRIGGER obs_fail_commit BEFORE UPDATE ON constella_ledger_state FOR EACH ROW EXECUTE FUNCTION obs_fail_commit()`); err != nil {
		t.Fatal(err)
	}
	if err := x.flushRecovery(t.Context()); err == nil {
		t.Fatal("SQL fault not exercised")
	}
	refresh()
	if h.Snapshot().Tip != initial || h.Snapshot().Height != 0 {
		t.Fatal("uncommitted proof leaked into canonical sky")
	}
	if _, err := s.DB.ExecContext(t.Context(), `DROP TRIGGER obs_fail_commit ON constella_ledger_state; DROP FUNCTION obs_fail_commit()`); err != nil {
		t.Fatal(err)
	}
	reorg := false
	for _, raw := range forkFirstFixture(t) {
		x.onShare(t.Context(), raw)
		if err := x.finishRecoveryTail(t.Context()); err != nil {
			t.Fatal(err)
		}
		cursor := h.Snapshot().Cursor
		refresh()
		for _, frame := range h.After(cursor) {
			if frame.Kind == "reorg" {
				reorg = true
			}
		}
		if h.Snapshot().Tip != hex.EncodeToString(x.accounting.Tip().ID[:]) {
			t.Fatal("sky differs from committed accounting")
		}
	}
	if !reorg {
		t.Fatal("real fork did not retract canonical sky contributions")
	}
	if _, err := s.DB.ExecContext(t.Context(), `UPDATE meta SET value='ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff' WHERE key='tip'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ObservatorySnapshot(t.Context()); err == nil {
		t.Fatal("mismatched public rows were served as a committed window")
	}
}
