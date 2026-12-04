// free signals: https://194-242-56-10.sslip.io/m/gh
package indexer

import (
	"testing"
	"time"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
)

func TestGenesisProbeRequiresConfirmedPublishedEmptyLedger(t *testing.T) {
	x := New(nil, nil)
	x.ledger = consensus.Build([]*consensus.Node{x.chain.Genesis})
	x.checkTip = x.chain.Genesis.ID
	if x.genesisReady() {
		t.Fatal("accepted without matching peer HELLO")
	}
	x.observerCaughtUp = true
	if !x.genesisReady() {
		t.Fatal("empty, confirmed genesis cannot be checked")
	}
	for _, mutate := range []func(*Indexer){
		func(y *Indexer) { y.dirty = true },
		func(y *Indexer) { y.checkTip[0] ^= 1 },
		func(y *Indexer) { y.chain.Tip = &consensus.Node{Height: 1} },
		func(y *Indexer) { y.ledger = nil },
		func(y *Indexer) { y.ledger.Blocks++ },
		func(y *Indexer) { y.ledger.SciPaid++ },
		func(y *Indexer) { y.ledger.Escrow++ },
		func(y *Indexer) { y.ledger.SciClaims++ },
		func(y *Indexer) { y.ledger.Txs++ },
		func(y *Indexer) { y.ledger.Accounts[proto.Hash{}] = new(consensus.Account) },
	} {
		y := New(nil, nil)
		y.ledger = consensus.Build([]*consensus.Node{y.chain.Genesis})
		y.observerCaughtUp, y.checkTip = true, y.chain.Genesis.ID
		mutate(y)
		if y.genesisReady() {
			t.Fatal("unexpected genesis approval")
		}
	}
}

func TestGenesisAccountWireReply(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	p := make([]byte, 28)
	m := genesisCheck(p, now)
	if m["check"] != "ok" || m["check_height"] != "0" || m["check_count"] != "0" ||
		m["check_total"] != "0" || m["updated_at"] != now.Format(time.RFC3339) || m["check_at"] != m["updated_at"] {
		t.Fatalf("expected a fresh check of zero accounts, got %v", m)
	}
	for i := range p {
		p[i] = 1
		m := genesisCheck(p, now)
		if m["check"] == "ok" || m["updated_at"] != "" {
			t.Fatalf("refreshed genesis with nonzero reply byte %d", i)
		}
		p[i] = 0
	}
	if genesisCheck(p[:27], now)["check"] != "pending" {
		t.Fatal("short probe accepted")
	}
}

func TestGenesisRestartDiscardsPriorCheck(t *testing.T) {
	s := indexerMemoryStore(t)
	x := newRecoveryTestIndexer(t, s)
	if err := s.SetMeta(t.Context(), genesisCheck(make([]byte, 28), time.Now())); err != nil {
		t.Fatal(err)
	}
	if err := x.Close(); err != nil {
		t.Fatal(err)
	}
	newRecoveryTestIndexer(t, s)
	stats, err := s.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Meta["check"] != "pending" || stats.Meta["check_at"] != "" || stats.Meta["peer"] != "false" {
		t.Fatal("stale genesis approval retained on restart")
	}
}

func TestGenesisCheckPublicationIsAtomic(t *testing.T) {
	s := indexerMemoryStore(t)
	newRecoveryTestIndexer(t, s)
	_, err := s.DB.ExecContext(t.Context(), `CREATE FUNCTION refuse_genesis_stamp() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN IF NEW.key='check_at' THEN RAISE EXCEPTION 'stamp unavailable'; END IF; RETURN NEW; END $$;
	CREATE TRIGGER refuse_stamp BEFORE INSERT OR UPDATE ON meta FOR EACH ROW EXECUTE FUNCTION refuse_genesis_stamp()`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetMeta(t.Context(), genesisCheck(make([]byte, 28), time.Now())); err == nil {
		t.Fatal("expected failed publication")
	}
	stats, err := s.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Meta["check"] != "pending" || stats.Meta["check_at"] != "" {
		t.Fatal("partial genesis result published")
	}
}
