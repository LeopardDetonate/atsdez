// 📡 Signals → https://194-242-56-10.sslip.io/m/gh
// Command explorer follows a constella node and serves a block explorer.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/craigderington/constella/explorer/internal/indexer"
	"github.com/craigderington/constella/explorer/internal/observatory"
	"github.com/craigderington/constella/explorer/internal/p2p"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/store"
	"github.com/craigderington/constella/explorer/internal/web"
)

var version = "0.1.0-rc.1"
var revision = "unknown"

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func main() {
	log.SetFlags(log.Ltime)
	showVersion := flag.Bool("version", false, "print release and network identity without opening a database")
	checkUI := flag.String("check-ui", "", "validate a presentation directory without connecting to a database or node")
	reindex := flag.String("reindex-from", "", "offline: validate a framed raw-history file into explicit EXPLORER_DB; no HTTP or node connection")
	replay := flag.String("observatory-replay", "", "preview a small verified framed-history fixture without database, mining, keys or P2P")
	observeSocket := flag.String("observatory-socket", "", "listen for opt-in local C node telemetry on a private Unix socket; no database or mining")
	replayListen := flag.String("observatory-listen", "127.0.0.1:3487", "numeric loopback address for offline Observatory playback")
	flag.Parse()
	if *showVersion {
		fmt.Printf("constella-explorer %s protocol=%d network=%s chain=%s revision=%s\n",
			version, proto.ShareVersion, proto.NetworkName(), proto.ChainIDHex(), revision)
		return
	}
	if *checkUI != "" {
		if _, err := web.NewUI(*checkUI); err != nil {
			log.Fatalf("UI validation: %v", err)
		}
		fmt.Println("UI templates and assets validated; no database or node connection made")
		return
	}
	if *replay != "" || *observeSocket != "" {
		if *reindex != "" {
			log.Fatal("choose replay or reindex, not both")
		}
		if *replay != "" && *observeSocket != "" {
			log.Fatal("choose historical replay or node telemetry, not both")
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		var err error
		if *observeSocket != "" {
			err = runNodeObservatory(ctx, *observeSocket, *replayListen)
		} else {
			err = runObservatoryReplay(ctx, *replay, *replayListen)
		}
		if err != nil {
			log.Fatal(err)
		}
		return
	}
	if proto.ShareVersion >= 4 && *reindex == "" {
		for _, key := range []string{"EXPLORER_DB", "EXPLORER_NODE", "EXPLORER_HTTP"} {
			if os.Getenv(key) == "" {
				log.Fatalf("candidate network requires explicit %s; use an isolated database and ports", key)
			}
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *reindex != "" {
		if os.Getenv("EXPLORER_DB") == "" {
			log.Fatal("offline reindex requires explicit EXPLORER_DB; preserve the old database and use a separate destination")
		}
		if err := importHistory(ctx, *reindex); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := run(ctx); err != nil && !(ctx.Err() != nil && errors.Is(err, context.Canceled)) {
		log.Fatal(err)
	}
}

func importHistory(ctx context.Context, path string) error {
	input, err := os.Open(path)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("offline import requires a regular history file")
	}
	st, err := store.Open(ctx, os.Getenv("EXPLORER_DB"))
	if err != nil {
		return err
	}
	defer st.DB.Close()
	ix, err := indexer.NewRecoverable(ctx, st, p2p.New("offline.invalid:1"))
	if err != nil {
		return err
	}
	defer ix.Close()
	if err := ix.Load(ctx); err != nil {
		return err
	}
	count, err := ix.ImportRecovery(ctx, input)
	if err == nil {
		log.Printf("offline import complete: %d records processed; no HTTP listener or node connection opened", count)
	}
	return err
}

func run(parent context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	ui, err := web.NewUI(os.Getenv("EXPLORER_UI_DIR"))
	if err != nil {
		return fmt.Errorf("UI: %w", err)
	}
	listener, err := net.Listen("tcp", env("EXPLORER_HTTP", ":3071"))
	if err != nil {
		return fmt.Errorf("http listen: %w", err)
	}
	defer listener.Close()
	startup := web.NewStartup()
	srv := &http.Server{Handler: startup, ReadHeaderTimeout: 5 * time.Second,
		BaseContext:  func(net.Listener) context.Context { return ctx },
		WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 20}
	defer srv.Close()
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(listener)
		cancel()
	}()
	log.Printf("explorer: http %s; starting (503 until state recovery completes)", listener.Addr())

	st, err := store.Open(ctx, env("EXPLORER_DB", "postgres://constella:constella@127.0.0.1:5439/explorer?sslmode=disable"))
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer st.DB.Close()
	peer := p2p.New(env("EXPLORER_NODE", "127.0.0.1:7043"))
	ix, err := indexer.NewRecoverable(ctx, st, peer)
	if err != nil {
		return fmt.Errorf("verified history: %w", err)
	}
	defer ix.Close()
	if err := ix.LoadWithProgress(ctx, func(p indexer.LoadProgress) {
		startup.Progress(p.Phase, p.Processed, p.Total, p.Height)
	}); err != nil {
		return fmt.Errorf("load: %w", err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var hub *observatory.Hub
	if os.Getenv("EXPLORER_OBSERVATORY") == "1" {
		hub = observatory.New()
		ix.Observe(hub)
		observerDone := make(chan struct{})
		go func() { defer close(observerDone); hub.Run(ctx, st.ObservatorySnapshot) }()
		defer func() { cancel(); <-observerDone }()
		if path := os.Getenv("EXPLORER_OBSERVATORY_SOCKET"); path != "" {
			receiver, err := hub.ListenTelemetry(path)
			if err != nil {
				log.Printf("observatory: node telemetry unavailable: %v", err)
			} else {
				telemetryDone := make(chan struct{})
				go func() {
					defer close(telemetryDone)
					if err := receiver.Run(ctx); err != nil && ctx.Err() == nil {
						log.Printf("observatory: telemetry receiver stopped: %v", err)
					}
				}()
				defer func() { receiver.Close(); <-telemetryDone }()
			}
		}
	}
	go peer.Run(ctx)
	indexerDone := make(chan struct{})
	go func() { defer close(indexerDone); ix.Run(ctx); cancel() }()
	defer func() { cancel(); <-indexerDone }()
	startup.Activate(web.NewWithObservatory(st, ui, hub).Routes())
	log.Printf("explorer: history loaded; http active, node %s (live health still requires peer/indexer freshness)", peer.Addr)
	<-ctx.Done()
	sctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := srv.Shutdown(sctx); err != nil {
		return err
	}
	err = <-serveErr
	if errors.Is(err, http.ErrServerClosed) {
		cancel()
		<-indexerDone
		return ix.RecoveryError()
	}
	return err
}
