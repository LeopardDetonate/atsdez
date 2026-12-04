// 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"

	"github.com/craigderington/constella/explorer/internal/blake2b"
	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
)

func rawHistoryHash(raw []byte) proto.Hash {
	return blake2b.Sum256(append([]byte("CSTL-ARCHIVE-RAW1"), raw...))
}
func insertRoute(ctx context.Context, tx *sql.Tx, n *consensus.Node) error {
	sum := rawHistoryHash(n.Msg.Raw)
	result, err := tx.ExecContext(ctx, `INSERT INTO constella_share_routes(id,height,raw_hash) VALUES($1,$2,$3) ON CONFLICT(id) DO NOTHING`, n.ID[:], n.Height, sum[:])
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 1 {
		return nil
	}
	var height uint32
	var before []byte
	if err := tx.QueryRowContext(ctx, `SELECT height,raw_hash FROM constella_share_routes WHERE id=$1`, n.ID[:]).Scan(&height, &before); err != nil {
		return err
	}
	if height != n.Height || !bytes.Equal(before, sum[:]) {
		return errors.New("global share identity/height/payload mismatch")
	}
	return nil
}
func insertPayout(ctx context.Context, tx *sql.Tx, table string, p consensus.Payout) error {
	if table != "payouts" && table != "sci_payouts" {
		return errors.New("invalid payout table")
	}
	part, err := partitioned(ctx, tx)
	if err != nil {
		return err
	}
	query := `INSERT INTO ` + table + `(block_id,addr,amount) VALUES($1,$2,$3) ON CONFLICT(block_id,addr) DO UPDATE SET amount=EXCLUDED.amount`
	if part {
		query = `INSERT INTO ` + table + `(block_id,addr,amount,block_height) SELECT $1,$2,$3,height FROM constella_share_routes WHERE id=$1 ON CONFLICT(block_height,block_id,addr) DO UPDATE SET amount=EXCLUDED.amount`
	}
	result, err := tx.ExecContext(ctx, query, p.Block[:], p.Addr[:], u64(p.Amount))
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("payout has no share route")
	}
	return nil
}
func requireFullHistory(ctx context.Context, q sqlQuery) error {
	if err := requireVerified(ctx, q); err != nil {
		return err
	}
	yes, err := partitioned(ctx, q)
	if err != nil || !yes {
		return err
	}
	var cold bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM constella_history_ranges WHERE state='cold')`).Scan(&cold); err != nil {
		return err
	}
	if cold {
		return ErrColdHistory
	}
	return nil
}
