package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
)

type authPreimage struct {
	Addr   proto.Hash
	Before *consensus.Account
}
type authUndo struct {
	Before, After AuthenticatedState
	Accounts      []authPreimage
}

func authReadUndo(ctx context.Context, tx *sql.Tx, c AuthenticatedState) (authUndo, error) {
	var b, sum []byte
	var u authUndo
	err := tx.QueryRowContext(ctx, `SELECT record,checksum FROM constella_auth_undo WHERE tip=$1`, c.Tip[:]).Scan(&b, &sum)
	if errors.Is(err, sql.ErrNoRows) {
		b, sum, err = archivedUndo(ctx, tx, c)
	}
	if err != nil {
		return u, err
	}
	if err := authDecode(b, sum, authMaxUndo, &u); err != nil {
		return u, err
	}
	if err := validateAuth(u.Before); err != nil {
		return u, err
	}
	if err := validateAuth(u.After); err != nil {
		return u, err
	}
	if u.After != c || u.Before.Height+1 != c.Height || len(u.Accounts) > authMaxAccounts {
		return u, errors.New("invalid authenticated undo checkpoint")
	}
	seen := map[proto.Hash]bool{}
	for _, entry := range u.Accounts {
		if seen[entry.Addr] || (entry.Before != nil && entry.Before.Addr != entry.Addr) {
			return u, errors.New("invalid authenticated undo preimage")
		}
		seen[entry.Addr] = true
	}
	return u, nil
}
func authPutAccount(ctx context.Context, tx *sql.Tx, a *consensus.Account) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO accounts(addr,balance,nonce,shares,blocks,earned) VALUES($1,$2,$3,$4,$5,$6)
 ON CONFLICT(addr) DO UPDATE SET balance=EXCLUDED.balance,nonce=EXCLUDED.nonce,shares=EXCLUDED.shares,blocks=EXCLUDED.blocks,earned=EXCLUDED.earned`,
		a.Addr[:], u64(a.Balance), u64(a.Nonce), a.Shares, a.Blocks, u64(a.Earned)); err != nil {
		return err
	}
	return authPutChecksum(ctx, tx, a)
}
func authPutChecksum(ctx context.Context, tx *sql.Tx, a *consensus.Account) error {
	sum := accountChecksum(a)
	_, err := tx.ExecContext(ctx, `INSERT INTO constella_auth_accounts(addr,checksum) VALUES($1,$2) ON CONFLICT(addr) DO UPDATE SET checksum=EXCLUDED.checksum`, a.Addr[:], sum[:])
	return err
}
func authSortedAccounts(accounts map[proto.Hash]*consensus.Account) []proto.Hash {
	keys := make([]proto.Hash, 0, len(accounts))
	for k := range accounts {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b proto.Hash) int { return bytes.Compare(a[:], b[:]) })
	return keys
}
func (l *AuthenticatedLedger) begin(ctx context.Context) (*sql.Tx, AuthenticatedState, error) {
	tx, err := l.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, AuthenticatedState{}, err
	}
	fail := func(err error) (*sql.Tx, AuthenticatedState, error) {
		tx.Rollback()
		return nil, AuthenticatedState{}, err
	}
	if err := authWriter(ctx, tx); err != nil {
		return fail(err)
	}
	if err := requireVerified(ctx, tx); err != nil {
		return fail(err)
	}
	c, err := authReadCheckpoint(ctx, tx, true)
	if err != nil {
		return fail(err)
	}
	if l.acc == nil || l.state != c {
		if err := l.restore(ctx, tx, c); err != nil {
			return fail(err)
		}
	}
	if err := checkAuthCounts(ctx, tx, c); err != nil {
		return fail(err)
	}
	return tx, c, nil
}
func (l *AuthenticatedLedger) commit(ctx context.Context, tx *sql.Tx, c AuthenticatedState, tip *consensus.Node) error {
	if err := authWriteCheckpoint(ctx, tx, c); err != nil {
		return err
	}
	if err := setMeta(ctx, tx, authMeta(c, tip, l.chain.Len())); err != nil {
		return err
	}
	if err := checkAuthCounts(ctx, tx, c); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		l.acc = nil
		return err
	}
	return nil
}
func (l *AuthenticatedLedger) append(ctx context.Context, n *consensus.Node) error {
	tx, c, err := l.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if n.Height != c.Height+1 || n.Msg.Share.Prev != c.Tip {
		return errors.New("authenticated append base changed; retry reconciliation")
	}
	v := newAuthView(ctx, tx, c)
	if err := v.expect(totalsKey(), c.totalsValue(), true); err != nil {
		return err
	}
	u, err := l.acc.PrepareOwned(n, v.read)
	if err != nil {
		return err
	}
	if len(u.Nodes) != 1 || u.Base != c.Tip || len(u.Delta.Accounts) > authMaxAccounts {
		return errors.New("unbounded authenticated update")
	}
	journal := authUndo{Before: c}
	for _, addr := range authSortedAccounts(u.Delta.Accounts) {
		a := u.Delta.Accounts[addr]
		before, ok := v.before[addr]
		if !ok {
			return errors.New("account write without authenticated read")
		}
		if before != nil && *before == *a {
			continue
		}
		journal.Accounts = append(journal.Accounts, authPreimage{Addr: addr, Before: before})
		if err := v.tree.Set(accountKey(addr), accountValue(a)); err != nil {
			return err
		}
	}
	if err := applyAppendRows(ctx, tx, u.Nodes, u.Delta); err != nil {
		return err
	}
	for _, a := range u.Delta.Accounts {
		if err := authPutChecksum(ctx, tx, a); err != nil {
			return err
		}
	}
	if err := v.transitionContext(l.acc.Tip(), n); err != nil {
		return err
	}
	next := c
	next.Tip, next.Height = n.ID, n.Height
	next.Escrow, next.Txs, next.SciPaid = u.Delta.Escrow, u.Delta.Txs, u.Delta.SciPaid
	next.Blocks, next.SciClaims = u.Delta.Blocks, u.Delta.SciClaims
	if err := v.tree.Set(totalsKey(), next.totalsValue()); err != nil {
		return err
	}
	if err := v.nodes.flush(); err != nil {
		return err
	}
	counts, err := readAuthCounts(ctx, tx)
	if err != nil {
		return err
	}
	next.Accounts = uint64(counts.accounts)
	next.Records = next.Accounts + authContextCount(next.Height) + 1
	next.Ref = v.tree.Ref
	next.MapRoot, err = next.Ref.Root()
	if err != nil {
		return err
	}
	next.Commitment = next.common().Value()
	journal.After = next
	b, sum, err := authEncode(journal, authMaxUndo)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO constella_auth_undo(tip,record,checksum) VALUES($1,$2,$3)`, next.Tip[:], b, sum[:]); err != nil {
		return err
	}
	if err := l.commit(ctx, tx, next, n); err != nil {
		return err
	}
	// The speculative delta cannot become visible in RAM before SQL COMMIT.
	if err := l.acc.Commit(u); err != nil {
		l.acc = nil
		return err
	}
	l.state = next
	return nil
}
func (l *AuthenticatedLedger) rewind(ctx context.Context, expected AuthenticatedState) error {
	tx, c, err := l.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if c != expected {
		return errors.New("authenticated undo base changed; retry reconciliation")
	}
	if err := ensureHistoryRange(ctx, tx, c.Height); err != nil {
		return err
	}
	u, err := authReadUndo(ctx, tx, c)
	if err != nil {
		return err
	}
	parent, err := l.acc.Tip().ParentNode()
	if err != nil {
		return err
	}
	if parent == nil || parent.ID != u.Before.Tip {
		return errors.New("authenticated undo parent mismatch")
	}
	v := newAuthView(ctx, tx, c)
	if err := v.expect(totalsKey(), c.totalsValue(), true); err != nil {
		return err
	}
	for _, entry := range u.Accounts {
		if _, ok, err := v.read(entry.Addr); err != nil {
			return err
		} else if !ok {
			return errors.New("undo current account is missing")
		}
		if entry.Before == nil {
			if err := v.tree.Delete(accountKey(entry.Addr)); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM accounts WHERE addr=$1`, entry.Addr[:]); err != nil {
				return err
			}
		} else {
			if err := v.tree.Set(accountKey(entry.Addr), accountValue(entry.Before)); err != nil {
				return err
			}
			if err := authPutAccount(ctx, tx, entry.Before); err != nil {
				return err
			}
		}
	}
	if err := v.transitionContext(l.acc.Tip(), parent); err != nil {
		return err
	}
	if err := v.tree.Set(totalsKey(), u.Before.totalsValue()); err != nil {
		return err
	}
	if v.tree.Ref != u.Before.Ref {
		return errors.New("authenticated undo did not reproduce previous root")
	}
	if err := v.nodes.flush(); err != nil {
		return err
	}
	for _, query := range []string{
		`UPDATE shares SET on_main=false WHERE id=$1`,
		`UPDATE txs SET status='orphaned' WHERE share_id=$1`,
		`UPDATE claims SET payable=false WHERE share_id=$1`,
		`DELETE FROM payouts WHERE block_id=$1`, `DELETE FROM sci_payouts WHERE block_id=$1`,
		`DELETE FROM constella_auth_undo WHERE tip=$1`,
	} {
		if _, err := tx.ExecContext(ctx, query, c.Tip[:]); err != nil {
			return err
		}
	}
	// Reconstruct bounded context before publication, so a missing ancestor
	// aborts this entire undo rather than leaving an unusable committed tip.
	if yes, err := partitioned(ctx, tx); err != nil {
		return err
	} else if yes {
		if _, err := tx.ExecContext(ctx, `UPDATE constella_history_retention SET undo_floor=LEAST(undo_floor,$1) WHERE id=true`, u.Before.Height); err != nil {
			return err
		}
	}
	acc, err := consensus.ResumeOwnedAccumulator(parent, u.Before.totals())
	if err != nil {
		return err
	}
	if err := l.commit(ctx, tx, u.Before, parent); err != nil {
		return err
	}
	l.acc, l.state = acc, u.Before
	return nil
}

// Sync accounts the preferred verified branch one atomic share at a time.
// A deep reorg is fully journal-preflighted before its first durable rewind;
// there is no in-memory history list or fixed reorg-depth cutoff.
func (l *AuthenticatedLedger) Sync(ctx context.Context) error {
	l.store.stateMu.Lock()
	defer l.store.stateMu.Unlock()
	if err := l.chain.Err(); err != nil {
		return err
	}
	tx, c, err := l.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	a, b := l.acc.Tip(), l.chain.Tip
	for a.Height > b.Height {
		a, err = a.ParentNode()
		if err != nil {
			return err
		}
		if a == nil {
			return errors.New("missing ledger ancestor")
		}
	}
	for b.Height > a.Height {
		b, err = b.ParentNode()
		if err != nil {
			return err
		}
		if b == nil {
			return errors.New("missing preferred ancestor")
		}
	}
	for a.ID != b.ID {
		a, err = a.ParentNode()
		if err != nil {
			return err
		}
		b, err = b.ParentNode()
		if err != nil {
			return err
		}
		if a == nil || b == nil {
			return errors.New("authenticated reorg changed genesis")
		}
	}
	common := a
	preflight := c
	node := l.acc.Tip()
	for preflight.Height > common.Height {
		u, err := authReadUndo(ctx, tx, preflight)
		if err != nil {
			return err
		}
		parent, err := node.ParentNode()
		if err != nil {
			return err
		}
		if parent == nil || parent.ID != u.Before.Tip || parent.Height != u.Before.Height {
			return errors.New("authenticated undo ancestry mismatch")
		}
		preflight, node = u.Before, parent
	}
	if preflight.Tip != common.ID {
		return errors.New("authenticated undo preflight missed fork")
	}
	if err := tx.Commit(); err != nil {
		l.acc = nil
		return err
	}
	for l.state.Height > common.Height {
		if err := l.rewind(ctx, l.state); err != nil {
			return err
		}
	}
	for l.state.Height < l.chain.Tip.Height {
		nodes, err := l.chain.Canonical(l.state.Height+1, 1)
		if err != nil {
			return err
		}
		if len(nodes) != 1 {
			return errors.New("preferred authenticated successor missing")
		}
		if err := l.append(ctx, nodes[0]); err != nil {
			return err
		}
	}
	if l.state.Tip != l.chain.Tip.ID {
		return errors.New("preferred tip changed during authenticated reconciliation")
	}
	return nil
}
