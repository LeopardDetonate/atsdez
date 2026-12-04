package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/craigderington/constella/explorer/internal/observatory"
	"github.com/craigderington/constella/explorer/internal/web"
)

func runObservatoryReplay(parent context.Context, path, address string) error {
	input, err := os.Open(path)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > 16<<20 {
		return errors.New("replay requires a regular fixture of at most 16 MiB")
	}
	messages, err := observatory.ReadReplay(input)
	if err != nil {
		return fmt.Errorf("fixture: %w", err)
	}
	h := observatory.New()
	return serveLocalObservatory(parent, address, h, func(ctx context.Context) error { return h.Replay(ctx, messages, 1200*time.Millisecond) })
}

func runNodeObservatory(parent context.Context, path, address string) error {
	h := observatory.New()
	receiver, err := h.ListenTelemetry(path)
	if err != nil {
		return err
	}
	defer receiver.Close()
	log.Printf("Observatory node telemetry; waiting for a local instrumented node, no database or mining")
	return serveLocalObservatory(parent, address, h, receiver.Run)
}

func serveLocalObservatory(parent context.Context, address string, h *observatory.Hub, source func(context.Context) error) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil || (host != "127.0.0.1" && host != "::1") {
		return errors.New("local Observatory requires a numeric loopback listen address")
	}
	ui, err := web.NewUI("")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	routes := web.NewWithObservatory(nil, ui, h).Routes()
	// A preview has no database: do not expose normal explorer handlers.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/observatory", http.StatusFound)
			return
		}
		if r.URL.Path == "/observatory" || strings.HasPrefix(r.URL.Path, "/api/observatory/") || strings.HasPrefix(r.URL.Path, "/assets/") {
			routes.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	})
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	defer listener.Close()
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 15 * time.Second,
		IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 20, BaseContext: func(net.Listener) context.Context { return ctx }}
	defer srv.Close()
	done := make(chan error, 1)
	go func() { err := source(ctx); done <- err; cancel() }()
	context.AfterFunc(ctx, func() { _ = srv.Close() })
	log.Printf("Observatory: http://%s/observatory; local observer only", listener.Addr())
	serveErr := srv.Serve(listener)
	cancel()
	sourceErr := <-done
	if !errors.Is(serveErr, http.ErrServerClosed) {
		return serveErr
	}
	if sourceErr != nil && !errors.Is(sourceErr, context.Canceled) {
		return sourceErr
	}
	return nil
}
