package observatory

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/craigderington/constella/explorer/internal/proto"
)

const (
	TelemetrySize      = 224
	MaxObservers       = 8
	MaxSessions        = 32
	MaxTraces          = 64
	TelemetryFresh     = 15 * time.Second
	telemetryRetention = time.Minute
)

var telemetryKinds = [...]string{"", "self", "peer_up", "peer_down", "received", "accepted", "checked", "duplicate", "orphan", "rejected", "queued", "written", "status", "local_error"}

type TelemetryRecord struct {
	Boot                                        string
	Sequence, Monotonic, Wall, Session, Dropped uint64
	Kind, Flags                                 uint8
	Height, RTT                                 uint32
	Code                                        uint16
	Node, Peer, Proof                           string
}

// DecodeTelemetry is the exact, bounded local CSTLOBS1 record boundary. Neither
// decoding nor OS credentials turn a local report into a remote consensus proof.
func DecodeTelemetry(raw []byte) (TelemetryRecord, error) {
	var r TelemetryRecord
	tag := proto.ChainID()
	genesis := proto.Genesis()
	id := genesis.ID()
	if len(raw) != TelemetrySize || string(raw[:8]) != "CSTLOBS1" || !bytes.Equal(raw[8:16], tag[:]) || !bytes.Equal(raw[16:48], id[:]) {
		return r, errors.New("invalid or foreign telemetry record")
	}
	for _, i := range []int{90, 91, 214, 215, 216, 217, 218, 219, 220, 221, 222, 223} {
		if raw[i] != 0 {
			return r, errors.New("nonzero telemetry reserved bytes")
		}
	}
	le := binary.LittleEndian
	r = TelemetryRecord{Boot: hex.EncodeToString(raw[48:64]), Sequence: le.Uint64(raw[64:]), Monotonic: le.Uint64(raw[72:]), Wall: le.Uint64(raw[80:]), Kind: raw[88], Flags: raw[89], Height: le.Uint32(raw[92:]), Session: le.Uint64(raw[96:]), Node: hex.EncodeToString(raw[104:136]), Peer: hex.EncodeToString(raw[136:168]), Proof: hex.EncodeToString(raw[168:200]), Dropped: le.Uint64(raw[200:]), RTT: le.Uint32(raw[208:]), Code: le.Uint16(raw[212:])}
	zero32 := string(make([]byte, 32))
	zero16 := string(make([]byte, 16))
	if r.Kind == 0 || int(r.Kind) >= len(telemetryKinds) || r.Flags&^15 != 0 || r.Sequence == 0 || r.Monotonic == 0 || r.Wall > 1<<63-1 || string(raw[48:64]) == zero16 || string(raw[104:136]) == zero32 {
		return r, errors.New("invalid telemetry fields")
	}
	peer := string(raw[136:168]) != zero32
	proof := string(raw[168:200]) != zero32
	if r.Kind == 1 || r.Kind == 5 || r.Kind == 12 {
		if peer || r.Session != 0 || (r.Kind == 1 && proof) || (r.Kind != 1 && !proof) {
			return r, errors.New("invalid local observation")
		}
	} else if !peer || r.Session == 0 || ((r.Kind == 2 || r.Kind == 3) == proof) {
		return r, errors.New("invalid peer observation")
	}
	return r, nil
}

