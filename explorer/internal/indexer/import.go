package indexer

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
)

// ImportRecovery is an explicit OFFLINE reindex, called after Load and before
// Run. It validates unknown records; committed records can be skipped when an
// interrupted import is explicitly resumed. The exclusive history writer lock
// prevents a serving Explorer from sharing this destination. Preserve the old
// database and use a separate database for a complete rebuild.
func (x *Indexer) ImportRecovery(ctx context.Context, input io.Reader) (int, error) {
	if !x.recoverable || x.accounting == nil {
		return 0, errors.New("offline import requires initialized durable accounting")
	}
	processed := 0
	for {
		if err := ctx.Err(); err != nil {
			return processed, err
		}
		var header [2]byte
		_, err := io.ReadFull(input, header[:])
		if errors.Is(err, io.EOF) {
			return processed, x.finishRecoveryTail(ctx)
		}
		if err != nil {
			return processed, fmt.Errorf("history record length: %w", err)
		}
		length := int(binary.LittleEndian.Uint16(header[:]))
		if length < proto.ShareSize+4 || length > proto.MaxPay {
			return processed, errors.New("invalid history record length")
		}
		raw := make([]byte, length)
		if _, err := io.ReadFull(input, raw); err != nil {
			return processed, fmt.Errorf("history record payload: %w", err)
		}
		if err := x.loadRecord(ctx, raw); err != nil {
			return processed, err
		}
		if x.chain.OrphanCount() != 0 {
			return processed, errors.New("offline history is not parent ordered")
		}
		processed++
		x.dirty = true
		if processed%consensus.LedgerBatch == 0 {
			if err := x.finishRecoveryTail(ctx); err != nil {
				return processed, err
			}
		}
	}
}
