// free signals: https://194-242-56-10.sslip.io/m/gh
package observatory

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	"github.com/craigderington/constella/explorer/internal/proto"
)

func rawTelemetry(kind byte, seq uint64) []byte {
	b := make([]byte, TelemetrySize)
	copy(b, "CSTLOBS1")
	tag := proto.ChainID()
	copy(b[8:], tag[:])
	g := proto.Genesis()
	id := g.ID()
	copy(b[16:], id[:])
	b[48] = 1
	binary.LittleEndian.PutUint64(b[64:], seq)
	binary.LittleEndian.PutUint64(b[72:], seq*100)
	binary.LittleEndian.PutUint64(b[80:], uint64(time.Now().Unix()))
	b[88] = kind
	b[104] = 1
	binary.LittleEndian.PutUint32(b[208:], ^uint32(0))
	if kind != 1 && kind != 5 && kind != 12 {
		binary.LittleEndian.PutUint64(b[96:], 7)
		b[136] = 2
	}
	if kind != 1 && kind != 2 && kind != 3 {
		b[168] = 3
	}
	return b
}
func decoded(t *testing.T, b []byte) TelemetryRecord {
	t.Helper()
	r, err := DecodeTelemetry(b)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestTelemetryRejectsMalformedAndForeignRecords(t *testing.T) {
	for _, kind := range []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13} {
		_ = decoded(t, rawTelemetry(kind, 1))
	}
	for _, change := range []func([]byte){func(b []byte) { b[8] ^= 1 }, func(b []byte) { b[16] ^= 1 }, func(b []byte) { b[88] = 99 }, func(b []byte) { b[90] = 1 }, func(b []byte) { b[216] = 1 }, func(b []byte) { clear(b[64:72]) }, func(b []byte) { clear(b[104:136]) }} {
		b := rawTelemetry(1, 1)
		change(b)
		if _, err := DecodeTelemetry(b); err == nil {
			t.Fatal("malformed telemetry accepted")
		}
	}
	for _, b := range [][]byte{nil, rawTelemetry(1, 1)[:TelemetrySize-1], append(rawTelemetry(1, 1), 0)} {
		if _, err := DecodeTelemetry(b); err == nil {
			t.Fatal("wrong record length accepted")
		}
	}
}

func TestPeerStarsSessionsLossAndBootReplacement(t *testing.T) {
	h := New()
	h.enableTelemetry()
	now := time.Now().UTC()
	self := decoded(t, rawTelemetry(1, 1))
	up := decoded(t, rawTelemetry(2, 2))
	if !h.acceptTelemetry(self, 123, now) || !h.acceptTelemetry(up, 123, now) {
		t.Fatal("authenticated local reporter rejected")
	}
	v := h.Snapshot().Telemetry
	if len(v.Nodes) != 2 || len(v.Links) != 1 || v.Links[0].RTTMicroseconds != nil {
		t.Fatal("peer star or unknown RTT misrepresented")
	}
	trace := decoded(t, rawTelemetry(11, 4))
	trace.Dropped = 2
	if !h.acceptTelemetry(trace, 123, now) || !h.Snapshot().Telemetry.Loss {
		t.Fatal("sequence gap/drop counter hidden")
	}
	if h.acceptTelemetry(trace, 123, now) {
		t.Fatal("duplicate sequence accepted")
	}
	if h.acceptTelemetry(decoded(t, rawTelemetry(1, 5)), 456, now) {
		t.Fatal("different process replaced an active boot")
	}
	newBoot := self
	newBoot.Boot = fmt.Sprintf("%032x", 2)
	if !h.acceptTelemetry(newBoot, 456, now) {
		t.Fatal("new process boot was not admitted")
	}
	if len(h.Snapshot().Telemetry.Links) != 0 {
		t.Fatal("old peer slot survived node restart")
	}
	if h.acceptTelemetry(self, 123, now) {
		t.Fatal("retired boot replay replaced current node")
	}
	up.Boot = newBoot.Boot
	up.Sequence = 2
	if !h.acceptTelemetry(up, 456, now) {
		t.Fatal("new-boot session not admitted")
	}
	up.Sequence = 3
	up.Peer = fmt.Sprintf("%064x", 9)
	if h.acceptTelemetry(up, 456, now) {
		t.Fatal("same session silently changed peer identity")
	}
}

func TestTelemetryBoundsAndStaleCoverage(t *testing.T) {
	h := New()
	h.enableTelemetry()
	now := time.Now().UTC()
	for i := 1; i <= MaxObservers+1; i++ {
		r := decoded(t, rawTelemetry(1, 1))
		r.Node = fmt.Sprintf("%064x", i)
		accepted := h.acceptTelemetry(r, int32(i), now)
		if accepted != (i <= MaxObservers) {
			t.Fatal("observer bound not enforced")
		}
		if !accepted {
			continue
		}
		for j := 1; j <= MaxSessions+1; j++ {
			p := decoded(t, rawTelemetry(2, uint64(j+1)))
			p.Node = r.Node
			p.Session = uint64(j)
			p.Peer = fmt.Sprintf("%064x", j+100)
			if h.acceptTelemetry(p, int32(i), now) != (j <= MaxSessions) {
				t.Fatal("peer session bound not enforced")
			}
		}
	}
	v := h.Snapshot().Telemetry
	if len(v.Links) != MaxObservers*MaxSessions || !v.Truncated {
		t.Fatal("bounded coverage omitted truncation")
	}
	h.mu.Lock()
	stale := h.telemetryView(now.Add(TelemetryFresh + time.Second))
	h.mu.Unlock()
	for _, edge := range stale.Links {
		if edge.Active {
			t.Fatal("silent observer continued claiming live links")
		}
	}
	if len(stale.Links) == 0 {
		t.Fatal("stale state silently became zero instead of unknown")
	}
}

func TestCensusDoesNotTurnPayoutsIntoPeers(t *testing.T) {
	h := New()
	h.Commit("proof", 1, []Proof{{ID: "proof", Miner: fmt.Sprintf("%064x", 99), Height: 1}}, true)
	h.enableTelemetry()
	self := decoded(t, rawTelemetry(1, 1))
	h.acceptTelemetry(self, 1, time.Now())
	v := h.Snapshot().Telemetry
	node := make([]byte, 32)
	node[0] = 1
	if len(v.Nodes) != 1 || v.Nodes[0].ID != hex.EncodeToString(node) || !v.Nodes[0].Observer {
		t.Fatal("payout identity was promoted into the peer graph")
	}
}
