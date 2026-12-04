// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
package indexer

import (
	"context"
	"database/sql"
	"encoding/binary"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/p2p"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/store"
)

type checkPeer struct {
	id                   uint64
	frames               chan p2p.Frame
	batches, disconnects int
	writeErr             error
}

func (p *checkPeer) Incoming() <-chan p2p.Frame { return p.frames }
func (p *checkPeer) Connected() bool            { return p.id != 0 }
func (p *checkPeer) ConnectionID() uint64       { return p.id }
func (p *checkPeer) Send(byte, []byte) error    { return nil }
func (p *checkPeer) SendAccounts(id uint64, a []proto.Hash, due time.Time) error {
	if id != p.id || len(a) == 0 || !due.After(time.Now()) {
		return net.ErrClosed
	}
	p.batches++
	return p.writeErr
}
func (p *checkPeer) Disconnect(id uint64) {
	if p.id == id {
		p.disconnects++
		p.id = 0
	}
}

func checkFixture(s *store.Store) (*Indexer, *checkPeer) {
	p := &checkPeer{id: 1, frames: make(chan p2p.Frame, 16)}
	x := New(s, nil)
	x.peer = p
	x.connection = 1
	x.chain.Tip = &consensus.Node{Height: 42, ID: proto.Hash{9}}
	x.ledger = &consensus.Ledger{Accounts: make(map[proto.Hash]*consensus.Account)}
	for i := range 6 {
		a := proto.Hash{byte(i)}
		x.ledger.Accounts[a] = &consensus.Account{Addr: a, Balance: uint64(i + 1), Nonce: uint64(i)}
	}
	return x, p
}

func acctFrame(id uint64, i int) p2p.Frame {
	b := make([]byte, 28)
	binary.LittleEndian.PutUint64(b, uint64(i+1))
	binary.LittleEndian.PutUint64(b[8:], uint64(i))
	binary.LittleEndian.PutUint32(b[24:], 42)
	return p2p.Frame{Type: proto.MsgAcct, Connection: id, Payload: b}
}

func TestCheckRunTimeoutAndAutomaticRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Keep the real Run loop and timers. No SQL I/O inside the fake clock.
		db, err := sql.Open("postgres", "")
		if err != nil {
			t.Fatal(err)
		}
		db.Close()
		x, p := checkFixture(&store.Store{DB: db})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go x.Run(ctx)
		synctest.Wait()
		advance := func(d time.Duration) { time.Sleep(d); synctest.Wait() }
		advance(20 * time.Second)
		if p.batches != 1 || len(x.pending) != 6 {
			t.Fatal("missing initial batch")
		}
		for i := range 5 {
			p.frames <- acctFrame(1, i)
		}
		advance(9 * time.Second)
		if x.checkOK != 5 || len(x.pending) != 1 || !p.Connected() {
			t.Fatal("early timeout")
		}
		// Liveness traffic must not renew the account deadline.
		p.frames <- p2p.Frame{Type: proto.MsgHello, Connection: 1, Payload: x.chain.Tip.ID[:]}
		advance(time.Second)
		if p.disconnects != 1 || len(x.pending) != 0 || x.checkTimeout != nil || x.observerCaughtUp {
			t.Fatal("missing reply did not retire stream")
		}
		p.id = 2
		p.frames <- p2p.Frame{Connection: 2}
		advance(10 * time.Second)
		if p.batches != 2 || len(x.pending) != 6 {
			t.Fatal("next tick did not retry")
		}
		p.frames <- acctFrame(1, 5)
		synctest.Wait()
		if len(x.pending) != 6 || len(x.checkBad) > 0 {
			t.Fatal("old reply shifted new batch")
		}
		for i := range 6 {
			p.frames <- acctFrame(2, i)
		}
		advance(11 * time.Second)
		if x.checkOK != 6 || len(x.pending) != 0 || x.checkTimeout != nil || p.disconnects != 1 {
			t.Fatal("retry or timer cancellation failed")
		}
	})
}

