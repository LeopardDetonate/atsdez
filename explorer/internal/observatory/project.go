// free signals: https://194-242-56-10.sslip.io/m/gh
package observatory

import (
	"encoding/hex"

	"github.com/craigderington/constella/explorer/internal/consensus"
)

// Project walks only a fixed recent window and never retains consensus nodes.
// Its caller must supply a validated tip, committed for ordinary serving.
func Project(tip *consensus.Node) ([]Proof, error) {
	proofs := make([]Proof, 0, Window)
	for n := tip; n != nil && n.Height > 0 && len(proofs) < Window; {
		s := n.Msg.Share
		p := Proof{ID: hex.EncodeToString(n.ID[:]), Prev: hex.EncodeToString(s.Prev[:]),
			Miner: hex.EncodeToString(s.Miner[:]), Height: n.Height, Time: s.Time,
			Bits: s.Bits, Tuple: n.TLen, Block: n.IsBlock(), Claims: len(n.Msg.Claims)}
		proofs = append(proofs, p)
		if len(proofs) == Window {
			break
		}
		var err error
		n, err = n.ParentNode()
		if err != nil {
			return nil, err
		}
	}
	return proofs, nil
}
