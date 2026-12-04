package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	"github.com/lib/pq"

	"github.com/craigderington/constella/explorer/internal/blake2b"
	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
)

type ledgerCheckpoint struct {
	Version     int
	ChainID     string
	Genesis     proto.Hash
	Tip         proto.Hash
	Height      uint32
	Escrow      uint64
	Blocks      uint32
	Txs         uint64
	SciPaid     uint64
	SciClaims   uint32
	AccountRoot proto.Hash
	Accounts    uint64
}

type recoveryAccount struct {
	Addr   proto.Hash
	Before *consensus.Account
}

type recoveryUndo struct {
	Previous ledgerCheckpoint
	Meta     map[string]string
	Nodes    []proto.Hash
	Accounts []recoveryAccount
}

var ErrRecoveryUndoMissing = errors.New("durable ledger undo is missing; explicit recovery required")

func accountChecksum(account *consensus.Account) proto.Hash {
	b := append([]byte("CONSTELLA-ACCOUNT-STATE1"), proto.ChainIDHex()...)
	b = append(b, account.Addr[:]...)
	b = binary.LittleEndian.AppendUint64(b, account.Balance)
	b = binary.LittleEndian.AppendUint64(b, account.Nonce)
	b = binary.LittleEndian.AppendUint32(b, account.Shares)
	b = binary.LittleEndian.AppendUint32(b, account.Blocks)
	b = binary.LittleEndian.AppendUint64(b, account.Earned)
	return blake2b.Sum256(b)
}

// This multiset digest and record checksums detect accidental storage damage.
// They do not authenticate a database against an attacker who can rewrite both
// state and checksums. Restoring locally validated state assumes trusted local
// storage, just as retaining already validated block-index state does.
func xorRoot(root *proto.Hash, value proto.Hash) {
	for i := range root {
		root[i] ^= value[i]
	}
}

func encodeRecovery(value any) ([]byte, proto.Hash, error) {
	data, err := json.Marshal(value)
	if len(data) > 8<<20 {
		return nil, proto.Hash{}, errors.New("durable recovery record exceeds bound")
	}
	return data, blake2b.Sum256(append([]byte("CONSTELLA-RECOVERY-RECORD1"), data...)), err
}

func decodeRecovery(data, checksum []byte, out any) error {
	if len(data) == 0 || len(data) > 8<<20 || len(checksum) != 32 {
		return errors.New("invalid durable recovery record length")
	}
	want := blake2b.Sum256(append([]byte("CONSTELLA-RECOVERY-RECORD1"), data...))
	if !bytes.Equal(checksum, want[:]) {
		return errors.New("durable recovery record checksum mismatch")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("trailing durable recovery record")
	}
	return nil
}

func validCheckpoint(c *ledgerCheckpoint) error {
	g := proto.Genesis()
	if c.Version != recoveryValidationVersion || c.ChainID != proto.ChainIDHex() || c.Genesis != g.ID() {
		return errors.New("wrong network or incompatible durable ledger version")
	}
	if c.Height == 0 && (c.Tip != c.Genesis || c.Accounts != 0 || c.AccountRoot != (proto.Hash{}) || c.Escrow != 0 || c.Blocks != 0 || c.Txs != 0 || c.SciPaid != 0 || c.SciClaims != 0) {
		return errors.New("inconsistent durable genesis ledger")
	}
	return nil
}

func checkpointFromMeta(meta map[string]string, root proto.Hash, accounts uint64) (*ledgerCheckpoint, error) {
	g := proto.Genesis()
	c := &ledgerCheckpoint{Version: recoveryValidationVersion, ChainID: proto.ChainIDHex(), Genesis: g.ID(), AccountRoot: root, Accounts: accounts}
	id, err := hex.DecodeString(meta["tip"])
	if err != nil || len(id) != 32 || meta["network"] != proto.NetworkName() || meta["chain_id"] != c.ChainID {
		return nil, errors.New("incompatible checkpoint metadata")
	}
	c.Tip = proto.Hash(id)
	for _, field := range []struct {
		key  string
		bits int
		set  func(uint64)
	}{
		{"height", 32, func(v uint64) { c.Height = uint32(v) }},
		{"escrow", 64, func(v uint64) { c.Escrow = v }},
		{"blocks", 32, func(v uint64) { c.Blocks = uint32(v) }},
		{"txs", 64, func(v uint64) { c.Txs = v }},
		{"sci_paid", 64, func(v uint64) { c.SciPaid = v }},
		{"sci_claims", 32, func(v uint64) { c.SciClaims = uint32(v) }},
	} {
		v, err := strconv.ParseUint(meta[field.key], 10, field.bits)
		if err != nil {
			return nil, fmt.Errorf("invalid checkpoint %s: %w", field.key, err)
		}
		field.set(v)
	}
	return c, validCheckpoint(c)
}

