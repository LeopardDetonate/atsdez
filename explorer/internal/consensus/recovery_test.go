// 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
package consensus

import (
	"reflect"
	"strconv"
	"testing"

	"github.com/craigderington/constella/explorer/internal/proto"
)

func TestResumeAccountingMatchesFullReplayAcrossEpochs(t *testing.T) {
	path := accountingPath(1_600, proto.MaxSci)
	for _, height := range []int{0, 1, 2, 255, 256, 257, 300, 511, 512, 513, 780, 1_025, 1_537} {
		t.Run(strconv.Itoa(height), func(t *testing.T) {
			full := Build(path[:height+1])
			expected, err := NewAccumulator(path[height], full)
			if err != nil {
				t.Fatal(err)
			}
			// Recovery deliberately receives no historical payable/outcome maps.
			actual, err := ResumeAccumulator(path[height], ledgerTotals(full, full.Accounts))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(actual.window, expected.window) || !reflect.DeepEqual(actual.seen, expected.seen) || actual.epoch != expected.epoch {
				t.Fatal("restored reward/science context differs from full replay")
			}
			end := min(height+LedgerBatch, len(path)-1)
			u, err := actual.Prepare(path[end])
			if err != nil {
				t.Fatal(err)
			}
			want := Build(path[:end+1])
			assertBatch(t, u, want)
			if err := actual.Commit(u); err != nil {
				t.Fatal(err)
			}
			assertAccounting(t, actual.Ledger(), want)
		})
	}
}

func TestResumeAccountingDoesNotTraverseOldHistory(t *testing.T) {
	path := accountingPath(1_600, proto.MaxSci)
	full := Build(path)
	window := uint32(max(proto.PPLNSN, proto.SciWindow))
	anchor := SciEpoch(path[len(path)-1].Height - window + 1)
	// No ancestry before this anchor is available. Loading the saved state must
	// not walk back to genesis or reconstruct the whole historical ledger.
	path[anchor].Parent = nil
	actual, err := ResumeAccumulator(path[len(path)-1], ledgerTotals(full, full.Accounts))
	if err != nil {
		t.Fatal(err)
	}
	assertAccounting(t, actual.Ledger(), full)
	if len(actual.window) > int(window) || len(actual.seen) > proto.SciEpoch*proto.MaxSci {
		t.Fatal("unbounded recovery context")
	}
}

func TestResumeAccountingRejectsMissingOrInconsistentState(t *testing.T) {
	tests := []struct {
		name       string
		breakState func([]*Node, *Ledger)
	}{
		{"missing parent", func(path []*Node, _ *Ledger) { path[len(path)-1].Parent = nil }},
		{"wrong parent", func(path []*Node, _ *Ledger) { path[len(path)-1].Msg.Share.Prev = proto.Hash{99} }},
		{"wrong height", func(path []*Node, _ *Ledger) { path[len(path)-1].Height-- }},
		{"missing message", func(path []*Node, _ *Ledger) { path[len(path)-1].Msg = nil }},
		{"wrong account identity", func(_ []*Node, state *Ledger) { state.Accounts[proto.Hash{99}] = &Account{Addr: proto.Hash{98}} }},
		{"nil account", func(_ []*Node, state *Ledger) { state.Accounts[proto.Hash{99}] = nil }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := accountingPath(780, proto.MaxSci)
			full := Build(path)
			state := ledgerTotals(full, full.Accounts)
			test.breakState(path, state)
			if _, err := ResumeAccumulator(path[len(path)-1], state); err == nil {
				t.Fatal("accepted inconsistent recovery state")
			}
		})
	}
	genesis := NewChain().Genesis
	if _, err := ResumeAccumulator(genesis, &Ledger{Accounts: map[proto.Hash]*Account{}, Blocks: 1}); err == nil {
		t.Fatal("accepted nonempty genesis state")
	}
}
