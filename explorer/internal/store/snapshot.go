// 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/statetree"
	"github.com/craigderington/constella/explorer/internal/storagepack"
	"github.com/lib/pq"
)

var ErrProvisional = errors.New("snapshot history is not independently verified; serving held")
var developmentSchema = regexp.MustCompile(`^constella_state_dev_[a-z0-9_]{1,40}$`)

type snapshotTable struct{ name, columns, order string }

// The allowlist is explicit: no credentials, operator configuration, peer/node
// identities, publisher-supplied SQL or arbitrary source-schema columns.
var snapshotTables = []snapshotTable{
	{"shares", "seq,id,raw,height,prev,time,miner,bits,k,tlen,ntx,nsci,is_block,p,certified,on_main", "seq,id"},
	{"txs", "uid,id,share_id,idx,from_addr,to_addr,amount,fee,nonce,status", "uid"},
	{"claims", "uid,share_id,idx,miner,epoch,k,g,p,merit,work,certified,payable", "uid"},
	{"payouts", "block_id,addr,amount", "block_id,addr"}, {"sci_payouts", "block_id,addr,amount", "block_id,addr"},
	{"accounts", "addr,balance,nonce,shares,blocks,earned", "addr"},
	{"meta", "key,value", "key"},
	{"constella_verified", "id,raw,height,work,tlen,p,base,checksum", "id"},
	{"constella_canonical", "height,id", "height"},
	{"constella_history_state", "id,version,genesis,chain_id,tip,height,known,raw_cursor,checksum", "id"},
	{"constella_auth_accounts", "addr,checksum", "addr"},
	{"constella_auth_nodes", "location,record", "location"},
	{"constella_auth_context", "height,raw", "height"},
	{"constella_auth_undo", "tip,record,checksum", "tip"},
	{"constella_auth_checkpoint", "id,record,checksum", "id"},
	{"constella_auth_counts", "id,accounts,checksums,nodes,contexts,undos", "id"},
}

const snapshotMetaKeys = `'tip','height','bits','escrow','txs','sci_paid','blocks','sci_claims','network','chain_id','known','state_backend','state_root','state_checkpoint','updated_at'`

const snapshotHistoryDDL = `
 CREATE TABLE constella_verified(id BYTEA PRIMARY KEY CHECK(octet_length(id)=32),raw BYTEA NOT NULL CHECK(octet_length(raw) BETWEEN 128 AND 4096),
 height BIGINT NOT NULL CHECK(height BETWEEN 1 AND 4294967295),work BYTEA NOT NULL CHECK(octet_length(work)=8),tlen SMALLINT NOT NULL,p TEXT NOT NULL,
 base BYTEA NOT NULL CHECK(octet_length(base) IN (0,32)),checksum BYTEA NOT NULL CHECK(octet_length(checksum)=32));
 CREATE TABLE constella_canonical(height BIGINT PRIMARY KEY,id BYTEA NOT NULL CHECK(octet_length(id)=32));
 CREATE TABLE constella_history_state(id BOOLEAN PRIMARY KEY CHECK(id),version INTEGER NOT NULL,genesis BYTEA NOT NULL CHECK(octet_length(genesis)=32),
 chain_id TEXT NOT NULL,tip BYTEA NOT NULL CHECK(octet_length(tip)=32),height BIGINT NOT NULL,known BIGINT NOT NULL,raw_cursor BIGINT NOT NULL,checksum BYTEA NOT NULL CHECK(octet_length(checksum)=32));
 CREATE TABLE constella_account_checksums(addr BYTEA PRIMARY KEY CHECK(octet_length(addr)=32),checksum BYTEA NOT NULL CHECK(octet_length(checksum)=32));
 CREATE TABLE constella_ledger_undo(tip BYTEA PRIMARY KEY CHECK(octet_length(tip)=32),record BYTEA NOT NULL,checksum BYTEA NOT NULL CHECK(octet_length(checksum)=32));
 CREATE TABLE constella_ledger_state(id BOOLEAN PRIMARY KEY CHECK(id),record BYTEA NOT NULL,checksum BYTEA NOT NULL CHECK(octet_length(checksum)=32));`
