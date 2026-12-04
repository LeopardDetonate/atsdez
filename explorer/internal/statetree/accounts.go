// 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
package statetree

import "encoding/binary"

type Account struct{ Balance, Nonce, Shares uint64 }

// AccountRecords and Tree.Store MUST belong to the same external transaction.
// Each Get returns owned bytes. An implementation may use SQL rows or disk
// keys, with bounded caching; no all-account map is required by this API.
type AccountRecords interface {
	GetAccount(Hash) ([24]byte, bool, error)
	PutAccount(Hash, [24]byte) error
}

// Accounts is a single-transaction view, discarded after commit or abort.
// Do not delete zero-balance records: their nonces still prevent replay.
type Accounts struct {
	Tree    *Tree
	Records AccountRecords
	failed  bool
}

func (a *Accounts) Get(address Hash) (Account, bool, Proof, error) {
	if a.failed || a.Tree == nil || a.Records == nil {
		return Account{}, false, Proof{}, ErrInvalid
	}
	fail := func(err error) (Account, bool, Proof, error) {
		a.failed = true
		return Account{}, false, Proof{}, err
	}
	record, exists, err := a.Records.GetAccount(address)
	if err != nil {
		return fail(err)
	}
	key, _ := RecordKey(AccountRecord, address)
	value, found, proof, err := a.Tree.Get(key)
	if err != nil {
		return fail(err)
	}
	if found != exists {
		return fail(ErrInvalid)
	}
	if !found {
		return Account{}, false, proof, nil
	}
	next := Account{binary.LittleEndian.Uint64(record[:8]), binary.LittleEndian.Uint64(record[8:16]), binary.LittleEndian.Uint64(record[16:24])}
	if AccountValue(address, next.Balance, next.Nonce, next.Shares) != value {
		return fail(ErrInvalid)
	}
	return next, true, proof, nil
}

// Set persists a value already validated by the ledger. This storage layer does
// not check signatures, balances, issuance or nonce transition rules.
func (a *Accounts) Set(address Hash, account Account) error {
	if _, _, _, err := a.Get(address); err != nil {
		return err
	}
	var record [24]byte
	binary.LittleEndian.PutUint64(record[:8], account.Balance)
	binary.LittleEndian.PutUint64(record[8:16], account.Nonce)
	binary.LittleEndian.PutUint64(record[16:24], account.Shares)
	if err := a.Records.PutAccount(address, record); err != nil {
		a.failed = true
		return err
	}
	key, _ := RecordKey(AccountRecord, address)
	value := AccountValue(address, account.Balance, account.Nonce, account.Shares)
	if err := a.Tree.Set(key, value); err != nil {
		a.failed = true
		return err
	}
	return nil
}
