// free signals: https://194-242-56-10.sslip.io/m/gh
package indexer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"reflect"
	"testing"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/p2p"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/store"
)

func TestRecoveryOfflineImportAndResume(t *testing.T) {
	s := indexerMemoryStore(t)
	x := newRecoveryTestIndexer(t, s)
	oracle := consensus.NewChain()
	var input bytes.Buffer
	for _, raw := range replayFixture(t) {
		if err := binary.Write(&input, binary.LittleEndian, uint16(len(raw))); err != nil {
			t.Fatal(err)
		}
		input.Write(raw)
		addRecoveryOracle(t, oracle, raw)
	}
	data := input.Bytes()
	if _, err := x.ImportRecovery(t.Context(), bytes.NewReader(data[:len(data)-1])); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated source accepted: %v", err)
	}
	if err := x.Close(); err != nil {
		t.Fatal(err)
	}
	x = newRecoveryTestIndexer(t, s)
	if count, err := x.ImportRecovery(t.Context(), bytes.NewReader(data)); err != nil || count != len(replayFixture(t)) {
		t.Fatalf("resume: %d %v", count, err)
	}
	assertRecoveryLedger(t, x, oracle)
	if _, err := x.ImportRecovery(t.Context(), bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	assertRecoveryLedger(t, x, oracle)
}

func newRecoveryTestIndexer(t *testing.T, s *store.Store) *Indexer {
	t.Helper()
	x, err := NewRecoverable(t.Context(), s, p2p.New("unused:7043"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = x.Close() })
	if err := x.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	return x
}

func assertRecoveryLedger(t *testing.T, x *Indexer, oracle *consensus.Chain) {
	t.Helper()
	full := consensus.Build(checkedPath(t, oracle))
	full.Payouts, full.SciPayouts, full.Applied, full.SciPayable = nil, nil, nil, nil
	if x.dirty || x.accounting.Tip().ID != oracle.Tip.ID || x.chain.Tip.ID != oracle.Tip.ID || x.chain.Len() != oracle.Len() || !reflect.DeepEqual(x.ledger, full) {
		t.Fatal("resumed state differs from independent full proof/accounting replay")
	}
}

