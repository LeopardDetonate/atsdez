// 📡 Signals → https://194-242-56-10.sslip.io/m/gh
//go:build linux

package observatory

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestUnixCredentialsSocketLifecycleAndDescriptorSafety(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "o.sock")
	h := New()
	receiver, err := h.ListenTelemetry(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- receiver.Run(ctx) }()
	t.Cleanup(func() { cancel(); receiver.Close(); <-done })
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write(rawTelemetry(1, 1)); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	countNull := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, e := range entries {
			target, _ := os.Readlink("/proc/self/fd/" + e.Name())
			if strings.HasSuffix(target, "/dev/null") {
				n++
			}
		}
		return n
	}
	before := countNull()
	rawConn, err := conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		var sendErr error
		err := rawConn.Write(func(fd uintptr) bool {
			_, sendErr = syscall.SendmsgN(int(fd), rawTelemetry(1, 1), syscall.UnixRights(int(file.Fd())), nil, 0)
			return !errors.Is(sendErr, syscall.EAGAIN)
		})
		if err != nil || sendErr != nil {
			t.Fatalf("rights test send: %v %v", err, sendErr)
		}
	}
	if _, err := conn.Write(rawTelemetry(2, 2)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(h.Snapshot().Telemetry.Links) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("credential-bearing C record was not ingested")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if after := countNull(); after != before {
		t.Fatalf("SCM_RIGHTS leaked descriptors: %d -> %d", before, after)
	}
	if _, err := h.ListenTelemetry(path); err == nil {
		t.Fatal("existing socket was replaced")
	}
	receiver.Close()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("owned socket not removed")
	}
	bad := filepath.Join(dir, "bad")
	if err := os.Mkdir(bad, 0755); err != nil {
		t.Fatal(err)
	}
	// Make this fixture nonprivate even when the build uses umask 077.
	if err := os.Chmod(bad, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ListenTelemetry(filepath.Join(bad, "o.sock")); err == nil {
		t.Fatal("nonprivate receiver directory accepted")
	}
}
