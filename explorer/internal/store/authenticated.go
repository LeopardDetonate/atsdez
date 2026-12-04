// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
package store

import (
	"bytes"
	"context"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"time"

	"github.com/craigderington/constella/explorer/internal/blake2b"
	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/statetree"
	"github.com/lib/pq"
)

//go:embed authenticated_schema.sql
var authenticatedSchema string

const authVersion = 1
const authMaxAccounts = proto.PPLNSN + proto.SciWindow*proto.MaxSci + 3*proto.MaxTx + 2
const authMaxUndo = 1 << 20

// AuthenticatedState is a locally validated checkpoint, not a third-party
// snapshot trust mechanism or a commitment in the current public protocol.
type AuthenticatedState struct {
	Version              int
	Network              [8]byte
	Genesis, Tip         proto.Hash
	Height               uint32
	Accounts, Records    uint64
	Ref                  statetree.Ref
	MapRoot, Commitment  proto.Hash
	Escrow, Txs, SciPaid uint64
	Blocks, SciClaims    uint32
}

func (c AuthenticatedState) common() statetree.Checkpoint {
	return statetree.Checkpoint{Network: c.Network, Genesis: c.Genesis, Tip: c.Tip, Height: uint64(c.Height), Accounts: c.Accounts, Records: c.Records, MapRoot: c.MapRoot}
}
func (c AuthenticatedState) totals() *consensus.Ledger {
	return &consensus.Ledger{Escrow: c.Escrow, Txs: c.Txs, SciPaid: c.SciPaid, Blocks: c.Blocks, SciClaims: c.SciClaims}
}
func (c AuthenticatedState) totalsValue() statetree.Hash {
	return (statetree.Totals{Escrow: c.Escrow, Txs: c.Txs, SciPaid: c.SciPaid, Blocks: uint64(c.Blocks), SciClaims: uint64(c.SciClaims)}).Value()
}
func authStart(height uint32) uint32 {
	if height == 0 {
		return 1
	}
	window := uint32(max(proto.PPLNSN, proto.SciWindow))
	lo := uint32(1)
	if height >= window {
		lo = height - window + 1
	}
	return consensus.SciEpoch(lo) + 1
}
func authContextCount(height uint32) uint64 {
	if height == 0 {
		return 0
	}
	return uint64(height - authStart(height) + 1)
}
func validateAuth(c AuthenticatedState) error {
	g := proto.Genesis()
	if c.Version != authVersion || c.Network != proto.ChainID() || c.Genesis != g.ID() ||
		c.Accounts > math.MaxInt64/2-1024 || c.Records != c.Accounts+authContextCount(c.Height)+1 {
		return errors.New("incompatible authenticated checkpoint")
	}
	root, err := c.Ref.Root()
	if err != nil || root != c.MapRoot || c.common().Value() != c.Commitment {
		return errors.New("authenticated checkpoint root mismatch")
	}
	if c.Height == 0 && (c.Tip != c.Genesis || c.Accounts != 0 || c.Escrow != 0 || c.Txs != 0 || c.SciPaid != 0 || c.Blocks != 0 || c.SciClaims != 0) {
		return errors.New("nonempty authenticated genesis")
	}
	return nil
}
func authEncode(value any, limit int) ([]byte, proto.Hash, error) {
	b, err := json.Marshal(value)
	if err != nil {
		return nil, proto.Hash{}, err
	}
	if len(b) == 0 || len(b) > limit {
		return nil, proto.Hash{}, errors.New("authenticated record exceeds bound")
	}
	return b, blake2b.Sum256(append([]byte("CSTL-SQL-AUTH1"), b...)), nil
}
func authDecode(b, sum []byte, limit int, value any) error {
	if len(b) == 0 || len(b) > limit || len(sum) != 32 {
		return errors.New("invalid authenticated record length")
	}
	want := blake2b.Sum256(append([]byte("CSTL-SQL-AUTH1"), b...))
	if !bytes.Equal(want[:], sum) {
		return errors.New("authenticated record checksum mismatch")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		return err
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("trailing authenticated record")
	}
	return nil
}
func authReadCheckpoint(ctx context.Context, tx *sql.Tx, lock bool) (AuthenticatedState, error) {
	query := `SELECT record,checksum FROM constella_auth_checkpoint WHERE id=true`
	if lock {
		query += ` FOR UPDATE`
	}
	var b, sum []byte
	var c AuthenticatedState
	if err := tx.QueryRowContext(ctx, query).Scan(&b, &sum); err != nil {
		return c, err
	}
	if err := authDecode(b, sum, 8192, &c); err != nil {
		return c, err
	}
	return c, validateAuth(c)
}
func authWriteCheckpoint(ctx context.Context, tx *sql.Tx, c AuthenticatedState) error {
	if err := validateAuth(c); err != nil {
		return err
	}
	b, sum, err := authEncode(c, 8192)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO constella_auth_checkpoint(id,record,checksum) VALUES(true,$1,$2)
        ON CONFLICT(id) DO UPDATE SET record=EXCLUDED.record,checksum=EXCLUDED.checksum`, b, sum[:])
	return err
}
func authWriter(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(0x434f4e53544c)); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `SELECT set_config('constella.auth_writer','1',true)`)
	return err
}

type authCounts struct{ accounts, checksums, nodes, contexts, undos int64 }

func readAuthCounts(ctx context.Context, tx *sql.Tx) (authCounts, error) {
	var n authCounts
	err := tx.QueryRowContext(ctx, `SELECT accounts,checksums,nodes,contexts,undos FROM constella_auth_counts WHERE id=true`).Scan(&n.accounts, &n.checksums, &n.nodes, &n.contexts, &n.undos)
	if err == nil && (n.accounts < 0 || n.checksums < 0 || n.nodes < 0 || n.contexts < 0 || n.undos < 0) {
		err = errors.New("invalid authenticated counters")
	}
	return n, err
}
func checkAuthCounts(ctx context.Context, tx *sql.Tx, c AuthenticatedState) error {
	n, err := readAuthCounts(ctx, tx)
	if err != nil {
		return err
	}
	var floor uint64
	if yes, err := partitioned(ctx, tx); err != nil {
		return err
	} else if yes {
		if err := tx.QueryRowContext(ctx, `SELECT undo_floor FROM constella_history_retention WHERE id=true`).Scan(&floor); err != nil {
			return err
		}
	}
	if uint64(n.accounts) != c.Accounts || n.checksums != n.accounts || uint64(n.nodes) != 2*c.Records-1 ||
		uint64(n.contexts) != authContextCount(c.Height) || floor > uint64(c.Height) || uint64(n.undos)+floor != uint64(c.Height) {
		return errors.New("authenticated record counts do not match checkpoint")
	}
	return nil
}
func authMeta(c AuthenticatedState, tip *consensus.Node, known int) map[string]string {
	return map[string]string{"tip": hex.EncodeToString(c.Tip[:]), "height": u64(uint64(c.Height)), "bits": strconv.Itoa(int(tip.Msg.Share.Bits)),
		"escrow": u64(c.Escrow), "txs": u64(c.Txs), "sci_paid": u64(c.SciPaid), "blocks": u64(uint64(c.Blocks)), "sci_claims": u64(uint64(c.SciClaims)),
		"network": proto.NetworkName(), "chain_id": proto.ChainIDHex(), "known": strconv.Itoa(known - 1), "state_backend": "authenticated-sql-dev-1",
		"state_root": hex.EncodeToString(c.MapRoot[:]), "state_checkpoint": hex.EncodeToString(c.Commitment[:]), "updated_at": time.Now().UTC().Format(time.RFC3339)}
}

// AuthenticatedLedger is the explicitly selected SQL development backend.
// It retains only a checkpoint and bounded reward/science context. Each method
// serializes through Store; no transaction/account snapshot survives a commit.
type AuthenticatedLedger struct {
	store *Store
	chain *consensus.Chain
	state AuthenticatedState
	acc   *consensus.Accumulator
}

// OpenAuthenticated refuses legacy derived state; it never migrates a live DB.
// Callers provide a separate development database and already verified history.
func (s *Store) OpenAuthenticated(ctx context.Context, chain *consensus.Chain) (*AuthenticatedLedger, error) {
	if chain == nil || !chain.DiskBacked() {
		return nil, errors.New("authenticated accounting requires disk-backed verified history")
	}
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := authWriter(ctx, tx); err != nil {
		return nil, err
	}
	if err := requireVerified(ctx, tx); err != nil {
		return nil, err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('constella_auth_checkpoint') IS NOT NULL`).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		var dirty bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts) OR EXISTS(SELECT 1 FROM meta WHERE key='tip') OR
            EXISTS(SELECT 1 FROM payouts) OR EXISTS(SELECT 1 FROM sci_payouts) OR
            EXISTS(SELECT 1 FROM shares WHERE on_main) OR EXISTS(SELECT 1 FROM claims WHERE payable) OR
            EXISTS(SELECT 1 FROM txs WHERE status<>'pending')`).Scan(&dirty); err != nil {
			return nil, err
		}
		// A partially damaged legacy database may have lost meta/accounts but
		// still contain recovery state. Never overlay it with a fresh ledger.
		for _, table := range []string{"constella_ledger_state", "constella_ledger_undo", "constella_account_checksums"} {
			var present bool
			if err := tx.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&present); err != nil {
				return nil, err
			}
			if present {
				var rows bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+pq.QuoteIdentifier(table)+`)`).Scan(&rows); err != nil {
					return nil, err
				}
				dirty = dirty || rows
			}
		}
		if dirty {
			return nil, errors.New("existing derived state requires a separate empty development database")
		}
		if _, err := tx.ExecContext(ctx, authenticatedSchema); err != nil {
			return nil, err
		}
		if err := authInstallGuards(ctx, tx); err != nil {
			return nil, err
		}
		nodes := &authNodes{ctx: ctx, tx: tx, base: statetree.Empty(), cache: map[statetree.Location]authNode{}}
		tree := &statetree.Tree{Store: nodes, Ref: statetree.Empty()}
		key, _ := statetree.RecordKey(statetree.TotalsRecord, statetree.Hash{})
		if err := tree.Set(key, (statetree.Totals{}).Value()); err != nil {
			return nil, err
		}
		c := AuthenticatedState{Version: authVersion, Network: proto.ChainID(), Genesis: chain.Genesis.ID, Tip: chain.Genesis.ID, Records: 1, Ref: tree.Ref}
		c.MapRoot, err = tree.Ref.Root()
		if err != nil {
			return nil, err
		}
		c.Commitment = c.common().Value()
		if err := nodes.flush(); err != nil {
			return nil, err
		}
		if err := authWriteCheckpoint(ctx, tx, c); err != nil {
			return nil, err
		}
		if err := setMeta(ctx, tx, authMeta(c, chain.Genesis, chain.Len())); err != nil {
			return nil, err
		}
	}
	c, err := authReadCheckpoint(ctx, tx, true)
	if err != nil {
		return nil, err
	}
	ledger := &AuthenticatedLedger{store: s, chain: chain}
	if err := ledger.restore(ctx, tx, c); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.state = nil
	return ledger, nil
}

func authInstallGuards(ctx context.Context, tx *sql.Tx) error {
	for _, entry := range []struct{ table, column string }{{"accounts", "accounts"}, {"constella_auth_nodes", "nodes"}, {"constella_auth_accounts", "checksums"}, {"constella_auth_context", "contexts"}, {"constella_auth_undo", "undos"}} {
		for _, op := range []string{"INSERT", "DELETE"} {
			oldnew := "NEW"
			if op == "DELETE" {
				oldnew = "OLD"
			}
			query := fmt.Sprintf(`CREATE TRIGGER %s AFTER %s ON %s REFERENCING %s TABLE AS auth_changed FOR EACH STATEMENT
                    EXECUTE FUNCTION constella_auth_count_rows(%s)`, pq.QuoteIdentifier(entry.table+"_count_"+op), op, pq.QuoteIdentifier(entry.table), oldnew, pq.QuoteLiteral(entry.column))
			if _, err := tx.ExecContext(ctx, query); err != nil {
				return err
			}
		}
	}
	for _, table := range []string{"accounts", "constella_auth_nodes", "constella_auth_accounts", "constella_auth_context", "constella_auth_undo", "constella_auth_checkpoint", "constella_auth_counts"} {
		query := fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT OR UPDATE OR DELETE OR TRUNCATE ON %s FOR EACH STATEMENT EXECUTE FUNCTION constella_auth_require_writer()`, pq.QuoteIdentifier(table+"_writer"), pq.QuoteIdentifier(table))
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return err
		}
	}

	return nil
}
