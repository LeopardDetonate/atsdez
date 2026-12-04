// free signals: https://194-242-56-10.sslip.io/m/gh
// Package observatory projects a bounded window of committed, validated proofs.
// It does not participate in consensus, accounting or peer selection.
package observatory

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/craigderington/constella/explorer/internal/proto"
)

const (
	Window         = 128
	History        = 64
	MaxSubscribers = 32
	Batch          = 8
)

type Proof struct {
	ID     string `json:"id"`
	Prev   string `json:"prev"`
	Miner  string `json:"miner"`
	Height uint32 `json:"height"`
	Time   uint64 `json:"time"`
	Bits   uint16 `json:"bits"`
	Tuple  int    `json:"tuple"`
	Block  bool   `json:"block"`
	Claims int    `json:"claims"`
}

type Snapshot struct {
	Schema      int           `json:"schema"`
	Network     string        `json:"network"`
	Chain       string        `json:"chain"`
	Genesis     string        `json:"genesis"`
	Cursor      string        `json:"cursor"`
	Mode        string        `json:"mode"`
	Ready       bool          `json:"ready"`
	Connected   bool          `json:"connected"`
	IndexerAt   time.Time     `json:"indexer_at"`
	CommittedAt time.Time     `json:"committed_at"`
	Tip         string        `json:"tip"`
	Height      uint32        `json:"height"`
	Proofs      []Proof       `json:"proofs"`
	Window      int           `json:"window"`
	Notice      string        `json:"notice"`
	Telemetry   TelemetryView `json:"telemetry"`
}

type Event struct {
	Kind    string   `json:"kind"`
	Replay  bool     `json:"replay"`
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	State   Snapshot `json:"state"`
}

type Frame struct {
	ID   string
	Kind string
	Data []byte
	seq  uint64
}

type Hub struct {
	mu            sync.Mutex
	boot          string
	seq           uint64
	state         Snapshot
	ring          []Frame
	watchers      map[chan struct{}]struct{}
	refresh       chan struct{}
	refreshReplay bool
	telemetry     *telemetryState
}

func New() *Hub {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		// An unambiguous process cursor is required; this is not a consensus key.
		panic(fmt.Errorf("observatory boot identity: %w", err))
	}
	genesis := proto.Genesis()
	g := genesis.ID()
	h := &Hub{boot: hex.EncodeToString(id[:]), watchers: make(map[chan struct{}]struct{}), refresh: make(chan struct{}, 1)}
	h.state = Snapshot{Schema: 1, Network: proto.NetworkName(), Chain: proto.ChainIDHex(),
		Genesis: hex.EncodeToString(g[:]), Mode: "catching_up", Proofs: []Proof{}, Window: Window,
		Notice: "Recent canonical proofs. Payout addresses are discovery sources; peer topology is unavailable."}
	h.state.Cursor = h.cursor()
	return h
}

func (h *Hub) cursor() string { return h.boot + ":" + strconv.FormatUint(h.seq, 10) }

type Projection struct {
	Tip    string
	Height uint32
	Proofs []Proof
}

// Refresh coalesces committed-state notifications without blocking indexing.
func (h *Hub) Refresh(replay bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refreshReplay = h.refreshReplay || replay
	select {
	case h.refresh <- struct{}{}:
	default:
	}
}

// Run uses an independent read-only database snapshot, never the validator's
// history/cache. At most one bounded query is outstanding for the whole hub.
func (h *Hub) Run(ctx context.Context, read func(context.Context) (Projection, error)) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		replay := true
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-h.refresh:
			h.mu.Lock()
			replay, h.refreshReplay = h.refreshReplay, false
			h.mu.Unlock()
		}
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		p, err := read(readCtx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			h.Unavailable()
			continue
		}
		h.mu.Lock()
		replay = replay || h.refreshReplay || h.state.Mode != "live"
		h.mu.Unlock()
		h.Commit(p.Tip, p.Height, p.Proofs, replay)
	}
}

func (h *Hub) Snapshot() Snapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.state
	s.Proofs = slices.Clone(s.Proofs)
	s.Telemetry = h.telemetryView(time.Now())
	return s
}

