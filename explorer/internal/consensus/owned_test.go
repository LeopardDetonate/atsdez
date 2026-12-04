// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
package consensus

import (
	"errors"
	"reflect"
	"testing"

	"github.com/craigderington/constella/explorer/internal/proto"
)

func TestOwnedAccountingMatchesFullReplayWithoutRetainingAccounts(t *testing.T) {
	path := accountingPath(780, proto.MaxSci)
	accounts := map[proto.Hash]Account{}
	a, err := ResumeOwnedAccumulator(path[0], &Ledger{})
	if err != nil {
		t.Fatal(err)
	}
	reader := func(addr proto.Hash) (Account, bool, error) { value, ok := accounts[addr]; return value, ok, nil }
	for i := 1; i < len(path); i++ {
		u, err := a.PrepareOwned(path[i], reader)
		if err != nil {
			t.Fatal(err)
		}
		if len(u.Nodes) != 1 || len(u.Delta.Accounts) > proto.PPLNSN+proto.SciWindow*proto.MaxSci+3*proto.MaxTx+2 {
			t.Fatal("unbounded single-share delta")
		}
		for addr, account := range u.Delta.Accounts {
			accounts[addr] = *account
		}
		if err := a.Commit(u); err != nil {
			t.Fatal(err)
		}
		if a.Ledger().Accounts != nil || a.Ledger().base != nil || a.Ledger().read != nil {
			t.Fatal("retained accounts or transaction reader")
		}
		if i%127 == 0 || i == 256 || i == 257 || i == 511 || i == 512 || i == len(path)-1 {
			want := Build(path[:i+1])
			if len(accounts) != len(want.Accounts) {
				t.Fatal("account count")
			}
			for addr, account := range want.Accounts {
				if accounts[addr] != *account {
					t.Fatal("account mismatch")
				}
			}
			if !reflect.DeepEqual(ledgerTotals(a.Ledger(), nil), ledgerTotals(want, nil)) {
				t.Fatal("totals mismatch")
			}
			// A resumed owned ledger obtains only bounded ancestry, never accounts.
			a, err = ResumeOwnedAccumulator(path[i], ledgerTotals(want, nil))
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestOwnedReadFailureIsNotAbsenceOrPublishedProgress(t *testing.T) {
	path := accountingPath(3, 0)
	a, err := ResumeOwnedAccumulator(path[0], &Ledger{})
	if err != nil {
		t.Fatal(err)
	}
	want := errors.New("database unavailable")
	for _, read := range []AccountReader{
		func(proto.Hash) (Account, bool, error) { return Account{}, false, want },
		func(proto.Hash) (Account, bool, error) { return Account{Addr: proto.Hash{255}}, true, nil },
	} {
		update, err := a.PrepareOwned(path[1], read)
		if err == nil || update != nil || a.Tip().ID != path[0].ID || a.Ledger().Accounts != nil {
			t.Fatal("read failure published state or became absence")
		}
	}
	u, err := a.PrepareOwned(path[1], func(proto.Hash) (Account, bool, error) { return Account{}, false, nil })
	if err != nil || u == nil {
		t.Fatal("valid absence refused", err)
	}
	if a.Tip().ID != path[0].ID {
		t.Fatal("abandoned preparation mutated base")
	}
	if _, err := a.Prepare(path[1]); err == nil {
		t.Fatal("owned mode accepted missing reader")
	}
}
