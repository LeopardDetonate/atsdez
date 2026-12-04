// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
package indexer

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/p2p"
	"github.com/craigderington/constella/explorer/internal/store"
)

// NewRecoverable opens persistent, locally validated history. A new database
// starts at genesis; an existing durable database restores its committed state.
// Legacy derived state without a checkpoint is refused rather than trusted.
func NewRecoverable(ctx context.Context, s *store.Store, peer *p2p.Client) (*Indexer, error) {
	h, err := s.NewDurableHistory(ctx)
	if err != nil {
		return nil, err
	}
	c, err := consensus.NewDiskChain(h, 512)
	if err != nil {
		_ = h.Close()
		return nil, err
	}
	cursor, ok := h.(interface {
		RawCursor() int64
		Check() error
	})
	if !ok {
		_ = h.Close()
		return nil, errors.New("durable history lacks recovery input progress")
	}
	return &Indexer{chain: c, store: s, peer: peer, recoverable: true, rawCursor: cursor.RawCursor, storageCheck: cursor.Check}, nil
}

func (x *Indexer) loadRecovery(ctx context.Context, progress func(LoadProgress)) error {
	progress(LoadProgress{Phase: "restoring_state", Height: x.chain.Tip.Height})
	a, err := x.store.RestoreRecovery(ctx, x.chain)
	if err != nil {
		return err
	}
	if a == nil {
		empty := consensus.Build([]*consensus.Node{x.chain.Genesis})
		meta := x.ledgerMeta(x.chain.Genesis, empty)
		meta["check"], meta["check_count"], meta["check_total"] = "pending", "0", "0"
		if err := x.store.InitializeRecovery(ctx, meta); err != nil {
			return err
		}
		a, err = x.store.RestoreRecovery(ctx, x.chain)
		if err != nil || a == nil {
			return errors.Join(err, errors.New("could not restore new genesis checkpoint"))
		}
	}
	x.accounting, x.ledger = a, a.Ledger()
	x.dirty = a.Tip().ID != x.chain.Tip.ID
	if err := x.finishRecoveryTail(ctx); err != nil {
		return err
	}
	start := x.rawCursor()
	processed, err := x.store.StreamRawAfter(ctx, start, func(raw []byte, processed, total int) error {
		if err := x.loadRecord(ctx, raw); err != nil {
			return err
		}
		// Accepted records are persisted parent-first. Refuse an out-of-order
		// imported source before a later sequence could advance the durable
		// cursor past an unresolved earlier orphan.
		if x.chain.OrphanCount() != 0 {
			return errors.New("stored recovery input is not parent ordered; explicit recovery is required")
		}
		x.dirty = true
		if processed%consensus.LedgerBatch == 0 {
			if err := x.finishRecoveryTail(ctx); err != nil {
				return err
			}
		}
		progress(LoadProgress{Phase: "validating_tail", Processed: processed, Total: total, Height: x.chain.Tip.Height})
		return nil
	})
	if err != nil {
		return err
	}
	if x.chain.OrphanCount() != 0 {
		return errors.New("unvalidated recovery suffix has missing parents")
	}
	if err := x.finishRecoveryTail(ctx); err != nil {
		return err
	}
	if x.chain.Tip.Height == 0 {
		// A restored genesis check belongs to the previous connection.
		if err := x.invalidateGenesis(ctx); err != nil {
			return err
		}
	}
	log.Printf("indexer: recovered committed state at height %d; validated %d outstanding records after cursor %d", x.accounting.Tip().Height, processed, start)
	progress(LoadProgress{Phase: "history_loaded", Processed: processed, Total: processed, Height: x.chain.Tip.Height})
	return nil
}

func (x *Indexer) finishRecoveryTail(ctx context.Context) error {
	for x.dirty {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := x.flushRecovery(ctx); err != nil {
			return err
		}
	}
	return nil
}

func recoveryCommonAncestor(a, b *consensus.Node) (*consensus.Node, error) {
	for a != nil && b != nil && a.ID != b.ID {
		var err error
		if a.Height >= b.Height {
			a, err = a.ParentNode()
		} else {
			b, err = b.ParentNode()
		}
		if err != nil {
			return nil, err
		}
	}
	if a == nil || b == nil {
		return nil, errors.New("recovery fork has no common genesis")
	}
	return a, nil
}

func (x *Indexer) restoreCommitted(ctx context.Context) error {
	a, err := x.store.RestoreRecovery(ctx, x.chain)
	if err != nil || a == nil {
		return errors.Join(err, errors.New("committed ledger checkpoint is unavailable"))
	}
	x.accounting, x.ledger = a, a.Ledger()
	x.dirty = a.Tip().ID != x.chain.Tip.ID
	x.observeCommit()
	return nil
}

func (x *Indexer) flushRecovery(ctx context.Context) error {
	if err := x.chain.Err(); err != nil {
		return err
	}
	if x.accounting == nil {
		return errors.New("durable accounting was not restored")
	}
	u, err := x.accounting.Prepare(x.chain.Tip)
	if errors.Is(err, consensus.ErrLedgerReorg) {
		ancestor, err := recoveryCommonAncestor(x.accounting.Tip(), x.chain.Tip)
		if err != nil {
			return err
		}
		tip, height := x.accounting.Tip().ID, x.accounting.Tip().Height
		for height > ancestor.Height {
			tip, height, err = x.store.RollbackRecovery(ctx, tip)
			if err != nil {
				return fmt.Errorf("rollback to fork ancestor: %w", err)
			}
		}
		return x.restoreCommitted(ctx)
	}
	if err != nil {
		return err
	}
	if err := x.store.ApplyAppend(ctx, u.Base, u.Nodes, u.Delta, x.ledgerMeta(u.Tip, u.Delta)); err != nil {
		// The committed checkpoint resolves a lost COMMIT reply without
		// applying credits twice or replaying genesis to reconstruct RAM.
		if errors.Is(err, store.ErrStateChanged) {
			return x.restoreCommitted(ctx)
		}
		return err
	}
	if err := x.accounting.Commit(u); err != nil {
		return err
	}
	x.ledger = x.accounting.Ledger()
	x.dirty = u.Tip.ID != x.chain.Tip.ID
	x.observeCommit()
	return nil
}

// RecoveryError is checked only after Run has returned to its lifecycle owner.
func (x *Indexer) RecoveryError() error {
	return errors.Join(x.recoveryErr, x.chain.Err())
}
