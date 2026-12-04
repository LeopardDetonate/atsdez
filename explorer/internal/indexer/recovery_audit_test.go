// free signals: https://194-242-56-10.sslip.io/m/gh
package indexer

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/p2p"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/web"
)

// Explicit offline full-history qualification, never part of the default suite.
// The driver owns the isolated DB/schema. Import leaves a proof-ahead suffix;
// separate processes recover it, compare every SQL row, and query the API.
func TestFullHistoryRecoveryAudit(t *testing.T) {
	phase := os.Getenv("CONSTELLA_RECOVERY_PHASE")
	if phase == "" {
		t.Skip("manual durable recovery capacity qualification")
	}
	if phase != "import" && phase != "resume" && phase != "compare" && phase != "queries" {
		t.Fatal("invalid recovery audit phase")
	}
	data, err := os.ReadFile(os.Getenv("CONSTELLA_REPLAY_C_STATE"))
	if err != nil {
		t.Fatal(err)
	}
	var expected replayState
	if err := json.Unmarshal(data, &expected); err != nil || expected.Known <= 0 {
		t.Fatal("missing independent state reference")
	}
	mode := "disk"
	if phase == "import" {
		mode = "oracle" // Create a NEW schema; never overwrite an existing one.
	}
	s := replayPhaseStore(t, mode)
	x, err := NewRecoverable(t.Context(), s, p2p.New("offline.invalid:1"))
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	start := time.Now()
	processed, total := 0, 0
	if err := x.LoadWithProgress(t.Context(), func(p LoadProgress) {
		if p.Phase == "validating_tail" {
			processed, total = p.Processed, p.Total
		}
	}); err != nil {
		t.Fatal(err)
	}
	loadSeconds := time.Since(start).Seconds()
	report := map[string]any{"phase": phase, "load_seconds": loadSeconds, "raw_records_revalidated": processed,
		"raw_records_outstanding": total, "cache_nodes": x.chain.CacheLen()}
	if phase == "import" {
		f, err := os.Open(os.Getenv("CONSTELLA_REPLAY_HISTORY"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		digest := sha256.New()
		input := io.TeeReader(f, digest)
		count := 0
		through := max(0, expected.Known-64)
		for {
			var header [2]byte
			_, err := io.ReadFull(input, header[:])
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			n := int(binary.LittleEndian.Uint16(header[:]))
			if n < proto.ShareSize+4 || n > proto.MaxPay {
				t.Fatal("invalid frozen history framing")
			}
			raw := make([]byte, n)
			if _, err := io.ReadFull(input, raw); err != nil {
				t.Fatal(err)
			}
			if err := x.loadRecord(t.Context(), raw); err != nil || x.chain.OrphanCount() != 0 {
				t.Fatalf("record %d: %v", count+1, err)
			}
			count++
			x.dirty = true
			if count <= through && count%consensus.LedgerBatch == 0 {
				if err := x.finishRecoveryTail(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if count%10000 == 0 {
				t.Logf("RECOVERY_PROGRESS records=%d height=%d elapsed=%s", count, x.chain.Tip.Height, time.Since(start).Round(time.Second))
			}
		}
		if count != expected.Known || x.chain.Len()-1 != count || hex.EncodeToString(digest.Sum(nil)) != os.Getenv("CONSTELLA_REPLAY_SHA256") {
			t.Fatal("input count/hash or validated record inventory differs")
		}
		if x.accounting.Tip().ID == x.chain.Tip.ID {
			t.Fatal("qualification did not leave an outstanding accounting suffix")
		}
		report["records"] = count
		report["ledger_height_before_restart"] = x.accounting.Tip().Height
		report["validated_height"] = x.chain.Tip.Height
		report["seconds"] = time.Since(start).Seconds()
		report["memory"] = replayMemory()
		writeRecoveryAuditReport(t, report)
		// Model abrupt process loss after proof commits and before the suffix's
		// accounting commit; no cleanup or in-memory reconciliation runs.
		os.Exit(73)
	}
	if processed != 0 || total != 0 || x.dirty || x.chain.CacheLen() > 512 || loadSeconds > 60 {
		t.Fatalf("restart violated suffix/cache/time gate: %v", report)
	}
	if got := replayStateOf(x); !reflect.DeepEqual(got, expected) {
		t.Fatalf("recovered state differs from full reference: %+v", got)
	}
	report["state"] = replayStateOf(x)
	if phase == "compare" {
		baseline, err := os.ReadFile(os.Getenv("CONSTELLA_REPLAY_BASELINE"))
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(baseline)
		if hex.EncodeToString(hash[:]) != os.Getenv("CONSTELLA_REPLAY_BASELINE_SHA256") {
			t.Fatal("full-path SQL reference hash changed")
		}
		var reference struct {
			Input  string                 `json:"input_sha256"`
			State  replayState            `json:"state"`
			Tables map[string]replayTable `json:"sql_tables"`
		}
		if err := json.Unmarshal(baseline, &reference); err != nil || reference.Input != os.Getenv("CONSTELLA_REPLAY_SHA256") || !reflect.DeepEqual(reference.State, expected) || len(reference.Tables) != 6 {
			t.Fatal("SQL reference is not bound to the frozen history and full state")
		}
		tables := replayTables(t, s)
		if !reflect.DeepEqual(tables, reference.Tables) {
			t.Fatalf("every-row SQL comparison failed: got=%v want=%v", tables, reference.Tables)
		}
		report["sql_tables"] = tables
	}
	if phase == "queries" {
		server := httptest.NewServer(web.New(s).Routes())
		defer server.Close()
		client := &http.Client{Timeout: 5 * time.Second}
		var latencies []float64
		for i := range 100 {
			path := "/api/stats"
			if i%3 == 1 {
				path = "/api/blocks"
			} else if i%3 == 2 {
				path = "/api/address/" + expected.Accounts[i%len(expected.Accounts)].Addr
			}
			began := time.Now()
			response, err := client.Get(server.URL + path)
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.Copy(io.Discard, response.Body)
			err = errors.Join(err, response.Body.Close())
			if err != nil || response.StatusCode != http.StatusOK {
				t.Fatalf("API query failed: %s %d %v", path, response.StatusCode, err)
			}
			latencies = append(latencies, time.Since(began).Seconds())
		}
		slices.Sort(latencies)
		report["query_count"], report["query_p95_seconds"], report["query_max_seconds"] = len(latencies), latencies[94], latencies[99]
		if latencies[94] > 2 {
			t.Fatalf("HTTP p95 exceeded 2s: %v", latencies[94])
		}
	}
	var bytes, connections int64
	if err := s.DB.QueryRowContext(t.Context(), `SELECT pg_database_size(current_database()),(SELECT count(*) FROM pg_stat_activity WHERE datname=current_database())`).Scan(&bytes, &connections); err != nil {
		t.Fatal(err)
	}
	if connections >= 40 {
		t.Fatal("database connection budget exhausted")
	}
	report["database_bytes"], report["database_connections"] = bytes, connections
	report["memory"] = replayMemory()
	report["goroutines"] = runtime.NumGoroutine()
	report["raw_cursor"] = x.rawCursor()
	writeRecoveryAuditReport(t, report)
}

func writeRecoveryAuditReport(t *testing.T, report map[string]any) {
	t.Helper()
	file := os.Getenv("CONSTELLA_RECOVERY_REPORT")
	if file == "" {
		t.Fatal("recovery qualification requires an explicit new report path")
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Log("RECOVERY_REPORT " + strconv.Quote(string(data)))
}
