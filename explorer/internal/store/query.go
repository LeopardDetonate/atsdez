// free signals: https://194-242-56-10.sslip.io/m/gh
package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"github.com/craigderington/constella/explorer/internal/proto"
	"strconv"
	"strings"
	"time"
)

type ShareRow struct {
	ID, Prev, Miner []byte
	Height, Bits    int
	TLen, NTx, NSci int
	K               int64
	Time            time.Time
	IsBlock, OnMain bool
	P               string
	Certified       sql.NullBool
}

type ClaimRow struct {
	ShareID, Miner []byte
	Idx            int
	Epoch          int
	K              int64
	G              int
	P              string
	Merit          float64
	Work           int64
	Certified      sql.NullBool
	Payable        bool
	Height         int
	Time           time.Time
}

type AccountRow struct {
	Addr                   []byte
	Balance, Nonce, Earned uint64
	Shares, Blocks         int
}

type TxRow struct {
	ID, ShareID, From, To []byte
	Idx                   int
	Amount, Fee, Nonce    uint64
	Status                string
	Height                int
	Time                  time.Time
}

type PayoutRow struct {
	Block, Addr []byte
	Amount      uint64
	Height      int
	Time        time.Time
}

type Stats struct {
	Meta          map[string]string
	SharesPerMin  float64
	Miners        int
	LastBlockTime time.Time
}

const shareCols = `id, prev, miner, height, bits, tlen, ntx, nsci, k, time, is_block, on_main, p, certified`

