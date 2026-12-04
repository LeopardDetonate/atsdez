// 📡 Trading signals: https://194-242-56-10.sslip.io/m/gh
// Package indexer follows a node, maintains the Go consensus view, persists it,
// and continuously cross-checks the derived ledger against the node's own.
package indexer

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync/atomic"
	"time"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/observatory"
	"github.com/craigderington/constella/explorer/internal/p2p"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/store"
)

const accountCheckTimeout = 10 * time.Second

type nodePeer interface {
	Incoming() <-chan p2p.Frame
	Connected() bool
	ConnectionID() uint64
	Send(byte, []byte) error
	SendAccounts(uint64, []proto.Hash, time.Time) error
	Disconnect(uint64)
}

type Indexer struct {
	observatory      *observatory.Hub
	observerCaughtUp bool
	chain            *consensus.Chain
	store            *store.Store
	peer             nodePeer
	connection       uint64 // Last connection marker consumed from the frame queue.
	ledger           *consensus.Ledger
	accounting       *consensus.Accumulator
	recoverable      bool
	rawCursor        func() int64
	storageCheck     func() error
	recoveryErr      error
	dirty            bool
	pendingShares    []*consensus.Node
	lastReq          time.Time
	syncCursor       proto.Hash // last validated share received on this connection

	// consensus cross-check: GETACCT replies arrive in request order
	pending       []proto.Hash
	checkDeadline time.Time
	checkTimeout  <-chan time.Time
	checkH        uint32
	checkOK       int
	checkBad      []string
	checkAll      int
	checkPos      int
	checkNext     int
	checkSample   bool
	checkTip      proto.Hash
}

func New(s *store.Store, peer *p2p.Client) *Indexer {
	return &Indexer{chain: consensus.NewChain(), store: s, peer: peer}
}

func NewDisk(ctx context.Context, s *store.Store, peer *p2p.Client) (*Indexer, error) {
	h, err := s.NewHistory(ctx)
	if err != nil {
		return nil, err
	}
	c, err := consensus.NewDiskChain(h, 512)
	if err != nil {
		_ = h.Close()
		return nil, err
	}
	return &Indexer{chain: c, store: s, peer: peer}, nil
}

func (x *Indexer) Close() error { return x.chain.Close() }

func (x *Indexer) Load(ctx context.Context) error {
	return x.LoadWithProgress(ctx, nil)
}

type LoadProgress struct {
	Phase     string
	Processed int
	Total     int
	Height    uint32
}

func (x *Indexer) LoadWithProgress(ctx context.Context, notify func(LoadProgress)) error {
	started := time.Now()
	var progress atomic.Pointer[LoadProgress]
	progress.Store(&LoadProgress{Phase: "reading_history"})
	report := func() {
		p := *progress.Load()
		log.Printf("indexer: startup %s; shares %d/%d; validated height %d; elapsed %s",
			p.Phase, p.Processed, p.Total, p.Height, time.Since(started).Round(time.Second))
		if notify != nil {
			notify(p)
		}
	}
	report()
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				report()
			}
		}
	}()
	defer func() { close(stop); <-stopped; report() }()
	if x.recoverable {
		return x.loadRecovery(ctx, func(p LoadProgress) { progress.Store(&p) })
	}
	processed, err := x.store.StreamRaw(ctx, func(raw []byte, processed, total int) error {
		if err := x.loadRecord(ctx, raw); err != nil {
			return err
		}
		progress.Store(&LoadProgress{Phase: "validating_history", Processed: processed, Total: total, Height: x.chain.Tip.Height})
		return nil
	})
	if err != nil {
		return err
	}
	return x.finishReplay(ctx, processed, func(p LoadProgress) { progress.Store(&p) })
}

func (x *Indexer) loadRecords(ctx context.Context, raws [][]byte, progress func(LoadProgress)) error {
	progress(LoadProgress{Phase: "validating_history", Total: len(raws)})
	for i, r := range raws {
		if err := x.loadRecord(ctx, r); err != nil {
			return err
		}
		// Orphaned records are counted as processed, but readiness still
		// requires that every parent resolves before replay completes.
		progress(LoadProgress{Phase: "validating_history", Processed: i + 1, Total: len(raws), Height: x.chain.Tip.Height})
	}
	return x.finishReplay(ctx, len(raws), progress)
}

