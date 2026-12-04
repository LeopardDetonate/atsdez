// free signals: https://194-242-56-10.sslip.io/m/gh
package observatory

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
)

// ReadReplay validates an explicitly supplied small offline fixture before a
// preview listener opens. Its in-memory limit is not a chain capacity claim.
func ReadReplay(r io.Reader) ([]*proto.Msg, error) {
	c := consensus.NewChain()
	var messages []*proto.Msg
	r = io.LimitReader(r, 16<<20)
	for {
		var length [2]byte
		_, err := io.ReadFull(r, length[:])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		n := int(binary.LittleEndian.Uint16(length[:]))
		if n > proto.MaxPay || n < proto.ShareSize || len(messages) >= 4096 {
			return nil, errors.New("replay fixture exceeds record limits")
		}
		raw := make([]byte, n)
		if _, err := io.ReadFull(r, raw); err != nil {
			return nil, err
		}
		m, err := proto.ParseMsg(raw)
		if err != nil {
			return nil, err
		}
		if _, missing, err := c.AddAt(m, 0); err != nil || missing != nil {
			return nil, fmt.Errorf("replay proof rejected or missing parent: %w", errors.Join(err, errors.New("fixture must be valid and parent ordered")))
		}
		messages = append(messages, m)
	}
	if len(messages) == 0 {
		return nil, errors.New("replay fixture contains no proofs")
	}
	return messages, nil
}

// Replay is historical playback only: no SQL accounting, payments, keys, P2P
// connections or mining. All inputs were independently validated by ReadReplay.
func (h *Hub) Replay(ctx context.Context, messages []*proto.Msg, interval time.Duration) error {
	c := consensus.NewChain()
	h.Status(false, "replay")
	h.Commit(hex.EncodeToString(c.Tip.ID[:]), 0, nil, true)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for _, m := range messages {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		if _, missing, err := c.AddAt(m, 0); err != nil || missing != nil {
			return errors.Join(err, errors.New("replay chain rejected input"))
		}
		proofs, err := Project(c.Tip)
		if err != nil {
			return err
		}
		h.Commit(hex.EncodeToString(c.Tip.ID[:]), c.Tip.Height, proofs, true)
		h.Status(false, "replay")
	}
	h.Status(false, "replay-complete")
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			h.Status(false, "replay-complete")
		}
	}
}
