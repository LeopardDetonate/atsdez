// 📡 Signals → https://194-242-56-10.sslip.io/m/gh
package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/statetree"
)

type authView struct {
	ctx    context.Context
	tx     *sql.Tx
	nodes  *authNodes
	tree   *statetree.Tree
	before map[proto.Hash]*consensus.Account
}

func newAuthView(ctx context.Context, tx *sql.Tx, c AuthenticatedState) *authView {
	nodes := &authNodes{ctx: ctx, tx: tx, base: c.Ref, cache: map[statetree.Location]authNode{}}
	return &authView{ctx: ctx, tx: tx, nodes: nodes, tree: &statetree.Tree{Store: nodes, Ref: c.Ref}, before: map[proto.Hash]*consensus.Account{}}
}
func accountKey(addr proto.Hash) proto.Hash {
	k, _ := statetree.RecordKey(statetree.AccountRecord, addr)
	return k
}
func totalsKey() proto.Hash {
	k, _ := statetree.RecordKey(statetree.TotalsRecord, proto.Hash{})
	return k
}
func accountValue(a *consensus.Account) proto.Hash {
	return statetree.AccountValue(a.Addr, a.Balance, a.Nonce, uint64(a.Shares))
}
func (v *authView) expect(key, value proto.Hash, present bool) error {
	if err := v.nodes.preload(key); err != nil {
		return err
	}
	got, ok, _, err := v.tree.Get(key)
	if err != nil {
		return err
	}
	if ok != present || (ok && got != value) {
		return errors.New("authenticated value/preimage mismatch")
	}
	return nil
}
func (v *authView) read(addr proto.Hash) (consensus.Account, bool, error) {
	if a, ok := v.before[addr]; ok {
		if a == nil {
			return consensus.Account{}, false, nil
		}
		return *a, true, nil
	}
	if len(v.before) >= authMaxAccounts {
		return consensus.Account{}, false, errors.New("authenticated account delta exceeds bound")
	}
	a, _, err := scanAccount(v.tx.QueryRowContext(v.ctx, `SELECT a.addr,a.balance::text,a.nonce::text,a.shares,a.blocks,a.earned::text,c.checksum
 FROM accounts a LEFT JOIN constella_auth_accounts c ON c.addr=a.addr WHERE a.addr=$1`, addr[:]))
	if errors.Is(err, sql.ErrNoRows) {
		if err := v.expect(accountKey(addr), proto.Hash{}, false); err != nil {
			return consensus.Account{}, false, err
		}
		v.before[addr] = nil
		return consensus.Account{}, false, nil
	}
	if err != nil {
		return consensus.Account{}, false, err
	}
	if a.Addr != addr {
		return consensus.Account{}, false, errors.New("authenticated account identity mismatch")
	}
	if err := v.expect(accountKey(addr), accountValue(a), true); err != nil {
		return consensus.Account{}, false, err
	}
	v.before[addr] = a
	return *a, true, nil
}