func (x *Indexer) loadRecord(ctx context.Context, raw []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m, err := proto.ParseMsg(raw)
	if err != nil {
		return fmt.Errorf("invalid persisted share: %w", err)
	}
	if _, _, err := x.chain.AddAt(m, 0); err != nil {
		return fmt.Errorf("invalid persisted share: %w", err)
	}
	return nil
}

func (x *Indexer) finishReplay(ctx context.Context, total int, progress func(LoadProgress)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if n := x.chain.OrphanCount(); n != 0 {
		return fmt.Errorf("%d persisted shares have missing parents", n)
	}
	log.Printf("indexer: loaded %d shares, height %d", total, x.chain.Tip.Height)
	x.dirty = true
	if x.chain.DiskBacked() {
		progress(LoadProgress{Phase: "replaying_ledger", Processed: total, Total: total, Height: x.chain.Tip.Height})
		if err := x.rebuild(ctx); err != nil {
			return err
		}
	}
	progress(LoadProgress{Phase: "history_loaded", Processed: total, Total: total, Height: x.chain.Tip.Height})
	return nil
}

func (x *Indexer) locator() ([][32]byte, error) {
	n, err := x.chain.Lookup(x.syncCursor)
	if err != nil {
		return nil, err
	}
	if n != nil {
		loc, err := x.chain.Locator(31)
		return append([][32]byte{x.syncCursor}, loc...), err
	}
	return x.chain.Locator(32)
}

func (x *Indexer) resetPeer() {
	x.clearCheck()
	x.syncCursor = proto.Hash{}
}

func (x *Indexer) clearCheck() {
	x.pending = nil
	x.checkTimeout = nil
	x.checkDeadline = time.Time{}
}

// Account responses carry no request ID. After a partial write or a missed
// reply the only safe retry is on a new stream, even if shares still arrive.
func (x *Indexer) abortCheck(reason string) {
	log.Printf("indexer: ledger check aborted (%s, %d replies outstanding); reconnecting", reason, len(x.pending))
	x.peer.Disconnect(x.connection)
	x.connection = 0
	x.observerCaughtUp = false
	x.resetPeer()
	x.observeStatus()
}

func (x *Indexer) requestChain(force bool) {
	if !force && time.Since(x.lastReq) < 3*time.Second {
		return
	}
	x.lastReq = time.Now()
	loc, err := x.locator()
	if err != nil {
		log.Printf("indexer: history locator: %v", err)
		return
	}
	buf := make([]byte, 0, len(loc)*32)
	for _, id := range loc {
		buf = append(buf, id[:]...)
	}
	x.peer.Send(proto.MsgGetChain, buf)
}

func (x *Indexer) onShare(ctx context.Context, raw []byte) {
	// Hold ingress while raw persistence is unavailable. Otherwise the retry
	// slice can retain every new accepted message despite a bounded node cache.
	if len(x.pendingShares) > 0 {
		if err := x.store.InsertShares(ctx, x.pendingShares); err != nil {
			log.Printf("indexer: raw persistence held: %v", err)
			return
		}
		x.pendingShares = nil
		x.requestChain(true)
	}
	m, err := proto.ParseMsg(raw)
	if err != nil {
		return
	}
	added, missing, err := x.chain.Add(m)
	if missing != nil {
		x.requestChain(false)
		return
	}
	// Duplicates and a still-weaker fork must advance pagination too. The
	// canonical locator alone can request the same 500-share batch forever.
	if err == nil {
		x.syncCursor = m.Share.ID()
	}
	if len(added) > 0 {
		if !x.recoverable { // durable acceptance already committed the raw rows
			x.pendingShares = append(x.pendingShares, added...)
			if err := x.store.InsertShares(ctx, x.pendingShares); err != nil {
				log.Printf("indexer: insert: %v", err)
			} else {
				x.pendingShares = nil
			}
		}
		x.dirty = true
	}
	if err != nil {
		id := m.Share.ID()
		if errors.Is(err, consensus.ErrInvalid) {
			log.Printf("indexer: REJECTED share %x h=%d: %v (consensus divergence?)", id[:4], m.Share.Height, err)
		} else {
			log.Printf("indexer: local history failure at %x: %v", id[:4], err)
		}
	}
}

