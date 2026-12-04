// 📡 Signals → https://194-242-56-10.sslip.io/m/gh
package store

import (
	"context"
	"errors"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/statetree"
)

// PublishedAccount gates current reads against the preferred verified-history
// tip, even at the same height. Historical SQL coverage is independent.
func (s *Store) PublishedAccount(ctx context.Context, addr proto.Hash) (AuthenticatedState, consensus.Account, bool, statetree.Proof, error) {
	var tip []byte
	if err := s.DB.QueryRowContext(ctx, `SELECT tip FROM constella_history_state WHERE id=true`).Scan(&tip); err != nil {
		return AuthenticatedState{}, consensus.Account{}, false, statetree.Proof{}, err
	}
	if len(tip) != 32 {
		return AuthenticatedState{}, consensus.Account{}, false, statetree.Proof{}, errors.New("invalid preferred proof tip")
	}
	l := &AuthenticatedLedger{store: s}
	return l.ReadAccount(ctx, proto.Hash(tip), addr)
}