func readCheckpoint(ctx context.Context, tx *sql.Tx) (*ledgerCheckpoint, error) {
	var data, sum []byte
	if err := tx.QueryRowContext(ctx, `SELECT record,checksum FROM constella_ledger_state WHERE id=true`).Scan(&data, &sum); err != nil {
		return nil, err
	}
	var c ledgerCheckpoint
	if err := decodeRecovery(data, sum, &c); err != nil {
		return nil, err
	}
	return &c, validCheckpoint(&c)
}

func writeCheckpoint(ctx context.Context, tx *sql.Tx, c *ledgerCheckpoint) error {
	data, sum, err := encodeRecovery(c)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO constella_ledger_state(id,record,checksum) VALUES(true,$1,$2)
		ON CONFLICT(id) DO UPDATE SET record=EXCLUDED.record,checksum=EXCLUDED.checksum`, data, sum[:])
	return err
}

func readMeta(ctx context.Context, tx *sql.Tx) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT key,value FROM meta`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

func scanAccount(row historyRow) (*consensus.Account, []byte, error) {
	var addr, checksum []byte
	var balance, nonce, earned string
	var shares, blocks int64
	if err := row.Scan(&addr, &balance, &nonce, &shares, &blocks, &earned, &checksum); err != nil {
		return nil, nil, err
	}
	if len(addr) != 32 || len(checksum) != 32 || shares < 0 || shares > int64(^uint32(0)) || blocks < 0 || blocks > int64(^uint32(0)) {
		return nil, nil, errors.New("corrupt durable account metadata")
	}
	account := &consensus.Account{Addr: proto.Hash(addr), Shares: uint32(shares), Blocks: uint32(blocks)}
	for _, field := range []struct {
		text   string
		target *uint64
	}{{balance, &account.Balance}, {nonce, &account.Nonce}, {earned, &account.Earned}} {
		v, err := strconv.ParseUint(field.text, 10, 64)
		if err != nil {
			return nil, nil, err
		}
		*field.target = v
	}
	want := accountChecksum(account)
	if !bytes.Equal(checksum, want[:]) {
		return nil, nil, errors.New("durable account checksum mismatch")
	}
	return account, checksum, nil
}

const recoveryAccountQuery = `SELECT a.addr,a.balance::text,a.nonce::text,a.shares,a.blocks,a.earned::text,c.checksum
	FROM accounts a LEFT JOIN constella_account_checksums c ON c.addr=a.addr`

// InitializeRecovery starts a NEW ledger at genesis. Existing derived state is
// never silently discarded or trusted; migration needs an explicit reindex path.
func (s *Store) InitializeRecovery(ctx context.Context, meta map[string]string) error {
	if !s.recovery {
		return errors.New("durable history is not initialized")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(0x434f4e53544c)); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts) OR EXISTS(SELECT 1 FROM meta WHERE key='tip')
		OR EXISTS(SELECT 1 FROM constella_ledger_state) OR EXISTS(SELECT 1 FROM constella_account_checksums)`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return errors.New("existing ledger lacks a usable recovery checkpoint; preserve it and explicitly reindex")
	}
	c, err := checkpointFromMeta(meta, proto.Hash{}, 0)
	if err != nil || c.Height != 0 {
		return errors.Join(err, errors.New("recovery initialization requires genesis"))
	}
	if err := writeCheckpoint(ctx, tx, c); err != nil {
		return err
	}
	if err := setMeta(ctx, tx, meta); err != nil {
		return err
	}
	return tx.Commit()
}

// RestoreRecovery loads CURRENT account state and bounded ancestry context, not
// historical proof records or historical accounting outcomes. Account storage
// is still resident; its size scales with current account count, not share age.
func (s *Store) RestoreRecovery(ctx context.Context, chain *consensus.Chain) (*consensus.Accumulator, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	c, err := readCheckpoint(ctx, tx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	meta, err := readMeta(ctx, tx)
	if err != nil {
		return nil, err
	}
	public, err := checkpointFromMeta(meta, c.AccountRoot, c.Accounts)
	if err != nil || *public != *c {
		return nil, errors.Join(err, errors.New("ledger checkpoint and published metadata disagree"))
	}
	tip, err := chain.Lookup(c.Tip)
	if err != nil || tip == nil || tip.Height != c.Height {
		return nil, errors.Join(err, errors.New("ledger checkpoint has no matching validated tip"))
	}
	l := &consensus.Ledger{Accounts: map[proto.Hash]*consensus.Account{}, Escrow: c.Escrow, Blocks: c.Blocks, Txs: c.Txs, SciPaid: c.SciPaid, SciClaims: c.SciClaims}
	rows, err := tx.QueryContext(ctx, recoveryAccountQuery)
	if err != nil {
		return nil, err
	}
	var root proto.Hash
	for rows.Next() {
		account, _, err := scanAccount(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		l.Accounts[account.Addr] = account
		xorRoot(&root, accountChecksum(account))
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return nil, err
	}
	var checksums uint64
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM constella_account_checksums`).Scan(&checksums); err != nil {
		return nil, err
	}
	if root != c.AccountRoot || uint64(len(l.Accounts)) != c.Accounts || checksums != c.Accounts {
		return nil, errors.New("durable account set does not match the committed checkpoint")
	}
	a, err := consensus.ResumeAccumulator(tip, l)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return a, nil
}

