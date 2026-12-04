// 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/lib/pq"
)

var ErrColdHistory = errors.New("historical records are archived and unavailable here; missing coverage does not mean no activity")
var partitionTables = []string{"shares", "txs", "claims", "payouts", "sci_payouts", "constella_verified"}

const partitionDDL = `
 CREATE TABLE constella_history_layout(id BOOLEAN PRIMARY KEY CHECK(id),version INT NOT NULL CHECK(version=1),span BIGINT NOT NULL CHECK(span>=16));
 CREATE TABLE constella_share_routes(id BYTEA PRIMARY KEY CHECK(octet_length(id)=32),height BIGINT NOT NULL CHECK(height BETWEEN 1 AND 4294967295),
 raw_hash BYTEA NOT NULL CHECK(octet_length(raw_hash)=32),UNIQUE(height,id));
 CREATE TABLE constella_history_ranges(low BIGINT PRIMARY KEY,high BIGINT NOT NULL CHECK(high>low),state TEXT NOT NULL CHECK(state IN ('hot','cold')),
 manifest TEXT NOT NULL DEFAULT '',copy_a TEXT NOT NULL DEFAULT '',copy_b TEXT NOT NULL DEFAULT '');
 CREATE TABLE constella_history_retention(id BOOLEAN PRIMARY KEY CHECK(id),undo_floor BIGINT NOT NULL CHECK(undo_floor>=0));
 INSERT INTO constella_history_retention VALUES(true,0);`

type HistoryCoverage struct {
	Low, High       uint64
	State, Manifest string
	CopyA           string `json:"-"`
	CopyB           string `json:"-"`
}

func partitioned(ctx context.Context, q sqlQuery) (bool, error) {
	var yes bool
	err := q.QueryRowContext(ctx, `SELECT to_regclass('constella_history_layout') IS NOT NULL`).Scan(&yes)
	return yes, err
}
func (s *Store) HistoryCoverage(ctx context.Context) ([]HistoryCoverage, error) {
	if err := requireVerified(ctx, s.DB); err != nil {
		return nil, err
	}
	var out []HistoryCoverage
	yes, err := partitioned(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	if !yes {
		return out, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT low,high,state,manifest,copy_a,copy_b FROM constella_history_ranges ORDER BY low`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c HistoryCoverage
		if err := rows.Scan(&c.Low, &c.High, &c.State, &c.Manifest, &c.CopyA, &c.CopyB); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
func partitionName(table string, low uint64) string { return fmt.Sprintf("%s_h_%d", table, low) }
func createHistoryRange(ctx context.Context, tx *sql.Tx, low, high uint64) error {
	if low >= high || high > 1<<32 {
		return errors.New("invalid historical partition bounds")
	}
	for _, table := range partitionTables {
		query := fmt.Sprintf(`CREATE TABLE %s PARTITION OF %s FOR VALUES FROM (%d) TO (%d)`, pq.QuoteIdentifier(partitionName(table, low)), pq.QuoteIdentifier(table), low, high)
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO constella_history_ranges(low,high,state) VALUES($1,$2,'hot')`, low, high)
	return err
}
func ensureHistoryRange(ctx context.Context, tx *sql.Tx, height uint32) error {
	yes, err := partitioned(ctx, tx)
	if err != nil || !yes {
		return err
	}
	var span uint64
	if err := tx.QueryRowContext(ctx, `SELECT span FROM constella_history_layout WHERE id=true`).Scan(&span); err != nil {
		return err
	}
	low := uint64(height) / span * span
	var state string
	err = tx.QueryRowContext(ctx, `SELECT state FROM constella_history_ranges WHERE low=$1`, low).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return createHistoryRange(ctx, tx, low, min(low+span, 1<<32))
	}
	if err != nil {
		return err
	}
	if state == "cold" {
		return hydrateHistoryRange(ctx, tx, low)
	}
	return nil
}

