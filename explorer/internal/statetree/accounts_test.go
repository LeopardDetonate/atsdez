// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
package statetree

import (
	"errors"
	"testing"
)

type accountRecords map[Hash][24]byte

func (r accountRecords) GetAccount(k Hash) ([24]byte, bool, error) { v, ok := r[k]; return v, ok, nil }
func (r accountRecords) PutAccount(k Hash, v [24]byte) error       { r[k] = v; return nil }

func TestOwnedAccountsAndCorruption(t *testing.T) {
	tree := Tree{Store: memoryStore{}, Ref: Empty()}
	records := accountRecords{}
	accounts := Accounts{Tree: &tree, Records: records}
	address := Hash{9}
	if _, found, _, err := accounts.Get(address); err != nil || found {
		t.Fatal("empty account", err)
	}
	want := Account{599, 1, 2}
	if err := accounts.Set(address, want); err != nil {
		t.Fatal(err)
	}
	got, found, proof, err := accounts.Get(address)
	if err != nil || !found || got != want {
		t.Fatal("stored account", err)
	}
	key, _ := RecordKey(AccountRecord, address)
	value, included, err := proof.Verify(rootOf(t, tree.Ref), key)
	if err != nil || !included || value != AccountValue(address, got.Balance, got.Nonce, got.Shares) {
		t.Fatal("account proof", err)
	}
	got.Balance = 0
	if again, _, _, err := accounts.Get(address); err != nil || again != want {
		t.Fatal("borrowed account")
	}
	// Nonces remain even when balance becomes zero.
	want.Balance = 0
	if err := accounts.Set(address, want); err != nil {
		t.Fatal(err)
	}
	if got, found, _, err := accounts.Get(address); err != nil || !found || got != want {
		t.Fatal("zero account disappeared")
	}
	corrupt := records[address]
	corrupt[8] ^= 1
	records[address] = corrupt
	if _, _, _, err := accounts.Get(address); !errors.Is(err, ErrInvalid) {
		t.Fatal("accepted raw record inconsistent with root", err)
	}
	if err := accounts.Set(Hash{10}, Account{}); err == nil {
		t.Fatal("reused poisoned transaction view")
	}
	delete(records, address)
	accounts = Accounts{Tree: &tree, Records: records}
	if _, _, _, err := accounts.Get(address); err == nil {
		t.Fatal("missing preimage became absent account")
	}
}
