package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"strconv"

	"github.com/craigderington/constella/explorer/internal/observatory"
	"github.com/craigderington/constella/explorer/internal/proto"
)

// ObservatorySnapshot reads canonical rows and their published tip from one
// independent SQL snapshot. It neither revalidates proofs nor changes history,
// and remains independent of the consensus cache and its error state.
func (s *Store) ObservatorySnapshot(ctx context.Context) (observatory.Projection, error) {
	var p observatory.Projection
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	var height string
	if err := tx.QueryRowContext(ctx, `SELECT
		(SELECT value FROM meta WHERE key='tip'),
		(SELECT value FROM meta WHERE key='height')`).Scan(&p.Tip, &height); err != nil {
		return p, err
	}
	h, err := strconv.ParseUint(height, 10, 32)
	if err != nil {
		return p, err
	}
	p.Height = uint32(h)
	genesis := proto.Genesis()
	genesisID := genesis.ID()
	if decoded, err := hex.DecodeString(p.Tip); err != nil || len(decoded) != 32 || (p.Height == 0 && p.Tip != hex.EncodeToString(genesisID[:])) {
		return p, errors.New("invalid committed Observatory tip")
	}
	rows, err := scanShares(tx.QueryContext(ctx, `SELECT `+shareCols+` FROM shares
		WHERE on_main AND height>0 ORDER BY height DESC LIMIT $1`, observatory.Window))
	if err != nil {
		return p, err
	}
	p.Proofs = make([]observatory.Proof, 0, len(rows))
	for _, row := range rows {
		p.Proofs = append(p.Proofs, observatory.Proof{ID: hex.EncodeToString(row.ID),
			Prev: hex.EncodeToString(row.Prev), Miner: hex.EncodeToString(row.Miner),
			Height: uint32(row.Height), Time: uint64(row.Time.Unix()), Bits: uint16(row.Bits),
			Tuple: row.TLen, Block: row.IsBlock, Claims: row.NSci})
	}
	if len(p.Proofs) != min(int(p.Height), observatory.Window) {
		return p, errors.New("recent committed proof window unavailable")
	}
	prev := p.Tip
	for i, proof := range p.Proofs {
		if proof.ID != prev || proof.Height != p.Height-uint32(i) {
			return p, errors.New("recent rows do not match the committed tip")
		}
		prev = proof.Prev
	}
	return p, tx.Commit()
}
