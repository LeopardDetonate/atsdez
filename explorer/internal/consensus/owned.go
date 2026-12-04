package consensus

import (
	"errors"

	"github.com/craigderington/constella/explorer/internal/proto"
)

// ResumeOwnedAccumulator restores bounded continuation context and totals only.
// The caller must validate the persisted checkpoint and reader's transaction.
// This function never enumerates accounts or trusts a downloaded snapshot.
func ResumeOwnedAccumulator(tip *Node, totals *Ledger) (*Accumulator, error) {
	if totals == nil || len(totals.Accounts) != 0 || totals.base != nil || totals.read != nil {
		return nil, errors.New("owned recovery requires totals without an account snapshot")
	}
	a, err := ResumeAccumulator(tip, ledgerTotals(totals, map[proto.Hash]*Account{}))
	if err != nil {
		return nil, err
	}
	a.owned = true
	a.ledger.Accounts = nil
	return a, nil
}

// PrepareOwned shares the original payment/reward/science arithmetic, obtaining
// only touched accounts through an owned transaction-bound reader. Failed or
// abandoned preparation never changes the committed accumulator or SQL.
func (a *Accumulator) PrepareOwned(tip *Node, read AccountReader) (update *LedgerUpdate, err error) {
	if !a.owned || read == nil {
		return nil, errors.New("missing owned account reader")
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			if failure, ok := recovered.(accountReadFailure); ok {
				update, err = nil, failure.cause
			} else {
				panic(recovered)
			}
		}
	}()
	base := ledgerTotals(a.ledger, nil)
	base.read = read
	return a.prepare(tip, base)
}