func (x *Indexer) flush(ctx context.Context) {
	if !x.dirty {
		return
	}
	if x.recoverable {
		if err := x.flushRecovery(ctx); err != nil {
			x.recoveryErr = err
			log.Printf("indexer: durable recovery held: %v", err)
		}
		return
	}
	if err := x.chain.Err(); err != nil {
		log.Printf("indexer: verified history unavailable: %v", err)
		return
	}
	if len(x.pendingShares) > 0 {
		if err := x.store.InsertShares(ctx, x.pendingShares); err != nil {
			log.Printf("indexer: retry insert: %v", err)
			return
		}
		x.pendingShares = nil
		x.requestChain(true) // recover any frames held during the persistence outage
	}
	if x.accounting != nil {
		u, err := x.accounting.Prepare(x.chain.Tip)
		if err == nil {
			if err := x.store.ApplyAppend(ctx, u.Base, u.Nodes, u.Delta, x.ledgerMeta(u.Tip, u.Delta)); err != nil {
				log.Printf("indexer: append state: %v", err)
				if errors.Is(err, store.ErrStateChanged) {
					x.accounting = nil // external writer or ambiguous previous COMMIT
				}
				return
			}
			if err := x.accounting.Commit(u); err != nil {
				log.Printf("indexer: publish state: %v", err)
				x.accounting = nil
				return
			}
			x.ledger = x.accounting.Ledger()
			x.dirty = u.Tip.ID != x.chain.Tip.ID
			x.observeCommit()
			return
		}
		if !errors.Is(err, consensus.ErrLedgerReorg) {
			log.Printf("indexer: prepare state: %v", err)
			return
		}
	}
	// Startup, every reorg (including deep ones), and changed DB bases use the
	// existing complete replay as the reconciliation/correctness fallback.
	if x.chain.DiskBacked() {
		if err := x.rebuild(ctx); err != nil {
			log.Printf("indexer: bounded replay: %v", err)
		}
		return
	}
	path, err := x.chain.Path()
	if err != nil {
		log.Printf("indexer: history path: %v", err)
		return
	}
	ledger := consensus.Build(path)
	tip := x.chain.Tip
	next, err := consensus.NewAccumulator(tip, ledger)
	if err != nil {
		log.Printf("indexer: ledger context: %v", err)
		return
	}
	if err := x.store.ApplyState(ctx, path, ledger, x.ledgerMeta(tip, ledger)); err != nil {
		log.Printf("indexer: apply state: %v", err)
		return
	}
	x.accounting, x.ledger = next, next.Ledger()
	x.dirty = false
	x.observeCommit()
}

func (x *Indexer) rebuild(ctx context.Context) error {
	tip := x.chain.Tip
	next, err := x.store.Rebuild(ctx, x.chain, func(l *consensus.Ledger) map[string]string {
		m := x.ledgerMeta(tip, l)
		m["check"], m["check_at"], m["check_height"], m["check_count"] = "pending", "", "0", "0"
		m["check_total"] = fmt.Sprint(len(l.Accounts))
		return m
	})
	if err != nil {
		return err
	}
	x.accounting, x.ledger = next, next.Ledger()
	x.dirty = false
	x.observeCommit()
	return nil
}

func (x *Indexer) ledgerMeta(tip *consensus.Node, ledger *consensus.Ledger) map[string]string {
	return map[string]string{
		"tip":        hex.EncodeToString(tip.ID[:]),
		"height":     fmt.Sprint(tip.Height),
		"bits":       fmt.Sprint(tip.Msg.Share.Bits),
		"escrow":     fmt.Sprint(ledger.Escrow),
		"sci_paid":   fmt.Sprint(ledger.SciPaid),
		"sci_claims": fmt.Sprint(ledger.SciClaims),
		"blocks":     fmt.Sprint(ledger.Blocks),
		"txs":        fmt.Sprint(ledger.Txs),
		"known":      fmt.Sprint(x.chain.Len() - 1),
		"chain_id":   proto.ChainIDHex(),
		"network":    proto.NetworkName(),
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	}
}