// contextNodes loads only the fixed reward/science continuation window from
// this exact branch. Historical ancestry stays on disk, including during reorg.
func contextNodes(tip *consensus.Node) (map[uint32]*consensus.Node, error) {
	nodes := map[uint32]*consensus.Node{}
	for n := tip; n != nil && n.Height >= authStart(tip.Height) && n.Height > 0; {
		if n.Height > tip.Height || n.Msg.Share.Height != n.Height || n.ID != n.Msg.Share.ID() || len(n.Msg.Raw) > statetree.MaxContextBytes {
			return nil, errors.New("invalid authenticated continuation node")
		}
		parsed, err := proto.ParseMsg(n.Msg.Raw)
		if err != nil || parsed.Share.ID() != n.ID || proto.ShareRoot(parsed.Txs, parsed.Claims) != parsed.Share.TxRoot {
			return nil, errors.New("invalid authenticated continuation encoding")
		}
		nodes[n.Height] = n
		parent, err := n.ParentNode()
		if err != nil {
			return nil, err
		}
		if parent == nil || parent.Height+1 != n.Height || parent.ID != n.Msg.Share.Prev {
			return nil, errors.New("missing authenticated continuation ancestry")
		}
		n = parent
	}
	if uint64(len(nodes)) != authContextCount(tip.Height) {
		return nil, errors.New("incomplete authenticated continuation")
	}
	return nodes, nil
}
func (v *authView) verifyContext(tip *consensus.Node) error {
	nodes, err := contextNodes(tip)
	if err != nil {
		return err
	}
	rows, err := v.tx.QueryContext(v.ctx, `SELECT height,raw FROM constella_auth_context ORDER BY height`)
	if err != nil {
		return err
	}
	// Close SQL rows before issuing further queries (also safe with one connection).
	raw := map[uint32][]byte{}
	for rows.Next() {
		var h int64
		var b []byte
		if err := rows.Scan(&h, &b); err != nil {
			rows.Close()
			return err
		}
		if h < 1 || h > int64(tip.Height) || len(raw) >= int(authContextCount(tip.Height)) {
			rows.Close()
			return errors.New("unexpected authenticated context row")
		}
		raw[uint32(h)] = b
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(raw) != len(nodes) {
		return errors.New("authenticated context count mismatch")
	}
	for h, n := range nodes {
		if !bytes.Equal(raw[h], n.Msg.Raw) {
			return errors.New("authenticated context differs from verified branch")
		}
		val, err := statetree.ContextValue(uint64(h), n.ID, raw[h])
		if err != nil {
			return err
		}
		if err := v.expect(statetree.ContextKey(uint64(h)), val, true); err != nil {
			return err
		}
	}
	return nil
}
func (v *authView) transitionContext(old, tip *consensus.Node) error {
	// Intersections are identical ancestry; only the changed bounded fringe is
	// touched. An undo can recover an expired epoch from verified history.
	if !((tip.Height == old.Height+1 && tip.Msg.Share.Prev == old.ID) ||
		(old.Height == tip.Height+1 && old.Msg.Share.Prev == tip.ID)) {
		return errors.New("context transition requires adjacent verified tips")
	}
	before, err := contextFringe(old, tip.Height)
	if err != nil {
		return err
	}
	after, err := contextFringe(tip, old.Height)
	if err != nil {
		return err
	}
	for h, n := range before {
		if next := after[h]; next != nil && next.ID == n.ID {
			continue
		}
		var raw []byte
		if err := v.tx.QueryRowContext(v.ctx, `SELECT raw FROM constella_auth_context WHERE height=$1`, h).Scan(&raw); err != nil {
			return err
		}
		if !bytes.Equal(raw, n.Msg.Raw) {
			return errors.New("corrupt expiring authenticated context")
		}
		val, err := statetree.ContextValue(uint64(h), n.ID, raw)
		if err != nil {
			return err
		}
		key := statetree.ContextKey(uint64(h))
		if err := v.expect(key, val, true); err != nil {
			return err
		}
		if err := v.tree.Delete(key); err != nil {
			return err
		}
		if _, err := v.tx.ExecContext(v.ctx, `DELETE FROM constella_auth_context WHERE height=$1`, h); err != nil {
			return err
		}
	}
	for h, n := range after {
		if prev := before[h]; prev != nil && prev.ID == n.ID {
			continue
		}
		key := statetree.ContextKey(uint64(h))
		if err := v.expect(key, proto.Hash{}, false); err != nil {
			return err
		}
		val, err := statetree.ContextValue(uint64(h), n.ID, n.Msg.Raw)
		if err != nil {
			return err
		}
		if err := v.tree.Set(key, val); err != nil {
			return err
		}
		if _, err := v.tx.ExecContext(v.ctx, `INSERT INTO constella_auth_context(height,raw) VALUES($1,$2)`, h, n.Msg.Raw); err != nil {
			return err
		}
	}
	return nil
}

// contextFringe returns only heights outside the other continuation interval.
// Ordinary extensions read one node; only epoch edges read an older fringe.
func contextFringe(tip *consensus.Node, other uint32) (map[uint32]*consensus.Node, error) {
	out := map[uint32]*consensus.Node{}
	lo, otherLo := authStart(tip.Height), authStart(other)
	end := tip.Height
	if lo >= otherLo && end <= other {
		return out, nil
	}
	for n := tip; n != nil && n.Height >= lo && n.Height > 0; {
		if n.Height > other || n.Height < otherLo {
			if n.ID != n.Msg.Share.ID() || n.Msg.Share.Height != n.Height || len(n.Msg.Raw) > statetree.MaxContextBytes {
				return nil, errors.New("invalid continuation fringe")
			}
			parsed, err := proto.ParseMsg(n.Msg.Raw)
			if err != nil || parsed.Share.ID() != n.ID || proto.ShareRoot(parsed.Txs, parsed.Claims) != parsed.Share.TxRoot {
				return nil, errors.New("invalid continuation fringe encoding")
			}
			out[n.Height] = n
		}
		if n.Height == lo || (lo >= otherLo && n.Height <= other+1) {
			break
		}
		parent, err := n.ParentNode()
		if err != nil {
			return nil, err
		}
		if parent == nil || parent.Height+1 != n.Height {
			return nil, errors.New("missing continuation fringe ancestor")
		}
		n = parent
	}
	want := uint64(0)
	for h := lo; h <= end && h > 0; h++ {
		if h > other || h < otherLo {
			want++
		}
	}
	if uint64(len(out)) != want {
		return nil, errors.New("incomplete continuation fringe")
	}
	return out, nil
}
func (l *AuthenticatedLedger) restore(ctx context.Context, tx *sql.Tx, c AuthenticatedState) error {
	if err := validateAuth(c); err != nil {
		return err
	}
	if err := checkAuthCounts(ctx, tx, c); err != nil {
		return err
	}
	tip, err := l.chain.Lookup(c.Tip)
	if err != nil {
		return err
	}
	if tip == nil || tip.Height != c.Height {
		return errors.New("authenticated tip missing from verified history")
	}
	view := newAuthView(ctx, tx, c)
	if err := view.expect(totalsKey(), c.totalsValue(), true); err != nil {
		return err
	}
	if err := view.verifyContext(tip); err != nil {
		return err
	}
	meta, err := readMeta(ctx, tx)
	if err != nil {
		return err
	}
	for _, key := range []string{"tip", "height", "escrow", "txs", "sci_paid", "blocks", "sci_claims", "network", "chain_id", "state_backend", "state_root", "state_checkpoint"} {
		if meta[key] != authMeta(c, tip, l.chain.Len())[key] {
			return fmt.Errorf("authenticated metadata mismatch: %s", key)
		}
	}
	acc, err := consensus.ResumeOwnedAccumulator(tip, c.totals())
	if err != nil {
		return err
	}
	l.acc, l.state = acc, c
	return nil
}
