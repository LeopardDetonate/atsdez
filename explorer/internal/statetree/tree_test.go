// free signals: https://194-242-56-10.sslip.io/m/gh
package statetree

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
)

type memoryStore map[Location][]byte

func (m memoryStore) Get(k Location) ([]byte, error) {
	b, ok := m[k]
	if !ok {
		return nil, errors.New("missing node")
	}
	return bytes.Clone(b), nil
}
func (m memoryStore) Put(k Location, b []byte) error { m[k] = bytes.Clone(b); return nil }
func (m memoryStore) Delete(k Location) error {
	if _, ok := m[k]; !ok {
		return errors.New("missing delete")
	}
	delete(m, k)
	return nil
}
func mustHash(t *testing.T, s string) Hash {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		t.Fatal("bad vector hash", s)
	}
	return Hash(b)
}
func rootOf(t *testing.T, r Ref) Hash {
	t.Helper()
	h, err := r.Root()
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestPythonVectors(t *testing.T) {
	data, err := os.ReadFile("../../../tests/fixtures/state-tree-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Name       string   `json:"name"`
			Operations []string `json:"operations"`
			Root       string   `json:"root"`
			Proofs     []struct {
				Key, Encoded string
				Found        int
			} `json:"proofs"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	tree := Tree{Store: memoryStore{}, Ref: Empty()}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			for _, op := range c.Operations {
				fields := strings.Fields(op)
				key := mustHash(t, fields[1])
				if fields[0] == "set" {
					err = tree.Set(key, mustHash(t, fields[2]))
				} else {
					err = tree.Delete(key)
				}
				if err != nil {
					t.Fatal(op, err)
				}
			}
			root := rootOf(t, tree.Ref)
			if root != mustHash(t, c.Root) {
				t.Fatalf("root %x want %s", root, c.Root)
			}
			for _, p := range c.Proofs {
				key := mustHash(t, p.Key)
				value, found, proof, err := tree.Get(key)
				if err != nil {
					t.Fatal(err)
				}
				encoded, err := proof.Encode()
				if err != nil {
					t.Fatal(err)
				}
				if hex.EncodeToString(encoded) != p.Encoded || found != (p.Found == 1) {
					t.Fatal("proof vector mismatch")
				}
				decoded, err := DecodeProof(encoded)
				if err != nil {
					t.Fatal(err)
				}
				got, included, err := decoded.Verify(root, key)
				if err != nil || got != value || included != found {
					t.Fatal("verify", err)
				}
			}
		})
	}
}

// Full sorted rebuild is independent of incremental insertion/deletion paths.
func rebuild(t *testing.T, records map[Hash]Hash) Ref {
	t.Helper()
	keys := slices.SortedFunc(maps.Keys(records), func(a, b Hash) int { return bytes.Compare(a[:], b[:]) })
	var build func([]Hash) Ref
	build = func(keys []Hash) Ref {
		if len(keys) == 0 {
			return Empty()
		}
		if len(keys) == 1 {
			r := Ref{Depth: 256, Prefix: keys[0]}
			v := records[keys[0]]
			h, err := nodeHash(r, v[:])
			if err != nil {
				t.Fatal(err)
			}
			r.Hash = h
			return r
		}
		d := shared(keys[0], keys[len(keys)-1], 256)
		i := slices.IndexFunc(keys, func(k Hash) bool { return bit(k, d) == 1 })
		left, right := build(keys[:i]), build(keys[i:])
		a, _ := left.Encode()
		b, _ := right.Encode()
		r := Ref{Depth: d, Prefix: prefix(keys[0], d)}
		h, err := nodeHash(r, append(a, b...))
		if err != nil {
			t.Fatal(err)
		}
		r.Hash = h
		return r
	}
	return build(keys)
}
func TestRandomChangesAndStorageBound(t *testing.T) {
	rng := rand.New(rand.NewPCG(2026, 1203))
	store := memoryStore{}
	tree := Tree{Store: store, Ref: Empty()}
	records := map[Hash]Hash{}
	keys := make([]Hash, 257)
	for i := range 256 {
		keys[i][i/8] = byte(1 << (7 - i%8))
	}
	for n := range 1400 {
		key := keys[rng.IntN(len(keys))]
		if rng.IntN(4) == 0 {
			if err := tree.Delete(key); err != nil {
				t.Fatal(err)
			}
			delete(records, key)
		} else {
			var value Hash
			for i := range value {
				value[i] = byte(rng.Uint32())
			}
			if err := tree.Set(key, value); err != nil {
				t.Fatal(err)
			}
			records[key] = value
		}
		if got, want := len(store), max(0, 2*len(records)-1); got != want {
			t.Fatal("retained nodes", got, want)
		}
		if rootOf(t, tree.Ref) != rootOf(t, rebuild(t, records)) {
			t.Fatal("rebuild mismatch at", n)
		}
		_, found, p, err := tree.Get(key)
		if err != nil {
			t.Fatal(err)
		}
		value, included, err := p.Verify(rootOf(t, tree.Ref), key)
		if err != nil || included != found || value != records[key] {
			t.Fatal("proof mismatch", err)
		}
	}
}
func TestMaximumPathAndMalformedProofs(t *testing.T) {
	store := memoryStore{}
	tree := Tree{Store: store, Ref: Empty()}
	for i := range 256 {
		var key Hash
		key[i/8] = 1 << (7 - i%8)
		if err := tree.Set(key, Hash{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tree.Set(Hash{}, Hash{}); err != nil {
		t.Fatal(err)
	}
	_, _, p, err := tree.Get(Hash{})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 256 {
		t.Fatal("expected full 256-step path")
	}
	encoded, err := p.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) != 17512 {
		t.Fatal("max proof size", len(encoded))
	}
	root := rootOf(t, tree.Ref)
	for _, offset := range []int{4, 20, 69, 70, 101, 102, 103, 104, 120, len(encoded) - 1} {
		bad := bytes.Clone(encoded)
		bad[offset] ^= 1
		decoded, err := DecodeProof(bad)
		if err == nil {
			_, _, err = decoded.Verify(root, Hash{})
		}
		if err == nil {
			t.Fatal("accepted damaged proof at", offset)
		}
	}
	for _, b := range [][]byte{nil, encoded[:103], encoded[:len(encoded)-1], append(bytes.Clone(encoded), 0)} {
		if _, err := DecodeProof(b); err == nil {
			t.Fatal("accepted wrong length")
		}
	}
	// Missing/corrupted persisted nodes must not become negative account answers.
	delete(store, tree.Ref.location())
	if _, _, _, err := tree.Get(Hash{}); err == nil {
		t.Fatal("missing root became absence")
	}
}

func FuzzProof(f *testing.F) {
	tree := Tree{Store: memoryStore{}, Ref: Empty()}
	_, _, p, _ := tree.Get(Hash{})
	b, _ := p.Encode()
	f.Add(b)
	for _, key := range []Hash{{1}, {128}} {
		if err := tree.Set(key, Hash{3}); err != nil {
			f.Fatal(err)
		}
		_, _, p, _ := tree.Get(key)
		b, _ := p.Encode()
		f.Add(b)
	}
	_, _, p, _ = tree.Get(Hash{64})
	b, _ = p.Encode()
	f.Add(b)
	f.Fuzz(func(t *testing.T, b []byte) {
		p, err := DecodeProof(b)
		if err != nil {
			return
		}
		encoded, err := p.Encode()
		if err != nil || !bytes.Equal(encoded, b) {
			t.Fatal("noncanonical proof accepted")
		}
		_, _, _ = p.Verify(Hash{}, Hash{})
	})
}
