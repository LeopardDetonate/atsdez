// 📡 Signals → https://194-242-56-10.sslip.io/m/gh
package consensus

import (
	"errors"
	"slices"

	"github.com/craigderington/constella/explorer/internal/proto"
)

// ResumeAccumulator reconstructs the bounded reward and science context of a
// previously validated, committed ledger. The caller must verify that state
// and tip belong to the same durable transaction and network before calling.
// This is not an entry point for trusting a downloaded or unvalidated snapshot.
// Accounts are taken over on success, as with NewAccumulator.
func ResumeAccumulator(tip *Node, state *Ledger) (*Accumulator, error) {
	if tip == nil || tip.Msg == nil || state == nil || state.Accounts == nil || state.base != nil {
		return nil, errors.New("missing committed recovery state")
	}
	for addr, account := range state.Accounts {
		if account == nil || account.Addr != addr {
			return nil, errors.New("inconsistent recovered account identity")
		}
	}
	genesis := proto.Genesis()
	genesisID := genesis.ID()
	if tip.Height == 0 {
		if tip.ID != genesisID || len(state.Accounts) != 0 || state.Escrow != 0 || state.Blocks != 0 || state.Txs != 0 || state.SciPaid != 0 || state.SciClaims != 0 {
			return nil, errors.New("nonempty or foreign genesis recovery state")
		}
		return NewAccumulator(tip, ledgerTotals(state, state.Accounts))
	}

	window := uint32(max(proto.PPLNSN, proto.SciWindow))
	start := uint32(1)
	if tip.Height >= window {
		start = tip.Height - window + 1
	}
	// A science payout in the reward window can depend on an earlier claim in
	// the SAME epoch. Start at that epoch's first share, not at the window edge.
	anchor := SciEpoch(start)
	limit := int(window) + proto.SciEpoch
	var context []*Node
	n := tip
	for height := tip.Height; height > anchor; height-- {
		if n == nil || n.Msg == nil || n.Height != height || n.Msg.Share.Height != height || len(context) >= limit || len(n.Msg.Claims) > proto.MaxSci {
			return nil, errors.New("incomplete or oversized recovery ancestry")
		}
		context = append(context, n)
		parent, err := n.ParentNode()
		if err != nil {
			return nil, err
		}
		if parent == nil || parent.Height+1 != height || n.Msg.Share.Prev != parent.ID {
			return nil, errors.New("inconsistent recovery parent")
		}
		n = parent
	}
	if anchor == 0 && (n == nil || n.ID != genesisID) {
		return nil, errors.New("foreign recovery genesis")
	}
	slices.Reverse(context)
	full := ledgerTotals(state, state.Accounts)
	full.SciPayable = map[TxKey]bool{}
	seen := map[scienceKey]bool{}
	var epoch uint32
	for _, node := range context {
		current := SciEpoch(node.Height)
		if current != epoch {
			clear(seen)
			epoch = current
		}
		for i, claim := range node.Msg.Claims {
			key := scienceKey{node.Msg.Share.Miner, claim.K}
			payable := !seen[key]
			seen[key] = true
			if node.Height >= start {
				full.SciPayable[TxKey{node.ID, i}] = payable
			}
		}
	}
	return NewAccumulator(tip, full)
}