type PeerStar struct {
	ID       string    `json:"id"`
	Observer bool      `json:"observer"`
	Active   bool      `json:"active"`
	SeenAt   time.Time `json:"seen_at"`
	Height   *uint32   `json:"height,omitzero"`
	Tip      string    `json:"tip,omitempty"`
	Mining   *bool     `json:"mining,omitzero"`
}
type PeerLink struct {
	Observer        string    `json:"observer"`
	Peer            string    `json:"peer"`
	Session         string    `json:"session"`
	Inbound         bool      `json:"inbound"`
	Active          bool      `json:"active"`
	SeenAt          time.Time `json:"seen_at"`
	RTTMicroseconds *uint32   `json:"rtt_us,omitzero"`
}
type Propagation struct {
	Observer    string    `json:"observer"`
	Peer        string    `json:"peer,omitempty"`
	Boot        string    `json:"boot"`
	Sequence    string    `json:"sequence"`
	MonotonicNS string    `json:"monotonic_ns"`
	Session     string    `json:"session"`
	Kind        string    `json:"kind"`
	Proof       string    `json:"proof"`
	Height      uint32    `json:"height"`
	At          time.Time `json:"at"`
	Replay      bool      `json:"replay"`
}
type TelemetryView struct {
	Enabled    bool          `json:"enabled"`
	Nodes      []PeerStar    `json:"nodes"`
	Links      []PeerLink    `json:"links"`
	Traces     []Propagation `json:"traces"`
	Loss       bool          `json:"loss"`
	Truncated  bool          `json:"truncated"`
	Rejected   uint64        `json:"rejected,string"`
	ReceiverAt time.Time     `json:"receiver_at"`
}
type reporter struct {
	boot               string
	pid                int32
	seq, mono, dropped uint64
	seen               time.Time
	height             *uint32
	tip                string
	mining             *bool
	retired            []string
	peers              map[uint64]PeerLink
}
type telemetryState struct {
	reporters              map[string]*reporter
	traces                 []Propagation
	dirty, loss, truncated bool
	rejected               uint64
	received               time.Time
}

func (h *Hub) enableTelemetry() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.telemetry == nil {
		h.telemetry = &telemetryState{reporters: make(map[string]*reporter), traces: []Propagation{}}
	}
	h.state.Notice = "Peer identities and links are reported by opted-in local C nodes. Local reports do not prove remote acceptance or full network coverage."
}

func (h *Hub) rejectTelemetry() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.telemetry != nil && h.telemetry.rejected < ^uint64(0) {
		h.telemetry.rejected++
	}
}

func (h *Hub) acceptTelemetry(r TelemetryRecord, pid int32, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.telemetry
	if t == nil {
		return false
	}
	reject := func() bool { t.rejected++; return false }
	if time.Unix(int64(r.Wall), 0).Before(now.Add(-5*time.Minute)) || time.Unix(int64(r.Wall), 0).After(now.Add(5*time.Minute)) {
		return reject()
	}
	p := t.reporters[r.Node]
	if p == nil {
		if r.Kind != 1 {
			return reject()
		}
		if len(t.reporters) >= MaxObservers {
			for id, old := range t.reporters {
				if now.Sub(old.seen) > telemetryRetention {
					delete(t.reporters, id)
				}
			}
			if len(t.reporters) >= MaxObservers {
				t.truncated = true
				return reject()
			}
		}
		p = &reporter{boot: r.Boot, pid: pid, peers: make(map[uint64]PeerLink)}
		t.reporters[r.Node] = p
		t.dirty = true
	} else if p.boot != r.Boot {
		if r.Kind != 1 || slices.Contains(p.retired, r.Boot) {
			return reject()
		}
		retired := append(slices.Clone(p.retired), p.boot)
		if len(retired) > 4 {
			retired = retired[len(retired)-4:]
		}
		p = &reporter{boot: r.Boot, pid: pid, peers: make(map[uint64]PeerLink), retired: retired}
		t.reporters[r.Node] = p
		t.dirty = true
	}
	if p.pid != pid || r.Sequence <= p.seq || r.Monotonic < p.mono || r.Dropped < p.dropped {
		return reject()
	}
	if (p.seq != 0 && r.Sequence != p.seq+1) || r.Dropped > p.dropped {
		t.loss = true
		t.dirty = true
	}
	p.seq, p.mono, p.dropped, p.seen = r.Sequence, r.Monotonic, r.Dropped, now
	t.received = now
	switch r.Kind {
	case 2:
		old, exists := p.peers[r.Session]
		if exists && old.Peer != r.Peer {
			return reject()
		}
		if !exists && len(p.peers) >= MaxSessions {
			for session, edge := range p.peers {
				if now.Sub(edge.SeenAt) > TelemetryFresh {
					delete(p.peers, session)
				}
			}
			if len(p.peers) >= MaxSessions {
				t.truncated = true
				return reject()
			}
		}
		edge := PeerLink{Observer: r.Node, Peer: r.Peer, Session: strconv.FormatUint(r.Session, 10), Inbound: r.Flags&1 != 0, SeenAt: now, Active: true}
		if r.RTT != ^uint32(0) {
			edge.RTTMicroseconds = new(r.RTT)
		}
		p.peers[r.Session] = edge
		t.dirty = t.dirty || !exists
	case 3:
		if edge, ok := p.peers[r.Session]; ok && edge.Peer == r.Peer {
			delete(p.peers, r.Session)
			t.dirty = true
		}
	case 12:
		if p.height == nil || *p.height != r.Height || p.tip != r.Proof {
			t.dirty = true
		}
		p.height, p.tip, p.mining = new(r.Height), r.Proof, new(r.Flags&2 != 0)
	case 1:
	default:
		if r.Kind != 5 {
			edge, ok := p.peers[r.Session]
			if !ok || edge.Peer != r.Peer {
				return reject()
			}
		}
		peer := r.Peer
		if r.Session == 0 {
			peer = ""
		}
		trace := Propagation{Observer: r.Node, Peer: peer, Boot: r.Boot, Sequence: strconv.FormatUint(r.Sequence, 10), MonotonicNS: strconv.FormatUint(r.Monotonic, 10), Session: strconv.FormatUint(r.Session, 10), Kind: telemetryKinds[r.Kind], Proof: r.Proof, Height: r.Height, At: now, Replay: r.Flags&8 != 0}
		if len(t.traces) == MaxTraces {
			copy(t.traces, t.traces[1:])
			t.traces = t.traces[:MaxTraces-1]
		}
		t.traces = append(t.traces, trace)
		t.dirty = true
	}
	return true
}

