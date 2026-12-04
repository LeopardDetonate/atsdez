// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/craigderington/constella/explorer/internal/store"
	"github.com/lib/pq"
)

func TestArchivedCoverageKeepsCurrentBalanceAndNeverReportsMissing(t *testing.T) {
	dsn := os.Getenv("EXPLORER_TEST_DB")
	if dsn == "" {
		t.Skip("disposable SQL fixture not selected")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := fmt.Sprintf("constella_web_cold_%x", time.Now().UnixNano())
	if _, err := admin.ExecContext(t.Context(), `CREATE SCHEMA `+pq.QuoteIdentifier(name)); err != nil {
		t.Fatal(err)
	}
	defer admin.ExecContext(context.Background(), `DROP SCHEMA `+pq.QuoteIdentifier(name)+` CASCADE`)
	var privateDSN string
	if strings.Contains(dsn, "://") {
		privateDSN = dsn + "&search_path=" + name
	} else {
		privateDSN = dsn + " search_path=" + name
	}
	st, err := store.Open(t.Context(), privateDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer st.DB.Close()
	if _, err := st.DB.ExecContext(t.Context(), `CREATE TABLE constella_history_layout(id BOOLEAN); CREATE TABLE constella_history_ranges(low BIGINT,high BIGINT,state TEXT,manifest TEXT,copy_a TEXT,copy_b TEXT); INSERT INTO constella_history_ranges VALUES(0,128,'cold','pinned-manifest','/private/copy-a','/private/copy-b')`); err != nil {
		t.Fatal(err)
	}
	addr := strings.Repeat("01", 32)
	if _, err := st.DB.ExecContext(t.Context(), `INSERT INTO accounts(addr,balance,nonce,shares,blocks,earned) VALUES(decode($1,'hex'),123,7,3,1,99)`, addr); err != nil {
		t.Fatal(err)
	}
	routes := New(st).Routes()
	request := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	w := request("/api/address/" + addr)
	var account map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &account); err != nil || w.Code != 200 {
		t.Fatal(w.Code, w.Body.String(), err)
	}
	if account["balance"] != float64(123) || account["nonce"] != float64(7) || account["txs"] != nil || account["payouts"] != nil || account["historical_coverage"] == nil {
		t.Fatal(account)
	}
	for _, path := range []string{"/api/share/" + addr, "/share/" + addr, "/height/1"} {
		w := request(path)
		if w.Code != 503 {
			t.Fatal("archived data appeared missing", path, w.Code, w.Body.String())
		}
	}
	w = request("/api/coverage")
	if w.Code != 200 || strings.Contains(w.Body.String(), "/private/") || !strings.Contains(w.Body.String(), `"missing_history_is_zero":false`) {
		t.Fatal(w.Code, w.Body.String())
	}
}
