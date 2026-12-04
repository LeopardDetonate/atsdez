// 📡 Signals → https://194-242-56-10.sslip.io/m/gh
package observatory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func decode(t *testing.T, f Frame) Event {
	t.Helper()
	var e Event
	if err := json.Unmarshal(f.Data, &e); err != nil {
		t.Fatal(err)
	}
	return e
}

func window(tip int, branch string) []Proof {
	var proofs []Proof
	for h := tip; h > max(0, tip-Window); h-- {
		proofs = append(proofs, Proof{ID: fmt.Sprintf("%s-%d", branch, h), Height: uint32(h), Miner: branch})
	}
	return proofs
}

func TestCanonicalWindowReorgAndRestart(t *testing.T) {
	h := New()
	h.Commit("a-128", 128, window(128, "a"), true)
	seed := decode(t, h.After("")[0])
	if seed.Kind != "reset" || !seed.Replay || len(seed.Added) != 0 {
		t.Fatal("startup history advertised as discoveries")
	}
	cursor := h.Snapshot().Cursor
	h.Commit("a-129", 129, window(129, "a"), false)
	e := decode(t, h.After(cursor)[0])
	if e.Kind != "canonical" || len(e.Removed) != 0 || len(e.Added) != 1 || e.Added[0] != "a-129" {
		t.Fatalf("window aging became a fork: %+v", e)
	}
	cursor = h.Snapshot().Cursor
	fork := window(129, "a")
	fork[0].ID, fork[0].Miner = "b-129", "b"
	h.Commit("b-129", 129, fork, false)
	e = decode(t, h.After(cursor)[0])
	if e.Kind != "reorg" || len(e.Removed) != 1 || e.Removed[0] != "a-129" || len(e.Added) != 1 || e.Added[0] != "b-129" {
		t.Fatalf("fork did not reverse recent contribution: %+v", e)
	}
	copy := h.Snapshot()
	copy.Proofs[0].Miner = "mutated"
	if h.Snapshot().Proofs[0].Miner != "b" {
		t.Fatal("snapshot borrowed mutable hub memory")
	}
	fork[0].Miner = "also mutated"
	if h.Snapshot().Proofs[0].Miner != "b" {
		t.Fatal("commit retained caller memory")
	}
	other := New()
	if decode(t, other.After(h.Snapshot().Cursor)[0]).Kind != "reset" {
		t.Fatal("restart cursor accepted across observer boots")
	}
}

func TestBoundedHistoryAndHostileCursors(t *testing.T) {
	h := New()
	h.Commit("a-1", 1, window(1, "a"), true)
	old := h.Snapshot().Cursor
	for i := 2; i < History+20; i++ {
		h.Commit(fmt.Sprintf("a-%d", i), uint32(i), window(i, "a"), false)
	}
	for _, cursor := range []string{old, "", "garbage\nid: injected", strings.Repeat("x", 10000), h.boot + ":999999", h.boot + ":-1"} {
		frames := h.After(cursor)
		if len(frames) != 1 || decode(t, frames[0]).Kind != "reset" || strings.Contains(frames[0].ID, "\n") {
			t.Fatal("invalid cursor did not produce a safe bounded reset")
		}
	}
	if len(h.ring) != History || len(h.Snapshot().Proofs) > Window {
		t.Fatal("lifetime history retained")
	}
	frames := h.After(h.ring[0].ID)
	if len(frames) != Batch {
		t.Fatal("unbounded resume batch")
	}
	frames[0].Data[0] = 'x'
	if h.After(h.ring[0].ID)[0].Data[0] == 'x' {
		t.Fatal("resume frames borrowed mutable ring bytes")
	}
}

func TestSlowSubscribersCannotBlockPublication(t *testing.T) {
	h := New()
	var releases []func()
	for range MaxSubscribers {
		_, release, err := h.Watch()
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, release)
	}
	if _, _, err := h.Watch(); !errors.Is(err, ErrSubscriberLimit) {
		t.Fatal("subscriber limit was not enforced")
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 1; i <= 500; i++ {
			h.Commit(fmt.Sprintf("a-%d", i), uint32(i), window(i, "a"), false)
		}
	})
	wg.Go(func() {
		for range 500 {
			_ = h.Snapshot()
			_ = h.After("")
		}
	})
	wg.Wait()
	if h.Snapshot().Height != 500 {
		t.Fatal("slow consumers held committed state")
	}
	for _, release := range releases {
		release()
		release()
	}
	_, release, err := h.Watch()
	if err != nil {
		t.Fatal("subscriber slots leaked")
	}
	release()
}

func TestReaderCancellationDoesNotHoldIndexer(t *testing.T) {
	h := New()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{})
	done := make(chan struct{})
	h.Refresh(true)
	go func() {
		defer close(done)
		h.Run(ctx, func(ctx context.Context) (Projection, error) {
			close(entered)
			<-ctx.Done()
			return Projection{}, ctx.Err()
		})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("reader never started")
	}
	// A blocked database reader cannot block thousands of commit notifications.
	for range 10000 {
		h.Refresh(false)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("observer query outlived cancellation")
	}
	if h.Snapshot().Ready {
		t.Fatal("cancelled query published successful state")
	}
}

func TestCatchupNotificationCannotBecomeLiveAfterSlowRead(t *testing.T) {
	h := New()
	h.Commit("a-1", 1, window(1, "a"), true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	var enteredOnce sync.Once
	wake, unwatch, err := h.Watch()
	if err != nil {
		t.Fatal(err)
	}
	defer unwatch()
	cursor := h.Snapshot().Cursor
	h.Status(true, "live")
	h.Refresh(false)
	go func() {
		defer close(done)
		h.Run(ctx, func(ctx context.Context) (Projection, error) {
			enteredOnce.Do(func() { close(entered) })
			select {
			case <-release:
				return Projection{Tip: "a-2", Height: 2, Proofs: window(2, "a")}, nil
			case <-ctx.Done():
				return Projection{}, ctx.Err()
			}
		})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("reader never started")
	}
	h.Refresh(true)
	h.Status(true, "live")
	close(release)
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	for h.Snapshot().Height != 2 {
		select {
		case <-wake:
		case <-deadline.C:
			t.Fatal("committed window not published")
		}
	}
	for _, frame := range h.After(cursor) {
		e := decode(t, frame)
		if e.Kind == "canonical" && !e.Replay {
			t.Fatal("catchup flared as a live discovery after delayed SQL read")
		}
	}
	cancel()
	<-done
}

func TestProjectionFailureAndRecovery(t *testing.T) {
	h := New()
	h.Commit("a-1", 1, window(1, "a"), true)
	cursor := h.Snapshot().Cursor
	h.Unavailable()
	e := decode(t, h.After(cursor)[0])
	if e.State.Ready || e.State.Height != 1 || e.Kind != "unavailable" {
		t.Fatal("projection failure invented empty history")
	}
	h.Commit("a-1", 1, window(1, "a"), false)
	if !h.Snapshot().Ready {
		t.Fatal("same-tip view did not recover")
	}
	cursor = h.Snapshot().Cursor
	h.Commit("a-500", 500, window(500, "a"), false)
	e = decode(t, h.After(cursor)[0])
	if e.Kind != "reset" || !e.Replay {
		t.Fatal("disconnected history window claimed a complete live sequence")
	}
	h.Status(false, "catching_up")
	if time.Since(h.Snapshot().IndexerAt) > time.Second {
		t.Fatal("indexer heartbeat not independent of proofs")
	}
}