const lifecycleDDL = `CREATE TABLE constella_storage_lifecycle(
 id BOOLEAN PRIMARY KEY CHECK(id),status TEXT NOT NULL CHECK(status IN ('assumed','verifying','verified','failed')),
 manifest TEXT NOT NULL,checkpoint BYTEA NOT NULL CHECK(octet_length(checkpoint)=32),cursor BIGINT NOT NULL CHECK(cursor>=0),
 replay_schema TEXT NOT NULL DEFAULT '',failure TEXT NOT NULL DEFAULT '',basis TEXT NOT NULL DEFAULT 'unverified-import');`

type SnapshotStatus struct {
	Status, Manifest, ReplaySchema, Failure, Basis string
	Checkpoint                                     proto.Hash
	Cursor                                         int64
}
type sqlQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func requireVerified(ctx context.Context, q sqlQuery) error {
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT to_regclass('constella_storage_lifecycle') IS NOT NULL`).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return nil
	}
	var status string
	if err := q.QueryRowContext(ctx, `SELECT status FROM constella_storage_lifecycle WHERE id=true`).Scan(&status); err != nil {
		return err
	}
	if status != "verified" {
		return fmt.Errorf("%w: %s", ErrProvisional, status)
	}
	return nil
}
func SnapshotLifecycle(ctx context.Context, db *sql.DB, name string) (SnapshotStatus, error) {
	var s SnapshotStatus
	var root []byte
	if !developmentSchema.MatchString(name) {
		return s, errors.New("development schema required")
	}
	err := db.QueryRowContext(ctx, `SELECT status,manifest,checkpoint,cursor,replay_schema,failure,basis FROM `+pq.QuoteIdentifier(name)+`.constella_storage_lifecycle WHERE id=true`).Scan(&s.Status, &s.Manifest, &root, &s.Cursor, &s.ReplaySchema, &s.Failure, &s.Basis)
	if err == nil && len(root) != 32 {
		err = errors.New("invalid snapshot lifecycle checkpoint")
	}
	if err == nil {
		s.Checkpoint = proto.Hash(root)
	}
	return s, err
}
func fullAuthIntegrity(ctx context.Context, tx *sql.Tx, c AuthenticatedState) error {
	if err := checkAuthCounts(ctx, tx, c); err != nil {
		return err
	}
	if err := newAuthView(ctx, tx, c).expect(totalsKey(), c.totalsValue(), true); err != nil {
		return err
	}
	var after []byte
	var count uint64
	for {
		rows, err := tx.QueryContext(ctx, `SELECT addr FROM accounts WHERE $1::bytea IS NULL OR addr>$1 ORDER BY addr LIMIT 256`, after)
		if err != nil {
			return err
		}
		var addresses []proto.Hash
		for rows.Next() {
			var b []byte
			if err := rows.Scan(&b); err != nil {
				rows.Close()
				return err
			}
			if len(b) != 32 {
				rows.Close()
				return errors.New("account address length")
			}
			addresses = append(addresses, proto.Hash(b))
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if len(addresses) == 0 {
			break
		}
		view := newAuthView(ctx, tx, c)
		for _, addr := range addresses {
			if _, found, err := view.read(addr); err != nil {
				return err
			} else if !found {
				return errors.New("snapshot lost an account")
			}
			count++
		}
		after = bytes.Clone(addresses[len(addresses)-1][:])
	}
	if count != c.Accounts {
		return errors.New("snapshot complete account count mismatch")
	}
	for h := authStart(c.Height); h <= c.Height && h > 0; h++ {
		var raw []byte
		if err := tx.QueryRowContext(ctx, `SELECT raw FROM constella_auth_context WHERE height=$1`, h).Scan(&raw); err != nil {
			return err
		}
		msg, err := proto.ParseMsg(raw)
		if err != nil || msg.Share.Height != h || proto.ShareRoot(msg.Txs, msg.Claims) != msg.Share.TxRoot {
			return errors.New("snapshot context encoding mismatch")
		}
		value, err := statetree.ContextValue(uint64(h), msg.Share.ID(), raw)
		if err != nil {
			return err
		}
		if err := newAuthView(ctx, tx, c).expect(statetree.ContextKey(uint64(h)), value, true); err != nil {
			return err
		}
	}
	return nil
}
func (l *AuthenticatedLedger) ExportSnapshot(ctx context.Context, destination string, limits storagepack.Limits) (string, error) {
	l.store.stateMu.Lock()
	defer l.store.stateMu.Unlock()
	tx, err := l.store.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := requireVerified(ctx, tx); err != nil {
		return "", err
	}
	if err := requireFullHistory(ctx, tx); err != nil {
		return "", err
	}
	if yes, err := partitioned(ctx, tx); err != nil {
		return "", err
	} else if yes {
		var floor uint64
		if err := tx.QueryRowContext(ctx, `SELECT undo_floor FROM constella_history_retention WHERE id=true`).Scan(&floor); err != nil {
			return "", err
		}
		if floor != 0 {
			return "", errors.New("full snapshot requires restoring archived canonical undo first")
		}
	}
	c, err := authReadCheckpoint(ctx, tx, false)
	if err != nil {
		return "", err
	}
	checked := &AuthenticatedLedger{store: l.store, chain: l.chain}
	if err := checked.restore(ctx, tx, c); err != nil {
		return "", err
	}
	var tip []byte
	var height int64
	if err := tx.QueryRowContext(ctx, `SELECT tip,height FROM constella_history_state WHERE id=true`).Scan(&tip, &height); err != nil {
		return "", err
	}
	if !bytes.Equal(tip, c.Tip[:]) || height != int64(c.Height) {
		return "", errors.New("proof/accounting snapshot tips differ")
	}
	if err := fullAuthIntegrity(ctx, tx, c); err != nil {
		return "", err
	}
	m := storagepack.Manifest{Kind: "sql-snapshot", Network: proto.ChainIDHex(), Genesis: hex.EncodeToString(c.Genesis[:]), Tip: hex.EncodeToString(c.Tip[:]),
		Checkpoint: hex.EncodeToString(c.Commitment[:]), Height: uint64(c.Height), Work: checked.acc.Tip().Work, Layout: "authenticated-sql-1"}
	out, err := storagepack.New(destination, m, limits)
	if err != nil {
		return "", err
	}
	defer out.Close()
	for _, table := range snapshotTables {
		if err := out.Add(table.name+".rows", func(emit func([]byte) error) error {
			filter := ""
			columns := table.columns
			if table.name == "meta" {
				filter = ` WHERE key IN (` + snapshotMetaKeys + `)`
				columns = `key,CASE WHEN key='known' THEN (SELECT (known-1)::text FROM constella_history_state WHERE id=true) ELSE value END AS value`
			}
			rows, err := tx.QueryContext(ctx, `SELECT to_jsonb(r)::text FROM (SELECT `+columns+` FROM `+pq.QuoteIdentifier(table.name)+filter+` ORDER BY `+table.order+`) r`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var b []byte
				if err := rows.Scan(&b); err != nil {
					return err
				}
				if err := emit(b); err != nil {
					return err
				}
			}
			return rows.Err()
		}); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	pin, err := out.Publish()
	if err != nil {
		return "", err
	}
	if _, err := l.store.DB.ExecContext(ctx, snapshotRegistryDDL); err != nil {
		return "", err
	}
	_, err = l.store.DB.ExecContext(ctx, `INSERT INTO constella_snapshot_registry(manifest,checkpoint,tip,height) VALUES($1,$2,$3,$4) ON CONFLICT(manifest) DO NOTHING`, pin, c.Commitment[:], c.Tip[:], c.Height)
	return pin, err
}

// ImportSnapshot publishes a NEW schema atomically as assumed, never verified.
// The required pin must be selected outside the downloaded bundle. Independent
// genesis replay is still mandatory because current headers do not bind roots.
func ImportSnapshot(ctx context.Context, admin *sql.DB, name, path, pinned string, limits storagepack.Limits) error {
	if !developmentSchema.MatchString(name) {
		return errors.New("new development schema required")
	}
	pack, err := storagepack.Open(path, pinned, limits)
	if err != nil {
		return err
	}
	defer pack.Close()
	m := pack.Manifest
	genesis := proto.Genesis()
	gid := genesis.ID()
	if m.Kind != "sql-snapshot" || m.Layout != "authenticated-sql-1" || m.Network != proto.ChainIDHex() || m.Genesis != hex.EncodeToString(gid[:]) || len(m.Files) != len(snapshotTables) {
		return errors.New("foreign/incompatible snapshot")
	}
	for i, t := range snapshotTables {
		if m.Files[i].Name != t.name+".rows" {
			return errors.New("snapshot allowlist/order mismatch")
		}
	}
	tx, err := admin.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(name)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('search_path',$1,true)`, pq.QuoteIdentifier(name)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, schema+snapshotHistoryDDL+authenticatedSchema+`;TRUNCATE constella_auth_counts;`+lifecycleDDL); err != nil {
		return err
	}
	for _, table := range snapshotTables {
		expected := strings.Split(table.columns, ",")
		if err := pack.Visit(table.name+".rows", func(b []byte) error {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(b, &fields); err != nil {
				return err
			}
			if len(fields) != len(expected) {
				return errors.New("snapshot row column count mismatch")
			}
			for _, key := range expected {
				if _, ok := fields[key]; !ok {
					return errors.New("snapshot unknown/missing row column")
				}
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO `+pq.QuoteIdentifier(table.name)+` (`+table.columns+`) SELECT `+table.columns+` FROM json_populate_record(NULL::`+pq.QuoteIdentifier(table.name)+`,$1::json)`, string(b))
			return err
		}); err != nil {
			return fmt.Errorf("%s: %w", table.name, err)
		}
	}
	var privateMeta bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM meta WHERE key NOT IN (`+snapshotMetaKeys+`))`).Scan(&privateMeta); err != nil {
		return err
	}
	if privateMeta {
		return errors.New("snapshot contains non-public metadata")
	}
	c, err := authReadCheckpoint(ctx, tx, false)
	if err != nil {
		return err
	}
	if c.Height != uint32(m.Height) || uint64(c.Height) != m.Height || hex.EncodeToString(c.Tip[:]) != m.Tip || hex.EncodeToString(c.Commitment[:]) != m.Checkpoint {
		return errors.New("snapshot manifest/checkpoint mismatch")
	}
	var work uint64
	if c.Height > 0 {
		var encoded []byte
		if err := tx.QueryRowContext(ctx, `SELECT work FROM constella_verified WHERE id=$1`, c.Tip[:]).Scan(&encoded); err != nil {
			return err
		}
		if len(encoded) != 8 {
			return errors.New("snapshot base work encoding mismatch")
		}
		work = binary.LittleEndian.Uint64(encoded)
	}
	if m.Work != work {
		return errors.New("snapshot manifest work differs from base proof record")
	}
	if err := fullAuthIntegrity(ctx, tx, c); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `SELECT setval(pg_get_serial_sequence('shares','seq'),COALESCE((SELECT max(seq) FROM shares),1),EXISTS(SELECT 1 FROM shares))`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO constella_storage_lifecycle(id,status,manifest,checkpoint,cursor) VALUES(true,'assumed',$1,$2,0)`, pinned, c.Commitment[:]); err != nil {
		return err
	}
	if err := authInstallGuards(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}