func TestAccountCheckAbortsAndReconnectRaces(t *testing.T) {
	for _, kind := range []string{"write", "malformed", "deadline", "replaced", "genesis"} {
		t.Run(kind, func(t *testing.T) {
			x, p := checkFixture(nil)
			if kind == "write" {
				p.writeErr = net.ErrClosed
			}
			if kind == "genesis" {
				x.chain.Tip = x.chain.Genesis
				x.ledger = consensus.Build([]*consensus.Node{x.chain.Genesis})
				x.observerCaughtUp = true
			}
			x.startCheck()
			switch kind {
			case "malformed":
				x.accountFrame(t.Context(), p2p.Frame{Connection: 1, Payload: []byte{1}})
			case "deadline", "genesis":
				if kind == "genesis" && len(x.pending) != 1 {
					t.Fatal("no genesis probe")
				}
				x.checkDeadline = time.Now()
				x.accountFrame(t.Context(), acctFrame(1, 0))
			case "replaced":
				p.id = 2
				x.accountFrame(t.Context(), acctFrame(1, 0))
				if len(x.pending) != 6 {
					t.Fatal("queued old reply was consumed after drop")
				}
				x.abortCheck("timeout")
				x.startCheck()
				if p.id != 2 || p.batches != 1 || p.disconnects != 0 {
					t.Fatal("closed replacement or ran before connection marker")
				}
				return
			}
			if p.Connected() || p.disconnects != 1 || x.checkTimeout != nil || len(x.pending) != 0 {
				t.Fatal("unsafe stream reused")
			}
		})
	}
}

func TestAccountCheckSQLRetryAndRealMismatch(t *testing.T) {
	s := indexerMemoryStore(t)
	x, p := checkFixture(s)
	ctx := t.Context()
	if err := s.SetMeta(ctx, map[string]string{"check": "pending", "check_count": "0"}); err != nil {
		t.Fatal(err)
	}
	x.startCheck()
	for i := range 6 {
		if i != 2 {
			x.accountFrame(ctx, acctFrame(1, i))
		}
	}
	x.abortCheck("timeout")
	read := func() map[string]string {
		st, err := s.Stats(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return st.Meta
	}
	if m := read(); m["check"] != "pending" || m["check_count"] != "0" {
		t.Fatal("partial batch published", m)
	}
	x.connection, p.id = 2, 2
	x.startCheck()
	x.accountFrame(ctx, acctFrame(1, 2))
	for i := range 6 {
		x.accountFrame(ctx, acctFrame(2, i))
	}
	if m := read(); m["check"] != "ok" || m["check_count"] != "6" || m["check_total"] != "6" || m["check_height"] != "42" || m["check_at"] == "" {
		t.Fatal(m)
	}
	x.startCheck()
	for i := range 6 {
		f := acctFrame(2, i)
		if i == 3 {
			f.Payload[8]++
		}
		x.accountFrame(ctx, f)
	}
	if m := read(); !strings.HasPrefix(m["check"], "mismatch: 1 accounts") {
		t.Fatal(m)
	}
}

func TestRotatingCheckRetriesSamePageUntilPublished(t *testing.T) {
	s := indexerMemoryStore(t)
	x, p := checkFixture(s)
	for i := 6; i < 68; i++ {
		a := proto.Hash{byte(i)}
		x.ledger.Accounts[a] = &consensus.Account{Addr: a, Balance: uint64(i + 1), Nonce: uint64(i)}
	}
	x.startCheck()
	if len(x.pending) != 64 {
		t.Fatal("wrong sample size")
	}
	x.abortCheck("timeout")
	x.connection, p.id = 2, 2
	x.startCheck()
	if x.pending[0][0] != 0 {
		t.Fatal("skipped unfinished sample")
	}
	for i := range 64 {
		x.accountFrame(t.Context(), acctFrame(2, i))
	}
	st, err := s.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.Meta["check"] != "sample" || st.Meta["check_count"] != "64" || st.Meta["check_total"] != "68" {
		t.Fatal(st.Meta)
	}
	x.startCheck()
	if x.pending[0][0] != 64 {
		t.Fatal("did not rotate after completed sample")
	}
}
