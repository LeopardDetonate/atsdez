package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/storagepack"
)

func isArchiveUnavailable(err error) bool {
	return errors.Is(err, storagepack.ErrUnavailable) || errors.Is(err, ErrColdHistory)
}
func archivedUndo(ctx context.Context, tx *sql.Tx, c AuthenticatedState) ([]byte, []byte, error) {
	yes, err := partitioned(ctx, tx)
	if err != nil || !yes {
		return nil, nil, errors.Join(sql.ErrNoRows, err)
	}
	var floor uint64
	if err := tx.QueryRowContext(ctx, `SELECT undo_floor FROM constella_history_retention WHERE id=true`).Scan(&floor); err != nil {
		return nil, nil, err
	}
	if uint64(c.Height) > floor {
		return nil, nil, sql.ErrNoRows
	}
	info, err := rangeInfo(ctx, tx, uint64(c.Height))
	if err != nil {
		return nil, nil, err
	}
	b, err := archiveRow(info, "constella_auth_undo", "tip", c.Tip[:])
	if err != nil {
		return nil, nil, err
	}
	var row struct{ Record, Checksum string }
	if err := json.Unmarshal(b, &row); err != nil {
		return nil, nil, err
	}
	record, err := decodeArchiveBytes(row.Record)
	if err != nil {
		return nil, nil, err
	}
	sum, err := decodeArchiveBytes(row.Checksum)
	return record, sum, err
}
func (h *verifiedHistory) lookupPartitioned(id proto.Hash) (*consensus.Node, error) {
	var q sqlQuery = h.conn
	if h.tx != nil {
		q = h.tx
	}
	var height uint32
	var digest []byte
	err := q.QueryRowContext(h.ctx, `SELECT height,raw_hash FROM constella_share_routes WHERE id=$1`, id[:]).Scan(&height, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	n, err := decodeHistory(q.QueryRowContext(h.ctx, `SELECT id,raw,height,work,tlen,p,base,checksum FROM constella_verified WHERE height=$1 AND id=$2`, height, id[:]))
	if err != nil {
		return nil, err
	}
	if n == nil {
		info, err := rangeInfo(h.ctx, q, uint64(height))
		if err != nil {
			return nil, err
		}
		if info.State != "cold" {
			return nil, errors.New("missing hot verified history")
		}
		b, err := archiveRow(info, "constella_verified", "id", id[:])
		if err != nil {
			return nil, err
		}
		n, err = decodeHistory(q.QueryRowContext(h.ctx, `SELECT id,raw,height,work,tlen,p,base,checksum FROM json_populate_record(NULL::constella_verified,$1::json)`, string(b)))
		if err != nil {
			return nil, err
		}
	}
	if n == nil || n.ID != id || n.Height != height {
		return nil, errors.New("archive history identity/height mismatch")
	}
	want := rawHistoryHash(n.Msg.Raw)
	if !bytes.Equal(digest, want[:]) {
		return nil, errors.New("archive payload differs from retained route")
	}
	return n, nil
}
func (h *verifiedHistory) canonicalPartitioned(start uint32, limit int) ([]*consensus.Node, error) {
	rows, err := h.conn.QueryContext(h.ctx, `SELECT height,id FROM constella_canonical WHERE height >= $1 ORDER BY height LIMIT $2`, start, limit)
	if err != nil {
		return nil, err
	}
	var ids []proto.Hash
	for rows.Next() {
		var height uint32
		var b []byte
		if err := rows.Scan(&height, &b); err != nil {
			rows.Close()
			return nil, err
		}
		if len(b) != 32 || height != start+uint32(len(ids)) {
			rows.Close()
			return nil, errors.New("missing canonical archive route")
		}
		ids = append(ids, proto.Hash(b))
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	want := 0
	if start <= h.height {
		want = min(limit, int(uint64(h.height)-uint64(start)+1))
	}
	if len(ids) != want {
		return nil, errors.New("incomplete canonical archive routing")
	}
	var nodes []*consensus.Node
	for _, id := range ids {
		n, err := h.Lookup(id)
		if err != nil {
			return nil, err
		}
		if n == nil {
			return nil, errors.New("canonical archive record missing")
		}
		nodes = append(nodes, n)
	}
	return nodes, nil
}
