// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
//go:build protocolv5 && mainnet

package store

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"
	"testing"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/statetree"
)

// Explicit finite-corpus QA, never an application startup/recovery path. The
// oracle deliberately holds full history/accounts and uses the original Build.
func TestAuthenticatedSQLEconomicAudit(t *testing.T) {
	dsn, source := os.Getenv("CONSTELLA_AUTH_AUDIT_DSN"), os.Getenv("CONSTELLA_AUTH_AUDIT_SOURCE")
	if dsn == "" || source == "" {
		t.Skip("explicit owned economic SQL fixture not selected")
	}
	input, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, input); err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(hash.Sum(nil)) != "3da8fc1a86a30ed1046bc1e42524b0b008553e9c92deea7fa706620c546f3a83" {
		t.Fatal("wrong economic oracle corpus")
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	oracle := consensus.NewChain()
	records := 0
	for {
		var h [2]byte
		_, err := io.ReadFull(input, h[:])
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		size := int(binary.LittleEndian.Uint16(h[:]))
		if size < proto.ShareSize+4 || size > 4096 {
			t.Fatal("invalid oracle framing")
		}
		raw := make([]byte, size)
		if _, err := io.ReadFull(input, raw); err != nil {
			t.Fatal(err)
		}
		msg, err := proto.ParseMsg(raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := oracle.AddAt(msg, 0); err != nil {
			t.Fatal(err)
		}
		records++
	}
	path, err := oracle.Path()
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &Store{DB: db}
	history, err := s.NewDurableHistory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	chain, err := consensus.NewDiskChain(history, 512)
	if err != nil {
		history.Close()
		t.Fatal(err)
	}
	defer chain.Close()
	ledger, err := s.OpenAuthenticated(t.Context(), chain)
	if err != nil {
		t.Fatal(err)
	}
	c, err := ledger.Checkpoint(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := authOracle(t, path)
	if c != want {
		t.Fatal("SQL checkpoint differs from complete original accounting replay")
	}
	// These values came from the frozen C ledger and independent Python full
	// root reconstruction, not from the SQL implementation under test.
	if hex.EncodeToString(c.MapRoot[:]) != "17bbed5b2c6cc0f41eb228840418b00aac9bd5472f9e0fba8ebe5eef8bba02ea" ||
		hex.EncodeToString(c.Commitment[:]) != "2fa593ec7efd6bbfb89b7929b643a1ce847af5f059203037f6f596e7dfa7c558" || records != 2049 || c.Accounts != 16385 || c.Txs != 32768 {
		t.Fatal("C/Python/common checkpoint mismatch")
	}
	full := consensus.Build(path)
	tx, err := db.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	persisted, err := authReadCheckpoint(t.Context(), tx, false)
	if err != nil || persisted != c {
		t.Fatal("audit snapshot changed", err)
	}
	rows, err := tx.QueryContext(t.Context(), `SELECT a.addr,a.balance::text,a.nonce::text,a.shares,a.blocks,a.earned::text,c.checksum
 FROM accounts a LEFT JOIN constella_auth_accounts c ON c.addr=a.addr ORDER BY a.addr`)
	if err != nil {
		t.Fatal(err)
	}
	accounts := 0
	for rows.Next() {
		a, _, err := scanAccount(rows)
		if err != nil {
			rows.Close()
			t.Fatal(err)
		}
		want := full.Accounts[a.Addr]
		if want == nil || *a != *want {
			rows.Close()
			t.Fatal("full SQL account mismatch")
		}
		accounts++
	}
	err = rows.Err()
	rows.Close()
	if err != nil || accounts != len(full.Accounts) {
		t.Fatal("full account coverage", err)
	}
	// Rebuild every node from independent full-replay preimages and compare ALL
	// stored node records, not just a sample of proofs or the published root.
	nodes := authMemoryNodes{}
	tree := &statetree.Tree{Store: nodes, Ref: statetree.Empty()}
	for _, a := range full.Accounts {
		if err := tree.Set(accountKey(a.Addr), accountValue(a)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tree.Set(totalsKey(), c.totalsValue()); err != nil {
		t.Fatal(err)
	}
	for _, n := range path[authStart(c.Height):] {
		value, err := statetree.ContextValue(uint64(n.Height), n.ID, n.Msg.Raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := tree.Set(statetree.ContextKey(uint64(n.Height)), value); err != nil {
			t.Fatal(err)
		}
	}
	if tree.Ref != c.Ref {
		t.Fatal("rebuilt map reference mismatch")
	}
	rows, err = tx.QueryContext(t.Context(), `SELECT location,record FROM constella_auth_nodes`)
	if err != nil {
		t.Fatal(err)
	}
	checkedNodes := 0
	for rows.Next() {
		var location, record []byte
		if err := rows.Scan(&location, &record); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if len(location) != statetree.KeySize {
			rows.Close()
			t.Fatal("node location")
		}
		key := statetree.Location(location)
		want, ok := nodes[key]
		if !ok || !bytes.Equal(want, record) {
			rows.Close()
			t.Fatal("full node record mismatch")
		}
		delete(nodes, key)
		checkedNodes++
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(nodes) != 0 || uint64(checkedNodes) != 2*c.Records-1 {
		t.Fatal("full node coverage", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// Sample the public owned/proof interface separately from bulk SQL values.
	sample := 0
	for addr, want := range full.Accounts {
		if sample >= 64 {
			break
		}
		_, got, ok, proof, err := ledger.ReadAccount(t.Context(), c.Tip, addr)
		if err != nil || !ok || got != *want {
			t.Fatal("public economic account", err)
		}
		value, found, err := proof.Verify(c.MapRoot, accountKey(addr))
		if err != nil || !found || value != accountValue(want) {
			t.Fatal("economic proof", err)
		}
		sample++
	}
	// Verify historical outcomes with the original full writer in a rollback.
	actual := economicPublicDump(t, db)
	compare, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer compare.Rollback()
	if err := authWriter(t.Context(), compare); err != nil {
		t.Fatal(err)
	}
	if _, err := compare.ExecContext(t.Context(), `ALTER TABLE constella_auth_accounts DROP CONSTRAINT constella_auth_accounts_addr_fkey`); err != nil {
		t.Fatal(err)
	}
	if err := applyFull(t.Context(), compare, path, full); err != nil {
		t.Fatal(err)
	}
	expected := economicPublicDump(t, compare)
	for _, table := range []string{"shares", "accounts", "txs", "claims", "payouts", "sci_payouts"} {
		if !bytes.Equal([]byte(actual[table]), []byte(expected[table])) {
			t.Fatalf("economic public %s mismatch", table)
		}
	}
	t.Logf("ALL %d accounts, %d SQL map nodes, six public tables and %d public proofs match original replay; C/Python root %x; checkpoint %x", accounts, checkedNodes, sample, c.MapRoot, c.Commitment)
}

// Compare reviewed logical columns across both physical layouts. Extra height
// routing columns are storage metadata, not independent accounting outcomes.
func economicPublicDump(t *testing.T, q queryer) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, table := range snapshotTables[:6] {
		var data string
		if err := q.QueryRowContext(t.Context(), `SELECT COALESCE(jsonb_agg(to_jsonb(r)),'[]'::jsonb)::text FROM (SELECT `+table.columns+` FROM `+table.name+` ORDER BY `+table.order+`) r`).Scan(&data); err != nil {
			t.Fatal(err)
		}
		out[table.name] = data
	}
	return out
}