func (h *Hub) telemetryView(now time.Time) TelemetryView {
	t := h.telemetry
	v := TelemetryView{Nodes: []PeerStar{}, Links: []PeerLink{}, Traces: []Propagation{}}
	if t == nil {
		return v
	}
	v.Enabled, v.Loss, v.Truncated, v.Rejected, v.ReceiverAt = true, t.loss, t.truncated, t.rejected, t.received
	v.Traces = slices.Clone(t.traces)
	nodes := make(map[string]PeerStar)
	for id, p := range t.reporters {
		active := now.Sub(p.seen) <= TelemetryFresh
		n := PeerStar{ID: id, Observer: true, Active: active, SeenAt: p.seen, Tip: p.tip}
		if p.height != nil {
			n.Height = new(*p.height)
		}
		if p.mining != nil {
			n.Mining = new(*p.mining)
		}
		nodes[id] = n
		for _, edge := range p.peers {
			if now.Sub(edge.SeenAt) > telemetryRetention {
				continue
			}
			edge.Active = active && now.Sub(edge.SeenAt) <= TelemetryFresh
			if edge.RTTMicroseconds != nil {
				edge.RTTMicroseconds = new(*edge.RTTMicroseconds)
			}
			v.Links = append(v.Links, edge)
			if previous, exists := nodes[edge.Peer]; !exists || (!previous.Observer && previous.SeenAt.Before(edge.SeenAt)) {
				nodes[edge.Peer] = PeerStar{ID: edge.Peer, Active: edge.Active, SeenAt: edge.SeenAt}
			}
		}
	}
	for _, n := range nodes {
		v.Nodes = append(v.Nodes, n)
	}
	slices.SortFunc(v.Nodes, func(a, b PeerStar) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(v.Links, func(a, b PeerLink) int {
		if c := cmp.Compare(a.Observer, b.Observer); c != 0 {
			return c
		}
		return cmp.Compare(a.Session, b.Session)
	})
	return v
}

func (h *Hub) flushTelemetry() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.telemetry != nil && h.telemetry.dirty {
		h.telemetry.dirty = false
		h.publish(Event{Kind: "telemetry", Replay: false})
	}
}
