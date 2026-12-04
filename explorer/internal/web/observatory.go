package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/craigderington/constella/explorer/internal/observatory"
	"github.com/craigderington/constella/explorer/internal/store"
)

// NewWithObservatory shares one hub with all browsers; subscriptions never
// query the database or access the indexer's consensus graph.
func NewWithObservatory(st *store.Store, ui *UI, h *observatory.Hub) *Server {
	s := NewWithUI(st, ui)
	s.observer = h
	return s
}

func (s *Server) observatoryPage(w http.ResponseWriter, r *http.Request) {
	if s.observer == nil {
		http.Error(w, "Observatory is not enabled", http.StatusServiceUnavailable)
		return
	}
	b := s.ui.snapshot()
	var body bytes.Buffer
	if err := b.pages["observatory"].ExecuteTemplate(&body, "layout",
		page{"Observatory", &store.Stats{Meta: map[string]string{}}, nil, true}); err != nil {
		http.Error(w, "Observatory render failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Explorer-UI", b.id)
	// Dedicated rendering avoids the full-history Stats query and the normal
	// page-refresh loop, which would replace the canvas every ten seconds.
	_, _ = w.Write(body.Bytes())
}

func (s *Server) observatorySnapshot(w http.ResponseWriter, r *http.Request) {
	if s.observer == nil {
		http.Error(w, "Observatory is not enabled", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(s.observer.Snapshot())
}

func (s *Server) observatoryEvents(w http.ResponseWriter, r *http.Request) {
	if s.observer == nil {
		http.Error(w, "Observatory is not enabled", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		return
	}
	wake, release, err := s.observer.Watch()
	if err != nil {
		w.Header().Set("Retry-After", "15")
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer release()
	if _, ok := w.(http.Flusher); !ok {
		http.Error(w, "Streaming unavailable", http.StatusNotImplemented)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	if err := controller.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
	if _, err := fmt.Fprint(w, ": connected\nretry: 1500\n\n"); err != nil {
		return
	}
	if err := controller.Flush(); err != nil {
		return
	}
	write := func(kind, id string, data []byte) error {
		if err := controller.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		if id != "" {
			if _, err := fmt.Fprintf(w, "id: %s\n", id); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, data); err != nil {
			return err
		}
		return controller.Flush()
	}
	cursor := r.Header.Get("Last-Event-ID")
	if cursor == "" {
		cursor = r.URL.Query().Get("after")
	}
	heartbeat := time.NewTicker(10 * time.Second)
	defer heartbeat.Stop()
	// A finite stream lifetime bounds shutdown and proxy resource use. Native
	// EventSource reconnects with Last-Event-ID; the ring supplies missed events.
	lifetime := time.NewTimer(90 * time.Second)
	defer lifetime.Stop()
	for {
		frames := s.observer.After(cursor)
		for _, f := range frames {
			if err := write(f.Kind, f.ID, f.Data); err != nil {
				return
			}
			cursor = f.ID
		}
		if len(frames) == observatory.Batch {
			continue
		}
		select {
		case <-r.Context().Done():
			return
		case <-lifetime.C:
			return
		case <-wake:
		case <-heartbeat.C:
			data, _ := json.Marshal(observatory.Event{Kind: "heartbeat", Replay: true, State: s.observer.Snapshot()})
			if err := write("heartbeat", "", data); err != nil {
				return
			}
		}
	}
}