func addRecoveryOracle(t *testing.T, oracle *consensus.Chain, raw []byte) {
	t.Helper()
	m, err := proto.ParseMsg(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, missing, err := oracle.AddAt(m, 0); err != nil || missing != nil {
		t.Fatalf("fixture ordering/validation: %v %v", err, missing)
	}
}

func TestRecoverableIndexerRestartSkipsValidatedHistory(t *testing.T) {
	s := indexerMemoryStore(t)
	x := newRecoveryTestIndexer(t, s)
	oracle := consensus.NewChain()
	for _, raw := range replayFixture(t) {
		x.onShare(t.Context(), raw)
		addRecoveryOracle(t, oracle, raw)
		if err := x.finishRecoveryTail(t.Context()); err != nil {
			t.Fatal(err)
		}
		assertRecoveryLedger(t, x, oracle)
	}
	if err := x.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(t.Context(), `CREATE FUNCTION forbid_old_proof_replay() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'old proof replay attempted'; END $$;
		CREATE TRIGGER forbid_old_proof_replay BEFORE INSERT ON constella_verified FOR EACH ROW EXECUTE FUNCTION forbid_old_proof_replay()`); err != nil {
		t.Fatal(err)
	}
	restored, err := NewRecoverable(t.Context(), s, p2p.New("unused:7043"))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var progress []LoadProgress
	if err := restored.LoadWithProgress(t.Context(), func(p LoadProgress) { progress = append(progress, p) }); err != nil {
		t.Fatal(err)
	}
	assertRecoveryLedger(t, restored, oracle)
	if len(progress) == 0 || progress[len(progress)-1].Processed != 0 || restored.chain.CacheLen() > 512 {
		t.Fatal("normal restart revisited old history or exceeded the cache bound")
	}
	if s.DB.Stats().MaxOpenConnections != 12 {
		t.Fatal("Explorer connection budget is unbounded")
	}
}

func TestRecoverableIndexerRecoversProofAheadOfLedger(t *testing.T) {
	s := indexerMemoryStore(t)
	x := newRecoveryTestIndexer(t, s)
	oracle := consensus.NewChain()
	for _, raw := range replayFixture(t) {
		x.onShare(t.Context(), raw)
		addRecoveryOracle(t, oracle, raw)
	}
	if x.accounting.Tip().Height != 0 || x.chain.Tip.Height == 0 {
		t.Fatal("test did not leave a committed proof suffix ahead of accounting")
	}
	if err := x.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(t.Context(), `CREATE FUNCTION forbid_saved_proofs() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'saved proofs were revalidated'; END $$;
		CREATE TRIGGER forbid_saved_proofs BEFORE INSERT ON constella_verified FOR EACH ROW EXECUTE FUNCTION forbid_saved_proofs()`); err != nil {
		t.Fatal(err)
	}
	restored := newRecoveryTestIndexer(t, s)
	assertRecoveryLedger(t, restored, oracle)
}

func TestRecoverableIndexerFailedLedgerCommitResumesExactlyOnce(t *testing.T) {
	s := indexerMemoryStore(t)
	x := newRecoveryTestIndexer(t, s)
	oracle := consensus.NewChain()
	raw := replayFixture(t)[0]
	x.onShare(t.Context(), raw)
	addRecoveryOracle(t, oracle, raw)
	if _, err := s.DB.ExecContext(t.Context(), `CREATE FUNCTION fail_recovery_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected late commit failure'; END $$;
		CREATE TRIGGER fail_recovery_commit BEFORE UPDATE ON constella_ledger_state FOR EACH ROW EXECUTE FUNCTION fail_recovery_commit()`); err != nil {
		t.Fatal(err)
	}
	if err := x.flushRecovery(t.Context()); err == nil {
		t.Fatal("late failed ledger transaction succeeded")
	}
	if x.accounting.Tip().Height != 0 || len(x.ledger.Accounts) != 0 {
		t.Fatal("failed transaction published speculative credits")
	}
	if err := x.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(t.Context(), `DROP TRIGGER fail_recovery_commit ON constella_ledger_state; DROP FUNCTION fail_recovery_commit()`); err != nil {
		t.Fatal(err)
	}
	restored := newRecoveryTestIndexer(t, s)
	assertRecoveryLedger(t, restored, oracle)
	if err := restored.Close(); err != nil {
		t.Fatal(err)
	}
	again := newRecoveryTestIndexer(t, s)
	assertRecoveryLedger(t, again, oracle)
}

func forkFirstFixture(t *testing.T) [][]byte {
	t.Helper()
	records := replayFixture(t)
	byID := map[proto.Hash][]byte{}
	for _, raw := range records {
		m, err := proto.ParseMsg(raw)
		if err != nil {
			t.Fatal(err)
		}
		byID[m.Share.ID()] = raw
	}
	last, _ := proto.ParseMsg(records[len(records)-1])
	var first [][]byte
	seen := map[proto.Hash]bool{}
	for id := last.Share.ID(); byID[id] != nil; {
		raw := byID[id]
		first = append(first, raw)
		seen[id] = true
		m, _ := proto.ParseMsg(raw)
		id = m.Share.Prev
	}
	for i, j := 0, len(first)-1; i < j; i, j = i+1, j-1 {
		first[i], first[j] = first[j], first[i]
	}
	for _, raw := range records {
		m, _ := proto.ParseMsg(raw)
		if !seen[m.Share.ID()] {
			first = append(first, raw)
		}
	}
	return first
}

func TestRecoverableIndexerReorgUsesDurableUndo(t *testing.T) {
	s := indexerMemoryStore(t)
	x := newRecoveryTestIndexer(t, s)
	oracle := consensus.NewChain()
	reorgs := 0
	for _, raw := range forkFirstFixture(t) {
		before := oracle.Tip.ID
		addRecoveryOracle(t, oracle, raw)
		if oracle.Tip.ID != before && oracle.Tip.Msg.Share.Prev != before {
			reorgs++
		}
		x.onShare(t.Context(), raw)
		if err := x.finishRecoveryTail(t.Context()); err != nil {
			t.Fatal(err)
		}
		assertRecoveryLedger(t, x, oracle)
	}
	if reorgs == 0 {
		t.Fatal("fixture did not exercise a winning reorganization")
	}
	if err := x.Close(); err != nil {
		t.Fatal(err)
	}
	restored := newRecoveryTestIndexer(t, s)
	assertRecoveryLedger(t, restored, oracle)
}

func TestRecoverableIndexerRejectsCorruptAccounts(t *testing.T) {
	s := indexerMemoryStore(t)
	x := newRecoveryTestIndexer(t, s)
	for _, raw := range replayFixture(t) {
		x.onShare(t.Context(), raw)
	}
	if err := x.finishRecoveryTail(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := x.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(t.Context(), `UPDATE accounts SET balance=balance+1`); err != nil {
		t.Fatal(err)
	}
	restored, err := NewRecoverable(t.Context(), s, p2p.New("unused:7043"))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if err := restored.Load(t.Context()); err == nil {
		t.Fatal("corrupt account state was trusted or silently repaired")
	}
	var raw []byte
	m, _ := proto.ParseMsg(replayFixture(t)[0])
	id := m.Share.ID()
	if err := s.DB.QueryRowContext(t.Context(), `SELECT raw FROM shares WHERE id=$1`, id[:]).Scan(&raw); err != nil || !bytes.Equal(raw, replayFixture(t)[0]) {
		t.Fatal("recovery refusal changed original history")
	}
}
