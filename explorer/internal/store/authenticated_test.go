// 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
package store

import (
	"bytes"
	"database/sql"
	"errors"
	"reflect"
	"testing"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/statetree"
)

type authMemoryNodes map[statetree.Location][]byte

func (m authMemoryNodes) Get(k statetree.Location) ([]byte, error) {
	b, ok := m[k]
	if !ok {
		return nil, errors.New("missing oracle node")
	}
	return bytes.Clone(b), nil
}
func (m authMemoryNodes) Put(k statetree.Location, b []byte) error { m[k] = bytes.Clone(b); return nil }
func (m authMemoryNodes) Delete(k statetree.Location) error        { delete(m, k); return nil }

func authOracle(t *testing.T, path []*consensus.Node) AuthenticatedState {
	t.Helper()
	full := consensus.Build(path)
	tip := path[len(path)-1]
	c := AuthenticatedState{Version: authVersion, Network: proto.ChainID(), Genesis: path[0].ID, Tip: tip.ID, Height: tip.Height,
		Accounts: uint64(len(full.Accounts)), Escrow: full.Escrow, Txs: full.Txs, SciPaid: full.SciPaid, Blocks: full.Blocks, SciClaims: full.SciClaims}
	tree := &statetree.Tree{Store: authMemoryNodes{}, Ref: statetree.Empty()}
	for _, a := range full.Accounts {
		if err := tree.Set(accountKey(a.Addr), accountValue(a)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tree.Set(totalsKey(), c.totalsValue()); err != nil {
		t.Fatal(err)
	}
	for _, n := range path[authStart(tip.Height):] {
		val, err := statetree.ContextValue(uint64(n.Height), n.ID, n.Msg.Raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := tree.Set(statetree.ContextKey(uint64(n.Height)), val); err != nil {
			t.Fatal(err)
		}
	}
	c.Records = c.Accounts + authContextCount(c.Height) + 1
	c.Ref = tree.Ref
	c.MapRoot, _ = c.Ref.Root()
	c.Commitment = c.common().Value()
	return c
}
func checkAuthOracle(t *testing.T, l *AuthenticatedLedger, path []*consensus.Node) {
	t.Helper()
	c, err := l.Checkpoint(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := authOracle(t, path); c != want {
		t.Fatalf("SQL checkpoint differs from full replay at %d\n got %+v\nwant %+v", c.Height, c, want)
	}
	full := consensus.Build(path)
	for addr, want := range full.Accounts {
		gotC, got, ok, proof, err := l.ReadAccount(t.Context(), c.Tip, addr)
		if err != nil || !ok || got != *want || gotC != c {
			t.Fatalf("SQL account differs: %v", err)
		}
		val, present, err := proof.Verify(c.MapRoot, accountKey(addr))
		if err != nil || !present || val != accountValue(want) {
			t.Fatal("invalid public account proof", err)
		}
	}
	_, _, ok, proof, err := l.ReadAccount(t.Context(), c.Tip, proto.Hash{250})
	if err != nil || ok {
		t.Fatal("absence", err)
	}
	_, present, err := proof.Verify(c.MapRoot, accountKey(proto.Hash{250}))
	if err != nil || present {
		t.Fatal("absence proof", err)
	}
	if l.acc.Ledger().Accounts != nil || l.store.state != nil {
		t.Fatal("retained full account cache")
	}
	// Compare all six public derived tables with the original full-replay writer.
	actual := stateDump(t, l.store.DB)
	tx, err := l.store.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := authWriter(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	// The original writer truncates accounts. Temporarily remove the new FK
	// only inside this rolled-back oracle transaction; runtime never does this.
	if _, err := tx.ExecContext(t.Context(), `ALTER TABLE constella_auth_accounts DROP CONSTRAINT constella_auth_accounts_addr_fkey`); err != nil {
		t.Fatal(err)
	}
	if err := applyFull(t.Context(), tx, path, full); err != nil {
		t.Fatal(err)
	}
	want := stateDump(t, tx)
	for _, table := range []string{"shares", "accounts", "txs", "claims", "payouts", "sci_payouts"} {
		if actual[table] != want[table] {
			t.Fatalf("public %s differs from original full replay", table)
		}
	}
}

func TestAuthenticatedSQLReplayRestartAndDeepFork(t *testing.T) {
	s := memoryTestStore(t)
	c, h := testHistoryChain(t, s, 512)
	l, err := s.OpenAuthenticated(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	path := []*consensus.Node{c.Genesis}
	checkAuthOracle(t, l, path)
	add := func(serial int) {
		n := syntheticHistoryNode(path[len(path)-1], serial, true)
		if err := h.Insert(n, true); err != nil {
			t.Fatal(err)
		}
		if err := s.InsertShares(t.Context(), []*consensus.Node{n}); err != nil {
			t.Fatal(err)
		}
		path = append(path, n)
		c.Tip, err = c.Lookup(n.ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 530; i++ {
		add(i)
		if err := l.Sync(t.Context()); err != nil {
			t.Fatalf("share %d: %v", i, err)
		}
		if i%127 == 0 || i == 256 || i == 257 || i == 512 || i == 513 || i == 530 {
			checkAuthOracle(t, l, path)
			l, err = s.OpenAuthenticated(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, _, _, _, err := l.ReadAccount(t.Context(), path[529].ID, path[1].Msg.Share.Miner); err == nil {
		t.Fatal("served account for different tip")
	}
	old := path
	// A corrupt deep journal must refuse before even the first rewind, even
	// when physical row counts still match the checkpoint.
	path = append([]*consensus.Node(nil), path[:120]...)
	for i := 0; i < 420; i++ {
		add(10000 + i)
	}
	var record, sum []byte
	missing := old[125].ID
	if err := s.DB.QueryRowContext(t.Context(), `SELECT record,checksum FROM constella_auth_undo WHERE tip=$1`, missing[:]).Scan(&record, &sum); err != nil {
		t.Fatal(err)
	}
	mutateAuth(t, s, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE constella_auth_undo SET record=set_byte(record,0,(get_byte(record,0)+1)%256) WHERE tip=$1`, missing[:])
		return err
	})
	before := l.state
	if err := l.Sync(t.Context()); err == nil || l.state != before {
		t.Fatal("corrupt deep journal rewound ledger")
	}
	mutateAuth(t, s, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE constella_auth_undo SET record=$2,checksum=$3 WHERE tip=$1`, missing[:], record, sum)
		return err
	})
	if err := l.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkAuthOracle(t, l, path)
	// Same-height fork is distinct even when heights/totals happen to match.
	path = append([]*consensus.Node(nil), old...)
	if err := h.Insert(syntheticHistoryNode(old[len(old)-2], 30000, true), true); err != nil {
		t.Fatal(err)
	}
	nodes, err := c.Canonical(uint32(len(old)-1), 1)
	if err != nil || len(nodes) != 1 {
		t.Fatal(err)
	}
	if err := s.InsertShares(t.Context(), nodes); err != nil {
		t.Fatal(err)
	}
	path[len(path)-1] = nodes[0]
	c.Tip = nodes[0]
	if err := l.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkAuthOracle(t, l, path)
}
func mutateAuth(t *testing.T, s *Store, change func(*sql.Tx) error) {
	t.Helper()
	tx, err := s.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := authWriter(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	if err := change(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestAuthenticatedSQLFaultsAreAtomic(t *testing.T) {
	s := memoryTestStore(t)
	c, h := testHistoryChain(t, s, 512)
	l, err := s.OpenAuthenticated(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	path := []*consensus.Node{c.Genesis}
	for i := 1; i <= 4; i++ {
		n := syntheticHistoryNode(path[len(path)-1], i, true)
		if err := h.Insert(n, true); err != nil {
			t.Fatal(err)
		}
		path = append(path, n)
	}
	if err := s.InsertShares(t.Context(), path[1:]); err != nil {
		t.Fatal(err)
	}
	c.Tip, err = c.Lookup(path[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	// Canonical history is already ahead; append is tested directly to publish h1.
	if err := l.append(t.Context(), c.Tip); err != nil {
		t.Fatal(err)
	}
	checkAuthOracle(t, l, path[:2])
	original := stateDump(t, s.DB)
	checkpoint := l.state
	if _, err := s.DB.ExecContext(t.Context(), `UPDATE accounts SET balance=0`); err == nil {
		t.Fatal("legacy writer bypassed authenticated transaction guard")
	}
	for _, table := range []string{"accounts", "constella_auth_nodes", "constella_auth_context", "constella_auth_undo", "constella_auth_checkpoint", "meta"} {
		if _, err := s.DB.ExecContext(t.Context(), `CREATE FUNCTION auth_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected late write failure'; END $$;
  CREATE TRIGGER auth_fail BEFORE INSERT OR UPDATE OR DELETE ON `+table+` FOR EACH STATEMENT EXECUTE FUNCTION auth_fail()`); err != nil {
			t.Fatal(err)
		}
		next, err := c.Lookup(path[2].ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := l.append(t.Context(), next); err == nil {
			t.Fatalf("%s failure accepted", table)
		}
		if !reflect.DeepEqual(original, stateDump(t, s.DB)) || l.state != checkpoint {
			t.Fatalf("%s failure published partial state", table)
		}
		if _, err := s.DB.ExecContext(t.Context(), `DROP TRIGGER auth_fail ON `+table+`; DROP FUNCTION auth_fail()`); err != nil {
			t.Fatal(err)
		}
		restored, err := s.OpenAuthenticated(t.Context(), c)
		if err != nil {
			t.Fatal(err)
		}
		l = restored
	}
	// Corrupt an existing account without changing its valid-looking numeric type.
	addr := path[1].Msg.Share.Miner
	mutateAuth(t, s, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE accounts SET balance=balance+1 WHERE addr=$1`, addr[:])
		return err
	})
	if _, _, _, _, err := l.ReadAccount(t.Context(), checkpoint.Tip, addr); err == nil {
		t.Fatal("corrupt account became valid value or absence")
	}
	mutateAuth(t, s, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE accounts SET balance=balance-1 WHERE addr=$1`, addr[:])
		return err
	})
	checkAuthOracle(t, l, path[:2])
	// Restart validation and owned reads must catch corruption even if counts
	// and numeric column types look valid. Restore exact original bytes between
	// cases; the runtime never repairs a corrupted value silently.
	encoded, err := checkpoint.Ref.Encode()
	if err != nil {
		t.Fatal(err)
	}
	var originalNode []byte
	if err := s.DB.QueryRowContext(t.Context(), `SELECT record FROM constella_auth_nodes WHERE location=$1`, encoded[:34]).Scan(&originalNode); err != nil {
		t.Fatal(err)
	}
	mutateAuth(t, s, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE constella_auth_nodes SET record=set_byte(record,0,(get_byte(record,0)+1)%256) WHERE location=$1`, encoded[:34])
		return err
	})
	if _, _, _, _, err := l.ReadAccount(t.Context(), checkpoint.Tip, addr); err == nil {
		t.Fatal("corrupt node returned account/absence")
	}
	if _, err := s.OpenAuthenticated(t.Context(), c); err == nil {
		t.Fatal("corrupt tree reopened")
	}
	mutateAuth(t, s, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE constella_auth_nodes SET record=$2 WHERE location=$1`, encoded[:34], originalNode)
		return err
	})
	mutateAuth(t, s, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE constella_auth_context SET raw=set_byte(raw,0,(get_byte(raw,0)+1)%256) WHERE height=1`)
		return err
	})
	if _, err := s.OpenAuthenticated(t.Context(), c); err == nil {
		t.Fatal("corrupt continuation reopened")
	}
	mutateAuth(t, s, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE constella_auth_context SET raw=$1 WHERE height=1`, path[1].Msg.Raw)
		return err
	})
	foreign := checkpoint
	foreign.Network[0] ^= 1
	b, sum, err := authEncode(foreign, 8192)
	if err != nil {
		t.Fatal(err)
	}
	mutateAuth(t, s, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE constella_auth_checkpoint SET record=$1,checksum=$2`, b, sum[:])
		return err
	})
	if _, err := s.OpenAuthenticated(t.Context(), c); err == nil {
		t.Fatal("foreign checkpoint reopened")
	}
	mutateAuth(t, s, func(tx *sql.Tx) error { return authWriteCheckpoint(t.Context(), tx, checkpoint) })
	checkAuthOracle(t, l, path[:2])
	// Discard the post-COMMIT RAM publication to model a lost acknowledgement.
	// The next attempt must use the durable checkpoint and never credit twice.
	oldAcc, oldState := l.acc, l.state
	next, err := c.Lookup(path[2].ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.append(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	durable := stateDump(t, s.DB)
	l.acc, l.state = oldAcc, oldState
	c.Tip = next
	if err := l.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(durable, stateDump(t, s.DB)) {
		t.Fatal("lost COMMIT publication caused duplicate accounting")
	}
	checkAuthOracle(t, l, path[:3])
	// Termination after an uncommitted authenticated write must expose exactly
	// the previous checkpoint to a fresh reader/writer.
	conn, err := s.DB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	tx, err := conn.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := authWriter(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := tx.QueryRowContext(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(t.Context(), `UPDATE accounts SET balance=0`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(t.Context(), `SELECT pg_terminate_backend($1)`, pid); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err == nil {
		t.Fatal("terminated authenticated transaction committed")
	}
	l.acc = nil
	if err := l.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(durable, stateDump(t, s.DB)) {
		t.Fatal("process loss exposed uncommitted account state")
	}
	checkAuthOracle(t, l, path[:3])
}

func TestAuthenticatedSQLRefusesLegacyDerivedState(t *testing.T) {
	for _, query := range []string{
		`INSERT INTO meta(key,value) VALUES('tip','legacy')`,
		`CREATE TABLE constella_ledger_state(record BYTEA); INSERT INTO constella_ledger_state VALUES('legacy')`,
	} {
		t.Run(query[:min(24, len(query))], func(t *testing.T) {
			s := memoryTestStore(t)
			c, _ := testHistoryChain(t, s, 2)
			if _, err := s.DB.ExecContext(t.Context(), query); err != nil {
				t.Fatal(err)
			}
			if _, err := s.OpenAuthenticated(t.Context(), c); err == nil {
				t.Fatal("legacy data silently migrated")
			}
			var created bool
			if err := s.DB.QueryRowContext(t.Context(), `SELECT to_regclass('constella_auth_checkpoint') IS NOT NULL`).Scan(&created); err != nil || created {
				t.Fatal("legacy refusal left partially initialized backend", err)
			}
		})
	}
}