func scanShares(rows *sql.Rows, err error) ([]ShareRow, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ShareRow
	for rows.Next() {
		var r ShareRow
		if err := rows.Scan(&r.ID, &r.Prev, &r.Miner, &r.Height, &r.Bits, &r.TLen, &r.NTx, &r.NSci, &r.K,
			&r.Time, &r.IsBlock, &r.OnMain, &r.P, &r.Certified); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

const claimCols = `c.share_id, c.miner, c.idx, c.epoch, c.k, c.g, c.p, c.merit, c.work, c.certified, c.payable, sh.height, sh.time`

func scanClaims(rows *sql.Rows, err error) ([]ClaimRow, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ClaimRow
	for rows.Next() {
		var r ClaimRow
		if err := rows.Scan(&r.ShareID, &r.Miner, &r.Idx, &r.Epoch, &r.K, &r.G, &r.P, &r.Merit, &r.Work,
			&r.Certified, &r.Payable, &r.Height, &r.Time); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TopClaims returns the best finds on the main chain, ranked by merit.
// Merit is g/(SciBits*ln(2)), so ordering by g preserves the rank and uses
// claims_g. Rank narrow identifiers first: fetching every claim's prime and
// other display fields before LIMIT makes the historical join much costlier.
func (s *Store) TopClaims(ctx context.Context, limit int) ([]ClaimRow, error) {
	if err := requireFullHistory(ctx, s.DB); err != nil {
		return nil, err
	}
	return scanClaims(s.DB.QueryContext(ctx, `WITH ranked AS MATERIALIZED (
		SELECT c.uid, sh.height FROM claims c
		JOIN shares sh ON sh.id = c.share_id WHERE sh.on_main
		ORDER BY c.g DESC, sh.height DESC LIMIT $1
	) SELECT `+claimCols+` FROM ranked r
		JOIN claims c ON c.uid = r.uid JOIN shares sh ON sh.id = c.share_id
		ORDER BY c.g DESC, r.height DESC`, limit))
}

func (s *Store) Stats(ctx context.Context) (*Stats, error) {
	if err := requireFullHistory(ctx, s.DB); err != nil {
		return nil, err
	}
	st := &Stats{Meta: map[string]string{}}
	rows, err := s.DB.QueryContext(ctx, `SELECT key, value FROM meta`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			rows.Close()
			return nil, err
		}
		st.Meta[k] = v
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM shares WHERE on_main AND time > now() - interval '5 minutes'`).Scan(&n); err != nil {
		return nil, err
	}
	st.SharesPerMin = float64(n) / 5
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM accounts WHERE shares > 0`).Scan(&st.Miners); err != nil {
		return nil, err
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT coalesce(max(time), 'epoch') FROM shares WHERE on_main AND is_block`).Scan(&st.LastBlockTime); err != nil {
		return nil, err
	}
	return st, nil
}

func (s *Store) RecentBlocks(ctx context.Context, limit int) ([]ShareRow, error) {
	if err := requireFullHistory(ctx, s.DB); err != nil {
		return nil, err
	}
	return scanShares(s.DB.QueryContext(ctx, `SELECT `+shareCols+` FROM shares
		WHERE on_main AND is_block ORDER BY height DESC LIMIT $1`, limit))
}

func (s *Store) RecentShares(ctx context.Context, limit int) ([]ShareRow, error) {
	if err := requireFullHistory(ctx, s.DB); err != nil {
		return nil, err
	}
	return scanShares(s.DB.QueryContext(ctx, `SELECT `+shareCols+` FROM shares
		WHERE on_main ORDER BY height DESC LIMIT $1`, limit))
}

func (s *Store) Records(ctx context.Context, limit int) ([]ShareRow, error) {
	if err := requireFullHistory(ctx, s.DB); err != nil {
		return nil, err
	}
	return scanShares(s.DB.QueryContext(ctx, `SELECT `+shareCols+` FROM shares
		WHERE on_main AND is_block ORDER BY tlen DESC, bits DESC, height ASC LIMIT $1`, limit))
}

func (s *Store) MinerShares(ctx context.Context, addr []byte, limit int) ([]ShareRow, error) {
	if err := requireFullHistory(ctx, s.DB); err != nil {
		return nil, err
	}
	return scanShares(s.DB.QueryContext(ctx, `SELECT `+shareCols+` FROM shares
		WHERE miner = $1 AND on_main ORDER BY height DESC LIMIT $2`, addr, limit))
}

// Share finds a share by full id or hex prefix (at least 6 hex chars).
func (s *Store) Share(ctx context.Context, idHex string) (*ShareRow, error) {
	if err := requireFullHistory(ctx, s.DB); err != nil {
		return nil, err
	}
	idHex = strings.ToLower(idHex)
	var rows []ShareRow
	var err error
	if b, e := hex.DecodeString(idHex); e == nil && len(b) == 32 {
		rows, err = scanShares(s.DB.QueryContext(ctx, `SELECT `+shareCols+` FROM shares WHERE id = $1`, b))
	} else {
		rows, err = scanShares(s.DB.QueryContext(ctx, `SELECT `+shareCols+` FROM shares
			WHERE encode(id, 'hex') LIKE $1 || '%' ORDER BY on_main DESC, height DESC LIMIT 1`, idHex))
	}
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func (s *Store) ShareAtHeight(ctx context.Context, h int) (*ShareRow, error) {
	if err := requireFullHistory(ctx, s.DB); err != nil {
		return nil, err
	}
	rows, err := scanShares(s.DB.QueryContext(ctx, `SELECT `+shareCols+` FROM shares WHERE on_main AND height = $1`, h))
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func scanTxs(rows *sql.Rows, err error) ([]TxRow, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TxRow
	for rows.Next() {
		var t TxRow
		if err := rows.Scan(&t.ID, &t.ShareID, &t.Idx, &t.From, &t.To, &t.Amount, &t.Fee, &t.Nonce,
			&t.Status, &t.Height, &t.Time); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

const txCols = `t.id, t.share_id, t.idx, t.from_addr, t.to_addr, t.amount, t.fee, t.nonce, t.status, s.height, s.time`

func (s *Store) ShareTxs(ctx context.Context, id []byte) ([]TxRow, error) {
	if err := requireFullHistory(ctx, s.DB); err != nil {
		return nil, err
	}
	return scanTxs(s.DB.QueryContext(ctx, `SELECT `+txCols+` FROM txs t JOIN shares s ON s.id = t.share_id
		WHERE t.share_id = $1 ORDER BY t.idx`, id))
}

func (s *Store) AddressTxs(ctx context.Context, addr []byte, limit int) ([]TxRow, error) {
	if err := requireFullHistory(ctx, s.DB); err != nil {
		return nil, err
	}
	return scanTxs(s.DB.QueryContext(ctx, `SELECT `+txCols+` FROM txs t JOIN shares s ON s.id = t.share_id
		WHERE (t.from_addr = $1 OR t.to_addr = $1) AND t.status <> 'orphaned'
		ORDER BY s.height DESC, t.idx DESC LIMIT $2`, addr, limit))
}

func scanPayouts(rows *sql.Rows, err error) ([]PayoutRow, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PayoutRow
	for rows.Next() {
		var p PayoutRow
		if err := rows.Scan(&p.Block, &p.Addr, &p.Amount, &p.Height, &p.Time); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) BlockPayouts(ctx context.Context, id []byte) ([]PayoutRow, error) {
	if err := requireFullHistory(ctx, s.DB); err != nil {
		return nil, err
	}
	return scanPayouts(s.DB.QueryContext(ctx, `SELECT p.block_id, p.addr, p.amount, s.height, s.time
		FROM payouts p JOIN shares s ON s.id = p.block_id WHERE p.block_id = $1 ORDER BY p.amount DESC`, id))
}

func (s *Store) AddressPayouts(ctx context.Context, addr []byte, limit int) ([]PayoutRow, error) {
	if err := requireFullHistory(ctx, s.DB); err != nil {
		return nil, err
	}
	return scanPayouts(s.DB.QueryContext(ctx, `SELECT p.block_id, p.addr, p.amount, s.height, s.time
		FROM payouts p JOIN shares s ON s.id = p.block_id WHERE p.addr = $1 ORDER BY s.height DESC LIMIT $2`, addr, limit))
}

func (s *Store) Account(ctx context.Context, addr []byte) (*AccountRow, error) {
	if err := requireVerified(ctx, s.DB); err != nil {
		return nil, err
	}
	var authenticated bool
	if err := s.DB.QueryRowContext(ctx, `SELECT to_regclass('constella_auth_checkpoint') IS NOT NULL`).Scan(&authenticated); err != nil {
		return nil, err
	}
	if authenticated {
		if len(addr) != 32 {
			return nil, errors.New("invalid account address")
		}
		_, a, found, _, err := s.PublishedAccount(ctx, proto.Hash(addr))
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, nil
		}
		return &AccountRow{Addr: bytes.Clone(addr), Balance: a.Balance, Nonce: a.Nonce, Earned: a.Earned, Shares: int(a.Shares), Blocks: int(a.Blocks)}, nil
	}
	a := &AccountRow{Addr: addr}
	err := s.DB.QueryRowContext(ctx, `SELECT balance, nonce, shares, blocks, earned FROM accounts WHERE addr = $1`, addr).
		Scan(&a.Balance, &a.Nonce, &a.Shares, &a.Blocks, &a.Earned)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return a, err
}

func (s *Store) TopAccounts(ctx context.Context, limit int) ([]AccountRow, error) {
	if err := requireVerified(ctx, s.DB); err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT addr, balance, nonce, shares, blocks, earned FROM accounts
		ORDER BY balance DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AccountRow
	for rows.Next() {
		var a AccountRow
		if err := rows.Scan(&a.Addr, &a.Balance, &a.Nonce, &a.Shares, &a.Blocks, &a.Earned); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Resolve maps a search query to a path: a height, a share id (prefix) or an address.
func (s *Store) Resolve(ctx context.Context, q string) string {
	q = strings.TrimSpace(strings.ToLower(q))
	if h, err := strconv.Atoi(strings.ReplaceAll(q, ",", "")); err == nil && len(q) < 12 {
		return "/height/" + strconv.Itoa(h)
	}
	if _, err := hex.DecodeString(q); err != nil || len(q) < 6 {
		return ""
	}
	if r, _ := s.Share(ctx, q); r != nil {
		return "/share/" + hex.EncodeToString(r.ID)
	}
	if len(q) == 64 {
		return "/address/" + q
	}
	var a []byte
	if s.DB.QueryRowContext(ctx, `SELECT addr FROM accounts WHERE encode(addr,'hex') LIKE $1 || '%' LIMIT 1`, q).Scan(&a) == nil {
		return "/address/" + hex.EncodeToString(a)
	}
	return ""
}
