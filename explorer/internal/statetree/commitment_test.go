// free signals: https://194-242-56-10.sslip.io/m/gh
package statetree

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
)

func TestTypedCommitmentVectors(t *testing.T) {
	data, err := os.ReadFile("../../../tests/fixtures/state-commitment-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Cases []struct{ Name, Kind, Input, Hash string }
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, c := range vectors.Cases {
		t.Run(c.Name, func(t *testing.T) {
			b, err := hex.DecodeString(c.Input)
			if err != nil {
				t.Fatal(err)
			}
			var got Hash
			switch c.Kind {
			case "key0", "key1", "key2":
				got, err = RecordKey(c.Kind[3]-'0', Hash(b))
			case "account":
				got = AccountValue(Hash(b[:32]), binary.LittleEndian.Uint64(b[32:40]), binary.LittleEndian.Uint64(b[40:48]), binary.LittleEndian.Uint64(b[48:56]))
			case "totals":
				got = (Totals{binary.LittleEndian.Uint64(b[:8]), binary.LittleEndian.Uint64(b[8:16]), binary.LittleEndian.Uint64(b[16:24]), binary.LittleEndian.Uint64(b[24:32]), binary.LittleEndian.Uint64(b[32:40])}).Value()
			case "context":
				if binary.LittleEndian.Uint32(b[40:44]) != uint32(len(b)-44) {
					t.Fatal("bad context vector")
				}
				got, err = ContextValue(binary.LittleEndian.Uint64(b[:8]), Hash(b[8:40]), b[44:])
			case "checkpoint":
				got = (Checkpoint{Network: [8]byte(b[:8]), Genesis: Hash(b[8:40]), Tip: Hash(b[40:72]),
					Height: binary.LittleEndian.Uint64(b[72:80]), Accounts: binary.LittleEndian.Uint64(b[80:88]),
					Records: binary.LittleEndian.Uint64(b[88:96]), MapRoot: Hash(b[96:128])}).Value()
			default:
				t.Fatal("unknown vector", c.Kind)
			}
			if err != nil || got != mustHash(t, c.Hash) {
				t.Fatal("commitment mismatch", err)
			}
		})
	}
	if _, err := RecordKey(3, Hash{}); err == nil {
		t.Fatal("accepted unknown record kind")
	}
	if _, err := ContextValue(0, Hash{}, make([]byte, MaxContextBytes+1)); err == nil {
		t.Fatal("accepted excessive context")
	}
	for _, h := range []uint64{0, 1, 1 << 32, 1<<64 - 1} {
		var logical Hash
		binary.BigEndian.PutUint64(logical[24:], h)
		want, err := RecordKey(ContextRecord, logical)
		if err != nil || ContextKey(h) != want {
			t.Fatal("context key mismatch")
		}
	}
}