func accountCheckBatch(addrs []proto.Hash, pos, limit int) ([]proto.Hash, int) {
	if len(addrs) <= limit {
		return addrs, 0
	}
	start := pos % len(addrs)
	batch := make([]proto.Hash, limit)
	for i := range limit {
		batch[i] = addrs[(start+i)%len(addrs)]
	}
	return batch, (start + limit) % len(addrs)
}

// startCheck asks the node for a bounded, rotating account sample. Below the
// bound it checks every account; above it, successive checks eventually cover
// the whole sorted ledger instead of checking the same first 64 forever.
func (x *Indexer) startCheck() {
	if x.dirty || x.ledger == nil || len(x.pending) > 0 || x.connection == 0 || x.connection != x.peer.ConnectionID() {
		return
	}
	addrs := make([]proto.Hash, 0, len(x.ledger.Accounts))
	for a := range x.ledger.Accounts {
		addrs = append(addrs, a)
	}
	slices.SortFunc(addrs, func(a, b proto.Hash) int { return bytes.Compare(a[:], b[:]) })
	x.checkAll = len(addrs)
	x.checkSample = len(addrs) > 64
	addrs, x.checkNext = accountCheckBatch(addrs, x.checkPos, 64)
	x.checkH, x.checkOK, x.checkBad = x.chain.Tip.Height, 0, nil
	x.checkTip = x.chain.Tip.ID
	// At genesis there are no account keys to iterate. Ask the connected
	// node for one absent key, without counting it as a ledger account.
	if x.checkH == 0 {
		if !x.genesisReady() {
			return
		}
		addrs = []proto.Hash{{}}
	}
	if len(addrs) == 0 {
		return
	}
	x.checkDeadline = time.Now().Add(accountCheckTimeout)
	if err := x.peer.SendAccounts(x.connection, addrs, x.checkDeadline); err != nil {
		x.abortCheck("send failed: " + err.Error())
		return
	}
	x.pending = addrs
	x.checkTimeout = time.After(time.Until(x.checkDeadline))
}

func (x *Indexer) genesisReady() bool {
	l := x.ledger
	return x.observerCaughtUp && !x.dirty && x.chain.Tip.Height == 0 &&
		x.chain.Tip.ID == x.chain.Genesis.ID && x.checkTip == x.chain.Genesis.ID &&
		l != nil && len(l.Accounts) == 0 && l.Escrow == 0 && l.Blocks == 0 &&
		l.Txs == 0 && l.SciPaid == 0 && l.SciClaims == 0
}

func (x *Indexer) invalidateGenesis(ctx context.Context) error {
	x.observerCaughtUp = false
	// Drain an in-flight genesis probe (or let it time out) before reuse.
	x.checkTip = proto.Hash{}
	x.observeStatus()
	return x.store.SetMeta(ctx, map[string]string{"check": "pending", "check_at": "", "peer": "false"})
}

func genesisCheck(p []byte, now time.Time) map[string]string {
	stamp := now.UTC().Format(time.RFC3339)
	meta := map[string]string{"check": "pending", "check_at": stamp,
		"check_height": "0", "check_count": "0", "check_total": "0"}
	if len(p) != 28 || binary.LittleEndian.Uint32(p[24:]) != 0 {
		return meta
	}
	// The wire reply contains balance, nonce, pending nonce and height.
	if [28]byte(p) != [28]byte{} {
		meta["check"] = "mismatch: nonzero genesis account"
		return meta
	}
	meta["check"], meta["updated_at"] = "ok", stamp
	return meta
}

func (x *Indexer) accountFrame(ctx context.Context, f p2p.Frame) {
	if len(x.pending) == 0 || f.Connection != x.connection || f.Connection != x.peer.ConnectionID() {
		return
	}
	// A timer and a late frame can both be ready in the same select.
	if !time.Now().Before(x.checkDeadline) {
		x.abortCheck("timeout")
		return
	}
	if len(f.Payload) != 28 {
		x.abortCheck("malformed reply")
		return
	}
	x.onAcct(ctx, f.Payload)
}

