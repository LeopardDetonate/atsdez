package store

import (
	"context"
	"database/sql"
	"errors"
)

// StreamRawAfter reads only the as-yet-unvalidated input suffix. The progress
// cursor advances atomically with each persisted proof record, not via MAX(seq)
// over an unvalidated input set. The single writer owns ingress during loading.
func (s *Store) StreamRawAfter(ctx context.Context, cursor int64, visit func([]byte, int, int) error) (int, error) {
	if cursor < 0 {
		return 0, errors.New("invalid recovery input cursor")
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM shares WHERE seq>$1`, cursor).Scan(&total); err != nil {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT raw FROM shares WHERE seq>$1 ORDER BY seq`, cursor)
	if err != nil {
		return 0, err
	}
	processed := 0
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			_ = rows.Close()
			return processed, err
		}
		processed++
		if err := visit(raw, processed, total); err != nil {
			_ = rows.Close()
			return processed, err
		}
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return processed, err
	}
	return processed, tx.Commit()
}