func prepareRecoveryAppend(ctx context.Context, tx *sql.Tx, base proto.Hash, nodes []*consensus.Node, l *consensus.Ledger, meta map[string]string) (*ledgerCheckpoint, error) {
	previous, err := readCheckpoint(ctx, tx)
	if err != nil {
		return nil, err
	}
	if previous.Tip != base {
		return nil, ErrStateChanged
	}
	oldMeta, err := readMeta(ctx, tx)
	if err != nil {
		return nil, err
	}
	actual, err := checkpointFromMeta(oldMeta, previous.AccountRoot, previous.Accounts)
	if err != nil || *actual != *previous {
		return nil, errors.Join(err, errors.New("published state differs from durable ledger"))
	}
	undo := recoveryUndo{Previous: *previous, Meta: oldMeta}
	root, count := previous.AccountRoot, previous.Accounts
	addresses := make([]proto.Hash, 0, len(l.Accounts))
	for addr := range l.Accounts {
		addresses = append(addresses, addr)
	}
	slices.SortFunc(addresses, func(a, b proto.Hash) int { return bytes.Compare(a[:], b[:]) })
	for _, addr := range addresses {
		account := l.Accounts[addr]
		if account == nil || account.Addr != addr {
			return nil, errors.New("inconsistent speculative account")
		}
		before, _, err := scanAccount(tx.QueryRowContext(ctx, recoveryAccountQuery+` WHERE a.addr=$1`, addr[:]))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if before != nil {
			xorRoot(&root, accountChecksum(before))
		} else {
			count++
		}
		undo.Accounts = append(undo.Accounts, recoveryAccount{Addr: addr, Before: before})
		checksum := accountChecksum(account)
		xorRoot(&root, checksum)
		if _, err := tx.ExecContext(ctx, `INSERT INTO constella_account_checksums(addr,checksum) VALUES($1,$2)
			ON CONFLICT(addr) DO UPDATE SET checksum=EXCLUDED.checksum`, addr[:], checksum[:]); err != nil {
			return nil, err
		}
	}
	next, err := checkpointFromMeta(meta, root, count)
	if err != nil {
		return nil, err
	}
	for _, n := range nodes {
		undo.Nodes = append(undo.Nodes, n.ID)
	}
	if len(nodes) > 0 {
		data, sum, err := encodeRecovery(undo)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO constella_ledger_undo(tip,record,checksum) VALUES($1,$2,$3)`, next.Tip[:], data, sum[:]); err != nil {
			return nil, err
		}
	}
	return next, nil
}

// RollbackRecovery atomically reverses ONE committed batch. The caller chooses
// how many batches to undo based on the actual common ancestor, never a fixed
// finality depth. Raw shares and verified fork history remain intact.
func (s *Store) RollbackRecovery(ctx context.Context, tip proto.Hash) (proto.Hash, uint32, error) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return proto.Hash{}, 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(0x434f4e53544c)); err != nil {
		return proto.Hash{}, 0, err
	}
	current, err := readCheckpoint(ctx, tx)
	if err != nil || current.Tip != tip {
		return proto.Hash{}, 0, errors.Join(err, ErrStateChanged)
	}
	var data, sum []byte
	if err := tx.QueryRowContext(ctx, `SELECT record,checksum FROM constella_ledger_undo WHERE tip=$1`, tip[:]).Scan(&data, &sum); err != nil {
		return proto.Hash{}, 0, errors.Join(err, ErrRecoveryUndoMissing)
	}
	var undo recoveryUndo
	if err := decodeRecovery(data, sum, &undo); err != nil {
		return proto.Hash{}, 0, err
	}
	if err := validCheckpoint(&undo.Previous); err != nil {
		return proto.Hash{}, 0, err
	}
	if len(undo.Nodes) < 1 || len(undo.Nodes) > consensus.LedgerBatch || undo.Nodes[len(undo.Nodes)-1] != tip ||
		uint64(undo.Previous.Height)+uint64(len(undo.Nodes)) != uint64(current.Height) {
		return proto.Hash{}, 0, errors.New("inconsistent durable undo ancestry")
	}
	root, count := current.AccountRoot, current.Accounts
	seen := map[proto.Hash]bool{}
	for _, old := range undo.Accounts {
		if seen[old.Addr] {
			return proto.Hash{}, 0, errors.New("duplicate durable undo account")
		}
		seen[old.Addr] = true
		account, _, err := scanAccount(tx.QueryRowContext(ctx, recoveryAccountQuery+` WHERE a.addr=$1`, old.Addr[:]))
		if err != nil {
			return proto.Hash{}, 0, err
		}
		xorRoot(&root, accountChecksum(account))
		if old.Before == nil {
			if count == 0 {
				return proto.Hash{}, 0, errors.New("durable undo account count underflow")
			}
			count--
			if _, err := tx.ExecContext(ctx, `DELETE FROM accounts WHERE addr=$1`, old.Addr[:]); err != nil {
				return proto.Hash{}, 0, err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM constella_account_checksums WHERE addr=$1`, old.Addr[:]); err != nil {
				return proto.Hash{}, 0, err
			}
		} else {
			before := old.Before
			if before.Addr != old.Addr {
				return proto.Hash{}, 0, errors.New("durable undo account identity mismatch")
			}
			checksum := accountChecksum(before)
			xorRoot(&root, checksum)
			if _, err := tx.ExecContext(ctx, `UPDATE accounts SET balance=$2,nonce=$3,shares=$4,blocks=$5,earned=$6 WHERE addr=$1`,
				before.Addr[:], u64(before.Balance), u64(before.Nonce), before.Shares, before.Blocks, u64(before.Earned)); err != nil {
				return proto.Hash{}, 0, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE constella_account_checksums SET checksum=$2 WHERE addr=$1`, before.Addr[:], checksum[:]); err != nil {
				return proto.Hash{}, 0, err
			}
		}
	}
	if root != undo.Previous.AccountRoot || count != undo.Previous.Accounts {
		return proto.Hash{}, 0, errors.New("durable undo does not reconstruct the previous account commitment")
	}
	ids := make(pq.ByteaArray, len(undo.Nodes))
	for i, id := range undo.Nodes {
		ids[i] = id[:]
	}
	for _, query := range []string{
		`UPDATE shares SET on_main=false WHERE id=ANY($1)`,
		`UPDATE txs SET status='orphaned' WHERE share_id=ANY($1)`,
		`UPDATE claims SET payable=false WHERE share_id=ANY($1)`,
		`DELETE FROM payouts WHERE block_id=ANY($1)`,
		`DELETE FROM sci_payouts WHERE block_id=ANY($1)`,
	} {
		if _, err := tx.ExecContext(ctx, query, ids); err != nil {
			return proto.Hash{}, 0, err
		}
	}
	undo.Meta["check"], undo.Meta["check_at"], undo.Meta["check_height"], undo.Meta["check_count"] = "pending", "", "0", "0"
	undo.Meta["updated_at"] = time.Now().UTC().Format(time.RFC3339)
	if err := setMeta(ctx, tx, undo.Meta); err != nil {
		return proto.Hash{}, 0, err
	}
	if err := writeCheckpoint(ctx, tx, &undo.Previous); err != nil {
		return proto.Hash{}, 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM constella_ledger_undo WHERE tip=$1`, tip[:]); err != nil {
		return proto.Hash{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		s.state = nil
		return proto.Hash{}, 0, err
	}
	s.state = nil
	return undo.Previous.Tip, undo.Previous.Height, nil
}