// CopyPartitionedHistory migrates into a NEW development schema. Source tables
// remain intact as the rollback path. Global share-ID routing plus UID/parent
// checks preserve logical uniqueness while PK/FK constraints include height.
func CopyPartitionedHistory(ctx context.Context, admin *sql.DB, source, target string, span uint64) error {
	if !developmentSchema.MatchString(source) || !developmentSchema.MatchString(target) || source == target || span < 16 || span > 1<<24 {
		return errors.New("new development schema and explicit partition span required")
	}
	tx, err := admin.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(0x434f4e53544c)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('search_path',$1,true)`, pq.QuoteIdentifier(source)); err != nil {
		return err
	}
	if err := requireVerified(ctx, tx); err != nil {
		return err
	}
	if yes, err := partitioned(ctx, tx); err != nil {
		return err
	} else if yes {
		return errors.New("source is already partitioned; use its archive lifecycle")
	}
	c, err := authReadCheckpoint(ctx, tx, false)
	if err != nil {
		return err
	}
	if err := fullAuthIntegrity(ctx, tx, c); err != nil {
		return err
	}
	var tip []byte
	if err := tx.QueryRowContext(ctx, `SELECT tip FROM constella_history_state WHERE id=true`).Scan(&tip); err != nil {
		return err
	}
	if string(tip) != string(c.Tip[:]) {
		return errors.New("migration source accounting/proof tips differ")
	}
	if _, err := tx.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(target)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('search_path',$1,true)`, pq.QuoteIdentifier(target)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, schema+snapshotHistoryDDL+authenticatedSchema+`;TRUNCATE constella_auth_counts;`+partitionDDL); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO constella_history_layout VALUES(true,1,$1)`, span); err != nil {
		return err
	}
	// Reuse only reviewed columns/constraints, never arbitrary source DDL.
	for _, table := range partitionTables {
		if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE `+pq.QuoteIdentifier("cstl_template_"+table)+` (LIKE `+pq.QuoteIdentifier(table)+` INCLUDING CONSTRAINTS) ON COMMIT DROP`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE txs,claims,payouts,sci_payouts,constella_verified,shares; CREATE SEQUENCE constella_payload_seq`); err != nil {
		return err
	}
	for _, table := range partitionTables {
		height, identity, extra := "height", "id", ""
		switch table {
		case "shares":
			extra = `,FOREIGN KEY(height,id) REFERENCES constella_share_routes(height,id)`
		case "constella_verified":
			extra = `,FOREIGN KEY(height,id) REFERENCES constella_share_routes(height,id)`
		case "txs", "claims":
			height, identity = "share_height", "uid"
			extra = `,share_height BIGINT NOT NULL,FOREIGN KEY(share_height,share_id) REFERENCES shares(height,id),CHECK(idx BETWEEN 0 AND 15 AND uid=share_id || decode(lpad(to_hex(idx::integer),2,'0'),'hex'))`
		case "payouts", "sci_payouts":
			height, identity = "block_height", "block_id,addr"
			extra = `,block_height BIGINT NOT NULL,FOREIGN KEY(block_height,block_id) REFERENCES shares(height,id)`
		}
		query := `CREATE TABLE ` + pq.QuoteIdentifier(table) + ` (LIKE pg_temp.` + pq.QuoteIdentifier("cstl_template_"+table) + ` INCLUDING CONSTRAINTS` + extra + `,PRIMARY KEY(` + height + `,` + identity + `)) PARTITION BY RANGE(` + height + `)`
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE shares ALTER seq SET DEFAULT nextval('constella_payload_seq');ALTER TABLE shares ALTER on_main SET DEFAULT false;ALTER TABLE shares ALTER nsci SET DEFAULT 0;
 ALTER TABLE txs ALTER status SET DEFAULT 'pending';ALTER TABLE claims ALTER payable SET DEFAULT false;
 CREATE INDEX ON shares(id);CREATE INDEX ON shares(seq);CREATE INDEX ON shares(miner,height DESC);CREATE INDEX ON shares(height DESC) WHERE on_main;
 CREATE INDEX ON txs(uid);CREATE INDEX ON txs(share_id);CREATE INDEX ON txs(from_addr);CREATE INDEX ON txs(to_addr);CREATE INDEX ON txs(id);
 CREATE INDEX ON claims(uid);CREATE INDEX ON claims(share_id);CREATE INDEX ON claims(miner);CREATE INDEX ON payouts(addr);CREATE INDEX ON constella_verified(id)`); err != nil {
		return err
	}
	var maxHeight uint64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(height),0) FROM `+pq.QuoteIdentifier(source)+`.shares`).Scan(&maxHeight); err != nil {
		return err
	}
	if maxHeight/span > 1023 {
		return errors.New("migration exceeds explicit 1024-partition creation budget")
	}
	for low := uint64(0); low <= maxHeight; low += span {
		if err := createHistoryRange(ctx, tx, low, min(low+span, 1<<32)); err != nil {
			return err
		}
	}
	// Raw hashes bind retained ID/height routes to archived payloads. Populate
	// them in bounded client pages; pgcrypto is not required.
	// Copy retained routes in fixed pages, never an all-history client map.
	if err := copyRoutes(ctx, tx, source); err != nil {
		return err
	}
	for _, table := range snapshotTables {
		columns, selectCols := table.columns, table.columns
		switch table.name {
		case "txs", "claims":
			columns += ",share_height"
			selectCols = prefixColumns(table.columns, "r") + ",sh.height"
		case "payouts", "sci_payouts":
			columns += ",block_height"
			selectCols = prefixColumns(table.columns, "r") + ",sh.height"
		}
		from := pq.QuoteIdentifier(source) + `.` + pq.QuoteIdentifier(table.name)
		if table.name == "txs" || table.name == "claims" {
			from += ` r JOIN ` + pq.QuoteIdentifier(source) + `.shares sh ON sh.id=r.share_id`
		}
		if table.name == "payouts" || table.name == "sci_payouts" {
			from += ` r JOIN ` + pq.QuoteIdentifier(source) + `.shares sh ON sh.id=r.block_id`
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+pq.QuoteIdentifier(table.name)+` (`+columns+`) SELECT `+selectCols+` FROM `+from); err != nil {
			return err
		}
		a := `SELECT ` + table.columns + ` FROM ` + pq.QuoteIdentifier(source) + `.` + pq.QuoteIdentifier(table.name)
		b := `SELECT ` + table.columns + ` FROM ` + pq.QuoteIdentifier(table.name)
		var differs bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS((`+a+` EXCEPT ALL `+b+`) UNION ALL (`+b+` EXCEPT ALL `+a+`))`).Scan(&differs); err != nil {
			return err
		}
		if differs {
			return fmt.Errorf("partition migration differs in %s", table.name)
		}
	}
	if _, err := tx.ExecContext(ctx, `SELECT setval('constella_payload_seq',COALESCE((SELECT max(seq) FROM shares),1),EXISTS(SELECT 1 FROM shares))`); err != nil {
		return err
	}
	if err := authInstallGuards(ctx, tx); err != nil {
		return err
	}
	if err := fullAuthIntegrity(ctx, tx, c); err != nil {
		return err
	}
	return tx.Commit()
}
func prefixColumns(columns, prefix string) string {
	return prefix + "." + strings.ReplaceAll(columns, ",", ","+prefix+".")
}
func copyRoutes(ctx context.Context, tx *sql.Tx, source string) error {
	var after []byte
	for {
		rows, err := tx.QueryContext(ctx, `SELECT id,height,raw FROM `+pq.QuoteIdentifier(source)+`.shares WHERE $1::bytea IS NULL OR id>$1 ORDER BY id LIMIT 256`, after)
		if err != nil {
			return err
		}
		type item struct {
			id  []byte
			h   uint32
			raw []byte
		}
		var page []item
		for rows.Next() {
			var r item
			if err := rows.Scan(&r.id, &r.h, &r.raw); err != nil {
				rows.Close()
				return err
			}
			page = append(page, r)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		for _, r := range page {
			msg, err := proto.ParseMsg(r.raw)
			if err != nil || msg.Share.ID() != proto.Hash(r.id) || msg.Share.Height != r.h {
				return errors.New("invalid route source")
			}
			sum := rawHistoryHash(r.raw)
			if _, err := tx.ExecContext(ctx, `INSERT INTO constella_share_routes VALUES($1,$2,$3)`, r.id, r.h, sum[:]); err != nil {
				return err
			}
		}
		after = page[len(page)-1].id
	}
}