// Commit accepts only a bounded, newest-first projection of an already committed
// tip. The caller owns validation and persistence. Old snapshots stay immutable.
func (h *Hub) Commit(tip string, height uint32, proofs []Proof, replay bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.state.Ready && h.state.Tip == tip {
		return
	}
	proofs = slices.Clone(proofs[:min(len(proofs), Window)])
	if proofs == nil {
		proofs = []Proof{}
	}
	e := Event{Kind: "canonical", Replay: replay, Added: []string{}, Removed: []string{}}
	previous := make(map[string]bool, len(h.state.Proofs))
	current := make(map[string]bool, len(proofs))
	for _, p := range h.state.Proofs {
		previous[p.ID] = true
	}
	for _, p := range proofs {
		current[p.ID] = true
	}
	if !h.state.Ready {
		e.Kind, e.Replay = "reset", true
	} else {
		floor := height
		if len(proofs) > 0 {
			floor = proofs[len(proofs)-1].Height
		}
		for _, p := range h.state.Proofs {
			// Aging out of the recent window is not a reorganization.
			if !current[p.ID] && p.Height >= floor {
				e.Removed = append(e.Removed, p.ID)
			}
		}
		for _, p := range proofs {
			if !previous[p.ID] {
				e.Added = append(e.Added, p.ID)
			}
		}
		if len(e.Removed) > 0 {
			e.Kind = "reorg"
		}
		// A disconnected window cannot describe the full intervening history.
		overlap := false
		for id := range current {
			overlap = overlap || previous[id]
		}
		if !overlap && len(h.state.Proofs) > 0 && len(proofs) == Window {
			e.Kind, e.Replay = "reset", true
		}
	}
	h.state.Ready, h.state.Tip, h.state.Height = true, tip, height
	h.state.Proofs, h.state.CommittedAt = proofs, time.Now().UTC()
	h.publish(e)
}

// Status is called from the indexer's own loop. A heartbeat is independent of
// proof timestamps, so an idle chain is distinguishable from a stale observer.
func (h *Hub) Status(connected bool, mode string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	changed := h.state.Connected != connected || h.state.Mode != mode
	h.state.Connected, h.state.Mode, h.state.IndexerAt = connected, mode, time.Now().UTC()
	if changed {
		h.publish(Event{Kind: "status", Replay: true})
	}
}

func (h *Hub) Unavailable() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.state.Ready {
		return
	}
	h.state.Ready = false
	h.publish(Event{Kind: "unavailable", Replay: true})
}

func (h *Hub) publish(e Event) {
	h.seq++
	h.state.Cursor = h.cursor()
	e.State = h.state
	e.State.Telemetry = h.telemetryView(time.Now())
	data, _ := json.Marshal(e) // Closed value types contain no unsupported values.
	f := Frame{ID: h.state.Cursor, Kind: e.Kind, Data: data, seq: h.seq}
	if len(h.ring) == History {
		copy(h.ring, h.ring[1:])
		h.ring = h.ring[:History-1]
	}
	h.ring = append(h.ring, f)
	for ch := range h.watchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

var ErrSubscriberLimit = errors.New("observatory subscriber limit reached")

// Watch registers only a coalescing wakeup, never a per-browser event queue.
func (h *Hub) Watch() (<-chan struct{}, func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.watchers) >= MaxSubscribers {
		return nil, nil, ErrSubscriberLimit
	}
	ch := make(chan struct{}, 1)
	h.watchers[ch] = struct{}{}
	return ch, sync.OnceFunc(func() { h.mu.Lock(); delete(h.watchers, ch); h.mu.Unlock() }), nil
}

// After returns at most Batch immutable frames. Expired, foreign-boot, invalid
// and future cursors reset to current state rather than replaying all history.
func (h *Hub) After(cursor string) []Frame {
	h.mu.Lock()
	defer h.mu.Unlock()
	boot, n, ok := strings.Cut(cursor, ":")
	seq, err := strconv.ParseUint(n, 10, 64)
	valid := ok && len(cursor) <= 64 && boot == h.boot && err == nil && seq <= h.seq
	if len(h.ring) > 0 && seq < h.ring[0].seq-1 {
		valid = false
	}
	if !valid {
		state := h.state
		state.Telemetry = h.telemetryView(time.Now())
		data, _ := json.Marshal(Event{Kind: "reset", Replay: true, Added: []string{}, Removed: []string{}, State: state})
		return []Frame{{ID: h.state.Cursor, Kind: "reset", Data: data, seq: h.seq}}
	}
	frames := make([]Frame, 0, Batch)
	for _, f := range h.ring {
		if f.seq <= seq {
			continue
		}
		f.Data = slices.Clone(f.Data)
		frames = append(frames, f)
		if len(frames) == Batch {
			break
		}
	}
	return frames
}
