//go:build linux

package observatory

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

type TelemetryReceiver struct {
	conn *net.UnixConn
	hub  *Hub
	path string
	info os.FileInfo
	once sync.Once
}

// ListenTelemetry admits only datagrams from this Unix UID. Operators must
// use a private owned directory and explicitly opt into public peer identities.
func (h *Hub) ListenTelemetry(path string) (*TelemetryReceiver, error) {
	if !filepath.IsAbs(path) || len(path) >= 108 {
		return nil, errors.New("telemetry requires an absolute Unix socket path shorter than 108 bytes")
	}
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	stat, ok := dir.Sys().(*syscall.Stat_t)
	if !ok || !dir.IsDir() || dir.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Geteuid()) {
		return nil, errors.New("telemetry directory must be private and owned by the current user")
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("telemetry socket path already exists; stop its owner or choose a new path")
	}
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		return nil, err
	}
	r := &TelemetryReceiver{conn: conn, hub: h, path: path}
	cleanup := true
	defer func() {
		if cleanup {
			conn.Close()
			os.Remove(path)
		}
	}()
	if err := os.Chmod(path, 0600); err != nil {
		return nil, err
	}
	r.info, err = os.Lstat(path)
	if err != nil {
		return nil, err
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}
	var optionErr error
	if err := raw.Control(func(fd uintptr) {
		optionErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_PASSCRED, 1)
	}); err != nil {
		return nil, err
	}
	if optionErr != nil {
		return nil, optionErr
	}
	if err := conn.SetReadBuffer(256 * TelemetrySize); err != nil {
		return nil, err
	}
	h.enableTelemetry()
	cleanup = false
	return r, nil
}

func (r *TelemetryReceiver) Close() {
	r.once.Do(func() {
		r.conn.Close()
		if current, err := os.Lstat(r.path); err == nil && os.SameFile(current, r.info) {
			_ = os.Remove(r.path)
		}
	})
}

func (r *TelemetryReceiver) Run(ctx context.Context) error {
	stop := context.AfterFunc(ctx, func() { r.Close() })
	defer stop()
	var data [TelemetrySize + 1]byte
	oob := make([]byte, syscall.CmsgSpace(syscall.SizeofUcred))
	nextFlush := time.Now()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := r.conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
			return err
		}
		n, on, flags, _, err := r.conn.ReadMsgUnix(data[:], oob)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if timeout, ok := errors.AsType[net.Error](err); !ok || !timeout.Timeout() {
				return err
			}
		} else {
			messages, e := syscall.ParseSocketControlMessage(oob[:on])
			bad := e != nil || flags&(syscall.MSG_TRUNC|syscall.MSG_CTRUNC) != 0
			// Unexpected SCM_RIGHTS must be closed even on a truncated message.
			for _, message := range messages {
				if message.Header.Type == syscall.SCM_RIGHTS {
					fds, _ := syscall.ParseUnixRights(&message)
					for _, fd := range fds {
						_ = syscall.Close(fd)
					}
					bad = true
				}
			}
			if !bad {
				handled := false
				for _, message := range messages {
					credentials, e := syscall.ParseUnixCredentials(&message)
					if e != nil || credentials.Uid != uint32(os.Geteuid()) {
						continue
					}
					record, e := DecodeTelemetry(data[:n])
					handled = true
					if e == nil {
						r.hub.acceptTelemetry(record, credentials.Pid, time.Now().UTC())
					} else {
						r.hub.rejectTelemetry()
					}
					break
				}
				if !handled {
					r.hub.rejectTelemetry()
				}
			} else {
				r.hub.rejectTelemetry()
			}
		}
		if time.Now().After(nextFlush) {
			r.hub.flushTelemetry()
			nextFlush = time.Now().Add(200 * time.Millisecond)
		}
	}
}
