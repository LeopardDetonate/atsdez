// 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
package statetree

import "encoding/binary"

const (
	AccountRecord byte = iota
	TotalsRecord
	ContextRecord
)

const MaxContextBytes = 4096

type Totals struct{ Escrow, Txs, SciPaid, Blocks, SciClaims uint64 }
type Checkpoint struct {
	Network                   [8]byte
	Genesis, Tip              Hash
	Height, Accounts, Records uint64
	MapRoot                   Hash
}

func RecordKey(kind byte, logicalKey Hash) (Hash, error) {
	if kind > ContextRecord {
		return Hash{}, ErrInvalid
	}
	return digest("CSTL-STATE1-KEY", append([]byte{kind}, logicalKey[:]...)), nil
}
func AccountValue(address Hash, balance, nonce, shares uint64) Hash {
	b := append([]byte{}, address[:]...)
	for _, n := range []uint64{balance, nonce, shares} {
		b = binary.LittleEndian.AppendUint64(b, n)
	}
	return digest("CSTL-STATE1-ACCOUNT", b)
}
func (t Totals) Value() Hash {
	b := make([]byte, 0, 40)
	for _, n := range []uint64{t.Escrow, t.Txs, t.SciPaid, t.Blocks, t.SciClaims} {
		b = binary.LittleEndian.AppendUint64(b, n)
	}
	return digest("CSTL-STATE1-TOTALS", b)
}
func ContextKey(height uint64) Hash {
	var logical Hash
	binary.BigEndian.PutUint64(logical[24:], height)
	key, _ := RecordKey(ContextRecord, logical)
	return key
}

// ContextValue binds raw continuation records. Callers must also validate the
// share encoding, proof, height, identity, and complete required window.
func ContextValue(height uint64, shareID Hash, raw []byte) (Hash, error) {
	if len(raw) > MaxContextBytes {
		return Hash{}, ErrInvalid
	}
	b := binary.LittleEndian.AppendUint64(nil, height)
	b = append(b, shareID[:]...)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(raw)))
	b = append(b, raw...)
	return digest("CSTL-STATE1-CONTEXT", b), nil
}

// Value binds a map to its claimed checkpoint. It does not establish whether
// its contents are complete or historically validated.
func (c Checkpoint) Value() Hash {
	b := append([]byte{}, c.Network[:]...)
	b = append(b, c.Genesis[:]...)
	b = append(b, c.Tip[:]...)
	for _, n := range []uint64{c.Height, c.Accounts, c.Records} {
		b = binary.LittleEndian.AppendUint64(b, n)
	}
	b = append(b, c.MapRoot[:]...)
	return digest("CSTL-STATE1-CHECKPOINT", b)
}
