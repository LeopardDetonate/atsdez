package observatory

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"os"
	"strings"
	"testing"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
)

func fixture(t *testing.T) []byte {
	t.Helper()
	name := strings.TrimSuffix(strings.TrimPrefix(proto.NetworkHeader, "network_"), ".h")
	names := map[string]string{"legacy": "v3", "testnet_v4": "testnet-v4", "mainnet_v4": "mainnet-v4", "testnet_v5": "testnet-v5", "mainnet_v5": "mainnet-v5", "testnet_recovery_1": "testnet-recovery-1"}
	data, err := os.ReadFile("../../../tests/fixtures/sync-fork." + names[name])
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRealProofReplayProjectionAndForkReversal(t *testing.T) {
	messages, err := ReadReplay(bytes.NewReader(fixture(t)))
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 29 {
		t.Fatal("wrong real-proof corpus")
	}
	// Start with the fixture's side branch, then let the stronger branch win.
	byID := map[proto.Hash]*proto.Msg{}
	for _, m := range messages {
		byID[m.Share.ID()] = m
	}
	var side []*proto.Msg
	seen := map[proto.Hash]bool{}
	for m := messages[len(messages)-1]; m != nil; m = byID[m.Share.Prev] {
		side = append(side, m)
		seen[m.Share.ID()] = true
	}
	var ordered []*proto.Msg
	for i := len(side) - 1; i >= 0; i-- {
		ordered = append(ordered, side[i])
	}
	for _, m := range messages {
		if !seen[m.Share.ID()] {
			ordered = append(ordered, m)
		}
	}
	c := consensus.NewChain()
	hub := New()
	hub.Commit(hex.EncodeToString(c.Tip.ID[:]), 0, nil, true)
	reorgs := 0
	for _, m := range ordered {
		cursor := hub.Snapshot().Cursor
		if _, missing, err := c.AddAt(m, 0); err != nil || missing != nil {
			t.Fatalf("proof: %v %v", err, missing)
		}
		proofs, err := Project(c.Tip)
		if err != nil {
			t.Fatal(err)
		}
		hub.Commit(hex.EncodeToString(c.Tip.ID[:]), c.Tip.Height, proofs, true)
		for _, frame := range hub.After(cursor) {
			if decode(t, frame).Kind == "reorg" {
				reorgs++
			}
		}
	}
	if reorgs == 0 || hub.Snapshot().Height != c.Tip.Height {
		t.Fatal("real fixture did not reverse canonical contributions")
	}
	for _, p := range hub.Snapshot().Proofs {
		if len(p.ID) != 64 || len(p.Miner) != 64 || p.Tuple < proto.ShareK {
			t.Fatal("invalid proof projection")
		}
	}
}

func TestReplayRejectsMalformedAndForeignHistory(t *testing.T) {
	valid := fixture(t)
	foreign := bytes.Clone(valid)
	binary.LittleEndian.PutUint32(foreign[2:], 99)
	for _, data := range [][]byte{nil, {1}, valid[:len(valid)-1], foreign} {
		if _, err := ReadReplay(bytes.NewReader(data)); err == nil {
			t.Fatal("incomplete or foreign fixture accepted")
		}
	}
}

func TestProjectionWalkIsBounded(t *testing.T) {
	n := consensus.NewChain().Genesis
	for h := 1; h <= 1000; h++ {
		n = &consensus.Node{ID: proto.Hash{byte(h)}, Height: uint32(h), Parent: n, Msg: &proto.Msg{Share: proto.Share{Height: uint32(h)}}}
	}
	p, err := Project(n)
	if err != nil || len(p) != Window || p[0].Height != 1000 || p[Window-1].Height != 1001-Window {
		t.Fatalf("projection exceeded recent ancestry: %d %v", len(p), err)
	}
}

func TestProjectionIncludesIndependentlyCheckedGap(t *testing.T) {
	var miner proto.Hash
	for i := range miner {
		miner[i] = 1
	}
	claim := proto.Claim{K: 950, G: 776}
	base := consensus.SciRegion(proto.Hash{}, miner)
	if !consensus.SciCheck(base, claim) {
		t.Fatal("known C/Go gap vector failed verification")
	}
	// This tests projection of a checked gap, not full share proof acceptance.
	n := &consensus.Node{Height: 1, Parent: consensus.NewChain().Genesis, Msg: &proto.Msg{Share: proto.Share{Miner: miner}, Claims: []proto.Claim{claim}}}
	proofs, err := Project(n)
	if err != nil || len(proofs) != 1 || proofs[0].Claims != 1 {
		t.Fatalf("checked gap absent from source contribution: %v %v", proofs, err)
	}
}
