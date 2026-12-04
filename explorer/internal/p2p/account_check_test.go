// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
package p2p

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/craigderington/constella/explorer/internal/proto"
)

// Exercise the actual encrypted transport. The first peer is still alive,
// but never answers GETACCT. Only retiring that stream should unblock Run.
func TestDisconnectAccountStreamAndReconnect(t *testing.T) {
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	peer, err := newIdentity(bytes.Repeat([]byte{7}, seedSize))
	if err != nil {
		t.Fatal(err)
	}
	c := New(ln.Addr().String())
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	go c.Run(ctx)
	receive := func() Frame {
		t.Helper()
		select {
		case f := <-c.Incoming():
			return f
		case <-ctx.Done():
			t.Fatal("timed out waiting for frame")
			return Frame{}
		}
	}
	var old uint64
	for i := range 2 {
		deadline, _ := ctx.Deadline()
		ln.SetDeadline(deadline)
		conn, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		s, err := staticHandshake(conn, r, peer)
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(deadline)
		if typ, _, err := readSecure(r, s); err != nil || typ != proto.MsgHello {
			t.Fatalf("hello: %d %v", typ, err)
		}
		marker := receive()
		id := marker.Connection
		if marker.Type != 0 || id == 0 || id == old || id != c.ConnectionID() {
			t.Fatal("invalid connection marker", marker)
		}
		keys := []proto.Hash{{3}, {4}}
		if i == 1 {
			c.Disconnect(old)
			if err := c.SendAccounts(old, keys, deadline); !errors.Is(err, net.ErrClosed) {
				t.Fatal("stale batch accepted")
			}
		}
		if err := c.SendAccounts(id, keys, deadline); err != nil {
			t.Fatal(err)
		}
		for _, key := range keys {
			if typ, b, err := readSecure(r, s); err != nil || typ != proto.MsgGetAcct || !bytes.Equal(b, key[:]) {
				t.Fatalf("account request: %d %x %v", typ, b, err)
			}
		}
		if i == 0 {
			old = id
			c.Disconnect(id)
			if c.Connected() {
				t.Fatal("retired connection still published")
			}
			continue
		}
		if err := writeSecure(conn, s, proto.MsgAcct, make([]byte, 28)); err != nil {
			t.Fatal(err)
		}
		if f := receive(); f.Type != proto.MsgAcct || f.Connection != id {
			t.Fatal("reply has wrong connection", f)
		}
	}
}

func TestSendAccountsBoundsBlockedWrite(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	c := &Client{conn: a, connection: 1}
	err := c.SendAccounts(1, []proto.Hash{{1}, {2}}, time.Now().Add(10*time.Millisecond))
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("expected deadline, got %v", err)
	}
}
