// free signals: https://194-242-56-10.sslip.io/m/gh
package indexer

import "github.com/craigderington/constella/explorer/internal/observatory"

// Observe is attached after startup recovery, before Run. Historical startup
// never produces a stream of new discoveries or speculative accounting.
func (x *Indexer) Observe(h *observatory.Hub) {
	x.observatory = h
	x.observeCommit()
	x.observeStatus()
}

func (x *Indexer) observeStatus() {
	if x.observatory == nil {
		return
	}
	mode := "catching_up"
	if x.observerCaughtUp {
		mode = "live"
	}
	x.observatory.Status(x.peer != nil && x.peer.Connected(), mode)
}

func (x *Indexer) observeCommit() {
	if x.observatory != nil {
		x.observatory.Refresh(!x.observerCaughtUp)
	}
}
