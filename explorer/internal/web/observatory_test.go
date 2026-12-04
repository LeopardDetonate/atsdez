// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
package web

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/craigderington/constella/explorer/internal/observatory"
	"github.com/craigderington/constella/explorer/internal/store"
)

func observerServer(t *testing.T) (*observatory.Hub, *httptest.Server) {
	t.Helper()
	ui, err := NewUI("")
	if err != nil {
		t.Fatal(err)
	}
	h := observatory.New()
	h.Commit("tip-a", 1, []observatory.Proof{{ID: "tip-a", Height: 1, Miner: "miner-a", Tuple: 4}}, true)
	s := httptest.NewServer(NewWithObservatory(nil, ui, h).Routes())
	t.Cleanup(s.Close)
	return h, s
}

func TestObservatoryRendersWithoutStatsOrDatabase(t *testing.T) {
	_, srv := observerServer(t)
	for _, path := range []string{"/observatory", "/api/observatory/snapshot"} {
		r, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != 200 || r.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d", path, r.StatusCode)
		}
		if path == "/observatory" {
			for _, want := range []string{"obs-canvas", "observatory.js", "observatory.css", "peer connections", "discovery sources"} {
				if !strings.Contains(string(body), want) {
					t.Fatalf("page missing %s", want)
				}
			}
		}
	}
	ui, _ := NewUI("")
	w := httptest.NewRecorder()
	NewWithObservatory(nil, ui, observatory.New()).Routes().ServeHTTP(w, httptest.NewRequest("HEAD", "/api/observatory/events", nil))
	if w.Code != 200 || w.Body.Len() != 0 {
		t.Fatal("HEAD opened an event subscription")
	}
}

func nextObserverEvent(t *testing.T, scan *bufio.Scanner) observatory.Event {
	t.Helper()
	for scan.Scan() {
		if data, ok := strings.CutPrefix(scan.Text(), "data: "); ok {
			var e observatory.Event
			if err := json.Unmarshal([]byte(data), &e); err != nil {
				t.Fatal(err)
			}
			return e
		}
	}
	t.Fatalf("stream ended before event: %v", scan.Err())
	return observatory.Event{}
}

func TestObservatoryResumeAndExpiredCursor(t *testing.T) {
	h, srv := observerServer(t)
	old := h.Snapshot().Cursor
	h.Commit("tip-b", 1, []observatory.Proof{{ID: "tip-b", Height: 1, Miner: "miner-b", Tuple: 4}}, false)
	for _, cursor := range []string{old, "foreign:42"} {
		req, err := http.NewRequestWithContext(t.Context(), "GET", srv.URL+"/api/observatory/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Last-Event-ID", cursor)
		client := &http.Client{Timeout: 3 * time.Second}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if response.Header.Get("Content-Type") != "text/event-stream" || response.Header.Get("X-Accel-Buffering") != "no" {
			t.Fatal("stream headers missing")
		}
		e := nextObserverEvent(t, bufio.NewScanner(response.Body))
		response.Body.Close()
		if cursor == old && (e.Kind != "reorg" || len(e.Removed) != 1 || e.State.Tip != "tip-b") {
			t.Fatal("resume lost fork reversal")
		}
		if cursor != old && (e.Kind != "reset" || !e.Replay || e.State.Tip != "tip-b") {
			t.Fatal("unknown cursor did not reset")
		}
	}
}

func TestObservatoryOptInNavigation(t *testing.T) {
	s := New(nil)
	for _, enabled := range []bool{false, true} {
		var html strings.Builder
		if err := s.pages["missing"].ExecuteTemplate(&html, "layout", page{
			Title: "Missing", Stats: &store.Stats{}, Data: "missing", Observatory: enabled,
		}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(html.String(), `href="/observatory"`) != enabled {
			t.Fatalf("unexpected Observatory navigation with enabled=%v", enabled)
		}
	}
	for _, path := range []string{"/observatory", "/api/observatory/snapshot", "/api/observatory/events"} {
		w := httptest.NewRecorder()
		s.Routes().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("disabled %s returned %d", path, w.Code)
		}
	}
}
