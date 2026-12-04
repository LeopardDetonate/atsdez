package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/statetree"
)

// ReadAccount returns owned data and a proof from one repeatable-read SQL
// snapshot. expectedTip is mandatory: a lagging or forked ledger cannot answer
// for the chain's newer tip. Absence is returned only after proof verification.
func (l *AuthenticatedLedger) ReadAccount(ctx context.Context, expectedTip, addr proto.Hash) (AuthenticatedState, consensus.Account, bool, statetree.Proof, error) {
	var c AuthenticatedState
	var a consensus.Account
	var proof statetree.Proof
	tx, err := l.store.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return c, a, false, proof, err
	}
	defer tx.Rollback()
	if err := requireVerified(ctx, tx); err != nil {
		return c, a, false, proof, err
	}
	c, err = authReadCheckpoint(ctx, tx, false)
	if err != nil {
		return c, a, false, proof, err
	}
	if c.Tip != expectedTip {
		return c, a, false, proof, errors.New("authenticated account checkpoint is at another tip")
	}
	if err := checkAuthCounts(ctx, tx, c); err != nil {
		return c, a, false, proof, err
	}
	v := newAuthView(ctx, tx, c)
	if err := v.expect(totalsKey(), c.totalsValue(), true); err != nil {
		return c, a, false, proof, err
	}
	a, ok, err := v.read(addr)
	if err != nil {
		return c, a, false, proof, err
	}
	_, _, proof, err = v.tree.Get(accountKey(addr))
	if err != nil {
		return c, a, false, proof, err
	}
	if err := tx.Commit(); err != nil {
		return c, a, false, proof, err
	}
	return c, a, ok, proof, nil
}

// Checkpoint validates the bounded continuation and totals without enumerating
// accounts. It publishes no new state and never accepts a downloaded snapshot.
func (l *AuthenticatedLedger) Checkpoint(ctx context.Context) (AuthenticatedState, error) {
	l.store.stateMu.Lock()
	defer l.store.stateMu.Unlock()
	tx, err := l.store.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return AuthenticatedState{}, err
	}
	defer tx.Rollback()
	if err := requireVerified(ctx, tx); err != nil {
		return AuthenticatedState{}, err
	}
	c, err := authReadCheckpoint(ctx, tx, false)
	if err != nil {
		return c, err
	}
	check := &AuthenticatedLedger{store: l.store, chain: l.chain}
	if err := check.restore(ctx, tx, c); err != nil {
		return c, err
	}
	return c, tx.Commit()
}