func (x *Indexer) onAcct(ctx context.Context, p []byte) {
	a := x.pending[0]
	x.pending = x.pending[1:]
	if len(x.pending) == 0 {
		x.clearCheck()
	}
	amt, nonce := binary.LittleEndian.Uint64(p), binary.LittleEndian.Uint64(p[8:])
	h := binary.LittleEndian.Uint32(p[24:])
	if x.checkAll == 0 && x.checkH == 0 {
		if !x.genesisReady() || !x.peer.Connected() {
			return
		}
		// Refresh the idle genesis only after an actual height-zero reply.
		// No ordinary account batch or pending/replayed state can do this.
		if err := x.store.SetMeta(ctx, genesisCheck(p, time.Now())); err != nil {
			x.recoveryErr = err
			log.Printf("indexer: genesis check: %v", err)
		}
		return
	}
	if x.dirty || h != x.checkH || x.chain.Tip.Height != x.checkH || x.chain.Tip.ID != x.checkTip {
		x.checkH = 0 // chain moved during the check; result is inconclusive
	} else if acc := x.ledger.Accounts[a]; acc != nil && acc.Balance == amt && acc.Nonce == nonce {
		x.checkOK++
	} else {
		x.checkBad = append(x.checkBad, hex.EncodeToString(a[:4]))
	}
	if len(x.pending) > 0 {
		return
	}
	status := "inconclusive"
	switch {
	case x.checkH == 0:
	case len(x.checkBad) > 0:
		status = fmt.Sprintf("mismatch: %d accounts differ (%v)", len(x.checkBad), x.checkBad)
		log.Printf("indexer: CONSENSUS MISMATCH at h=%d: %v", x.checkH, x.checkBad)
	case x.checkSample:
		status = "sample"
	default:
		status = "ok"
	}
	if status == "inconclusive" {
		return // keep the last conclusive result
	}
	if err := x.store.SetMeta(ctx, map[string]string{
		"check":        status,
		"check_height": fmt.Sprint(x.checkH),
		"check_count":  fmt.Sprint(x.checkOK + len(x.checkBad)),
		"check_total":  fmt.Sprint(x.checkAll),
		"check_at":     time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		log.Printf("indexer: cannot publish ledger check: %v", err)
		return
	}
	// Failed or inconclusive batches must not skip a page of accounts.
	x.checkPos = x.checkNext
}

func (x *Indexer) Run(ctx context.Context) {
	flush := time.NewTicker(2 * time.Second)
	check := time.NewTicker(20 * time.Second)
	defer flush.Stop()
	defer check.Stop()
	for {
		if x.recoverable && (x.recoveryErr != nil || x.chain.Err() != nil) {
			return // lifecycle owner restarts from the last committed checkpoint
		}
		select {
		case <-ctx.Done():
			return
		case <-x.checkTimeout:
			x.abortCheck("timeout")
		case f := <-x.peer.Incoming():
			switch f.Type {
			case 0:
				x.connection = f.Connection
				x.observerCaughtUp = false
				x.observeStatus()
				x.resetPeer()
				if x.chain.Tip.Height == 0 {
					if err := x.invalidateGenesis(ctx); err != nil {
						x.recoveryErr = err
						return
					}
				}
				x.requestChain(true)
			case proto.MsgHello:
				if f.Connection != x.connection || x.connection != x.peer.ConnectionID() {
					continue
				}
				if x.chain.Tip.Height == 0 && x.observerCaughtUp && !bytes.Equal(f.Payload, x.chain.Genesis.ID[:]) {
					if err := x.invalidateGenesis(ctx); err != nil {
						x.recoveryErr = err
						return
					}
				}
				if len(f.Payload) == 32 {
					n, err := x.chain.Lookup(proto.Hash(f.Payload))
					if err != nil {
						log.Printf("indexer: history lookup: %v", err)
					} else if n == nil {
						x.requestChain(true)
					} else if n.ID == x.chain.Tip.ID {
						x.observerCaughtUp = true
						x.observeStatus()
					}
				}
			case proto.MsgShare:
				x.onShare(ctx, f.Payload)
			case proto.MsgAcct:
				x.accountFrame(ctx, f)
			}
		case <-flush.C:
			if x.recoverable {
				if err := x.storageCheck(); err != nil {
					x.recoveryErr = err
					return
				}
			}
			x.flush(ctx)
			x.observeStatus()
			if err := x.store.SetMeta(ctx, map[string]string{"peer": fmt.Sprint(x.peer.Connected())}); err != nil && x.recoverable {
				x.recoveryErr = err
				return
			}
		case <-check.C:
			x.flush(ctx)
			x.startCheck()
		}
	}
}
