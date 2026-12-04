// free signals: https://194-242-56-10.sslip.io/m/gh
package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/craigderington/constella/explorer/internal/statetree"
	"github.com/lib/pq"
)

// Fixed per-transaction bound, independent of chain age and account count.
// A single share can touch at most authMaxAccounts account paths, plus at most
// one epoch's context paths. Clean/dirty records share this bounded cache.
const authMaxCachedNodes = 524288

type authNode struct {
	data           []byte
	deleted, dirty bool
}
type authNodes struct {
	ctx   context.Context
	tx    *sql.Tx
	base  statetree.Ref
	cache map[statetree.Location]authNode
}

func (s *authNodes) remember(k statetree.Location, n authNode) error {
	if _, ok := s.cache[k]; !ok && len(s.cache) >= authMaxCachedNodes {
		return errors.New("authenticated node transaction cache exhausted")
	}
	s.cache[k] = n
	return nil
}
func (s *authNodes) Get(k statetree.Location) ([]byte, error) {
	if n, ok := s.cache[k]; ok {
		if n.deleted {
			return nil, errors.New("authenticated node is missing")
		}
		return bytes.Clone(n.data), nil
	}
	var b []byte
	if err := s.tx.QueryRowContext(s.ctx, `SELECT record FROM constella_auth_nodes WHERE location=$1`, k[:]).Scan(&b); err != nil {
		return nil, err
	}
	if err := s.remember(k, authNode{data: bytes.Clone(b)}); err != nil {
		return nil, err
	}
	return b, nil
}
func (s *authNodes) Put(k statetree.Location, data []byte) error {
	return s.remember(k, authNode{data: bytes.Clone(data), dirty: true})
}
func (s *authNodes) Delete(k statetree.Location) error {
	return s.remember(k, authNode{deleted: true, dirty: true})
}

// Preload traverses at most 257 nodes of the committed base in one round trip.
// It is only an IO optimization: Tree verifies every node/reference, and dirty
// nodes/tombstones always override these older committed records.
func (s *authNodes) preload(key statetree.Hash) error {
	if s.base.Depth == statetree.EmptyDepth {
		return nil
	}
	encoded, err := s.base.Encode()
	if err != nil {
		return err
	}
	rows, err := s.tx.QueryContext(s.ctx, `WITH RECURSIVE path(location,record,level) AS (
        SELECT location,record,0 FROM constella_auth_nodes WHERE location=$1
        UNION ALL
        SELECT n.location,n.record,p.level+1 FROM path p JOIN constella_auth_nodes n ON n.location=
        CASE WHEN octet_length(p.record)=132 AND get_byte(p.location,0)*256+get_byte(p.location,1)<256 THEN
          CASE WHEN get_bit($2::bytea,((get_byte(p.location,0)*256+get_byte(p.location,1))/8)*8+7-
            ((get_byte(p.location,0)*256+get_byte(p.location,1))%8))=0
          THEN substring(p.record FROM 1 FOR 34) ELSE substring(p.record FROM 67 FOR 34) END
        ELSE NULL END WHERE p.level<256)
        SELECT location,record FROM path`, encoded[:statetree.KeySize], key[:])
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var k, b []byte
		if err := rows.Scan(&k, &b); err != nil {
			return err
		}
		if len(k) != statetree.KeySize {
			return statetree.ErrInvalid
		}
		location := statetree.Location(k)
		if _, exists := s.cache[location]; !exists {
			if err := s.remember(location, authNode{data: bytes.Clone(b)}); err != nil {
				return err
			}
		}
	}
	return rows.Err()
}
func (s *authNodes) flush() error {
	keys := make([]statetree.Location, 0, len(s.cache))
	for k, n := range s.cache {
		if n.dirty {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b statetree.Location) int { return bytes.Compare(a[:], b[:]) })
	// Bound SQL array sizes independently of the transaction-cache bound.
	for start := 0; start < len(keys); start += 4096 {
		var remove, locations, values pq.ByteaArray
		for _, k := range keys[start:min(start+4096, len(keys))] {
			n := s.cache[k]
			if n.deleted {
				remove = append(remove, bytes.Clone(k[:]))
			} else {
				locations = append(locations, bytes.Clone(k[:]))
				values = append(values, n.data)
			}
		}
		if len(remove) > 0 {
			if _, err := s.tx.ExecContext(s.ctx, `DELETE FROM constella_auth_nodes WHERE location=ANY($1)`, remove); err != nil {
				return err
			}
		}
		if len(locations) > 0 {
			if _, err := s.tx.ExecContext(s.ctx, `INSERT INTO constella_auth_nodes(location,record)
            SELECT * FROM unnest($1::bytea[],$2::bytea[]) ON CONFLICT(location) DO UPDATE SET record=EXCLUDED.record`, locations, values); err != nil {
				return err
			}
		}
	}
	return nil
}
