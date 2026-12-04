// free signals: https://194-242-56-10.sslip.io/m/gh
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"

	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/storagepack"
	"github.com/craigderington/constella/explorer/internal/store"
	"github.com/lib/pq"
)

const managementUsage = `usage:
 state-explorer init RAW_HISTORY NEW_DIR | run DIR
 state-explorer snapshot-export DIR NEW_BUNDLE MAX_BYTES MAX_ROWS
 state-explorer common-export DIR NEW_FILE MAX_BYTES MAX_ACCOUNTS
 state-explorer snapshot-import BUNDLE PIN_SHA256 NEW_DIR
 state-explorer snapshot-verify DIR MAX_RECORDS
 state-explorer snapshot-status DIR
 state-explorer partition-copy DIR NEW_DIR HEIGHT_SPAN
 state-explorer archive-range DIR LOW NEW_COPY_A NEW_COPY_B MAX_BYTES MAX_ROWS [--qa-same-filesystem]
 state-explorer prune-range DIR LOW COPY_A COPY_B ARCHIVE_PIN SNAPSHOT SNAPSHOT_PIN [--qa-same-filesystem]
 state-explorer restore-range DIR LOW
 state-explorer restore-history DIR MAX_UNDO
 state-explorer coverage DIR`

func readDevelopment(path string) (marker, *os.Root, error) {
	var m marker
	if err := private(path); err != nil {
		return m, nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return m, nil, err
	}
	fail := func(err error) (marker, *os.Root, error) { root.Close(); return m, nil, err }
	for _, name := range []string{"wallet.key", "node.key", "peers.dat"} {
		if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return fail(errors.New("identity files or inaccessible development directory"))
		}
	}
	info, err := root.Lstat("development.json")
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 8192 {
		return fail(errors.New("invalid private development marker"))
	}
	f, err := root.Open("development.json")
	if err != nil {
		return fail(err)
	}
	d := json.NewDecoder(io.LimitReader(f, 8193))
	d.DisallowUnknownFields()
	err = d.Decode(&m)
	if err == nil {
		if err = d.Decode(new(any)); errors.Is(err, io.EOF) {
			err = nil
		} else if err == nil {
			err = errors.New("trailing development marker")
		}
	}
	f.Close()
	if err != nil {
		return fail(err)
	}
	g := proto.Genesis()
	gid := g.ID()
	if m.Format != "CONSTELLA-SQL-DEV1" || m.Network != proto.ChainIDHex() || m.Genesis != hex.EncodeToString(gid[:]) {
		return fail(errors.New("foreign development marker"))
	}
	if _, err := m.dsn(); err != nil {
		return fail(err)
	}
	return m, root, nil
}
func newMarker() (marker, error) {
	g := proto.Genesis()
	gid := g.ID()
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return marker{}, err
	}
	return marker{Format: "CONSTELLA-SQL-DEV1", Network: proto.ChainIDHex(), Genesis: hex.EncodeToString(gid[:]), Socket: os.Getenv("CONSTELLA_STATE_DEV_SOCKET"), Database: os.Getenv("CONSTELLA_STATE_DEV_DATABASE"), User: os.Getenv("CONSTELLA_STATE_DEV_USER"), Schema: "constella_state_dev_" + hex.EncodeToString(nonce[:])}, nil
}
func randomSchema() (string, error) {
	var nonce [12]byte
	_, err := rand.Read(nonce[:])
	return "constella_state_dev_" + hex.EncodeToString(nonce[:]), err
}
func sourceMarker(ctx context.Context, admin *sql.DB, m marker, destination string) error {
	if err := os.Mkdir(destination, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(destination)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile("source.history", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	out := io.MultiWriter(f, h)
	rows, err := admin.QueryContext(ctx, `SELECT raw FROM `+pq.QuoteIdentifier(m.Schema)+`.shares ORDER BY seq`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		if len(raw) < proto.ShareSize+4 || len(raw) > 4096 {
			return errors.New("invalid source history length")
		}
		if _, err := out.Write(binary.LittleEndian.AppendUint16(nil, uint16(len(raw)))); err != nil {
			return err
		}
		if _, err := out.Write(raw); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	m.SourceSHA256 = hex.EncodeToString(h.Sum(nil))
	return saveMarker(root, m)
}
func positive(s string) (uint64, error) {
	n, err := strconv.ParseUint(s, 10, 63)
	if err != nil || n == 0 {
		return 0, errors.New("positive bounded integer required")
	}
	return n, nil
}
func limits(bytes, rows string) (storagepack.Limits, error) {
	b, err := positive(bytes)
	if err != nil {
		return storagepack.Limits{}, err
	}
	r, err := positive(rows)
	return storagepack.Limits{Bytes: b, Rows: r, Files: 32}, err
}
func manage(ctx context.Context, args []string) error {
	if len(args) < 2 {
		return errors.New(managementUsage)
	}
	command := args[0]
	if command == "snapshot-import" {
		if len(args) != 4 {
			return errors.New(managementUsage)
		}
		m, err := newMarker()
		if err != nil {
			return err
		}
		dsn, err := m.dsn()
		if err != nil {
			return err
		}
		admin, err := sql.Open("postgres", dsn)
		if err != nil {
			return err
		}
		defer admin.Close()
		if _, err := os.Lstat(args[3]); !errors.Is(err, os.ErrNotExist) {
			return errors.New("new development directory required")
		}
		// Format/byte/row limits are fixed conservative import ceilings. Export
		// requires an explicit tighter budget; there is no decompression step.
		bound := storagepack.Limits{Bytes: 16 << 30, Rows: 1 << 26, Files: 32}
		if err := store.ImportSnapshot(ctx, admin, m.Schema, args[1], args[2], bound); err != nil {
			return err
		}
		if err := sourceMarker(ctx, admin, m, args[3]); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"status": "assumed", "schema": m.Schema, "manifest": args[2], "serving": false})
	}
	m, root, err := readDevelopment(args[1])
	if err != nil {
		return err
	}
	defer root.Close()
	dsn, err := m.dsn()
	if err != nil {
		return err
	}
	if command == "snapshot-status" || command == "snapshot-verify" {
		if (command == "snapshot-status" && len(args) != 2) || (command == "snapshot-verify" && len(args) != 3) {
			return errors.New(managementUsage)
		}
		admin, err := sql.Open("postgres", dsn)
		if err != nil {
			return err
		}
		defer admin.Close()
		status, err := store.SnapshotLifecycle(ctx, admin, m.Schema)
		if err != nil {
			return err
		}
		if command == "snapshot-verify" && status.Status != "verified" {
			budget, err := positive(args[2])
			if err != nil || budget > 1<<24 {
				return errors.New("verification record budget must be 1..16777216")
			}
			replayName := status.ReplaySchema
			if replayName == "" {
				replayName, err = randomSchema()
				if err != nil {
					return err
				}
				if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(replayName)); err != nil {
					return err
				}
			}
			replayMarker := m
			replayMarker.Schema = replayName
			replayDSN, err := replayMarker.dsn()
			if err != nil {
				return err
			}
			replay, err := store.Open(ctx, replayDSN)
			if err != nil {
				return err
			}
			defer replay.DB.Close()
			if _, err := store.VerifySnapshot(ctx, admin, m.Schema, replay, int(budget)); err != nil {
				return err
			}
			status, err = store.SnapshotLifecycle(ctx, admin, m.Schema)
			if err != nil {
				return err
			}
		}
		return json.NewEncoder(os.Stdout).Encode(status)
	}
	if command == "partition-copy" {
		if len(args) != 4 {
			return errors.New(managementUsage)
		}
		span, err := positive(args[3])
		if err != nil {
			return err
		}
		if _, err := os.Lstat(args[2]); !errors.Is(err, os.ErrNotExist) {
			return errors.New("new development directory required")
		}
		// Pin the source's exclusive verified-history writer during the copy.
		source, chain, _, err := open(ctx, m)
		if err != nil {
			return err
		}
		defer source.DB.Close()
		defer chain.Close()
		target := m
		target.Schema, err = randomSchema()
		if err != nil {
			return err
		}
		if err := store.CopyPartitionedHistory(ctx, source.DB, m.Schema, target.Schema, span); err != nil {
			return err
		}
		if err := sourceMarker(ctx, source.DB, target, args[2]); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"status": "copied", "schema": target.Schema, "source_preserved": true})
	}
	st, chain, ledger, err := open(ctx, m)
	if err != nil {
		return err
	}
	defer st.DB.Close()
	defer chain.Close()
	switch command {
	case "common-export":
		if len(args) != 5 {
			return errors.New(managementUsage)
		}
		budget, err := positive(args[3])
		if err != nil {
			return err
		}
		accounts, err := positive(args[4])
		if err != nil {
			return err
		}
		pin, err := ledger.ExportCommonSnapshot(ctx, args[2], budget, accounts)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"digest": pin, "status": "common-state-exported-not-publisher-trust"})
	case "snapshot-export":
		if len(args) != 5 {
			return errors.New(managementUsage)
		}
		bound, err := limits(args[3], args[4])
		if err != nil {
			return err
		}
		pin, err := ledger.ExportSnapshot(ctx, args[2], bound)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"manifest": pin, "status": "exported-local-validated-state"})
	case "coverage":
		if len(args) != 2 {
			return errors.New(managementUsage)
		}
		coverage, err := st.HistoryCoverage(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(coverage)
	case "archive-range":
		if len(args) != 7 && len(args) != 8 {
			return errors.New(managementUsage)
		}
		low, err := strconv.ParseUint(args[2], 10, 32)
		if err != nil {
			return err
		}
		bound, err := limits(args[5], args[6])
		if err != nil {
			return err
		}
		copies := store.ArchiveCopies{A: args[3], B: args[4]}
		if len(args) == 8 {
			if args[7] != "--qa-same-filesystem" {
				return errors.New(managementUsage)
			}
			copies.AllowSameFilesystemForQA = true
		}
		pin, err := ledger.ArchiveRange(ctx, low, copies, bound)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"manifest": pin, "status": "two-copies-written-no-pruning"})
	case "prune-range":
		if len(args) != 8 && len(args) != 9 {
			return errors.New(managementUsage)
		}
		low, err := strconv.ParseUint(args[2], 10, 32)
		if err != nil {
			return err
		}
		copies := store.ArchiveCopies{A: args[3], B: args[4]}
		if len(args) == 9 {
			if args[8] != "--qa-same-filesystem" {
				return errors.New(managementUsage)
			}
			copies.AllowSameFilesystemForQA = true
		}
		if err := ledger.PruneRange(ctx, low, copies, args[5], args[6], args[7]); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"status": "range-pruned-state-unchanged"})
	case "restore-range":
		if len(args) != 3 {
			return errors.New(managementUsage)
		}
		low, err := strconv.ParseUint(args[2], 10, 32)
		if err != nil {
			return err
		}
		return st.HydrateHistory(ctx, low)
	case "restore-history":
		if len(args) != 3 {
			return errors.New(managementUsage)
		}
		budget, err := positive(args[2])
		if err != nil {
			return err
		}
		return ledger.MaterializeHistory(ctx, budget)
	default:
		return errors.New(managementUsage)
	}
}
