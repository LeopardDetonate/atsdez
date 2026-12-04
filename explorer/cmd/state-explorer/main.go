// free signals: https://194-242-56-10.sslip.io/m/gh
// state-explorer is an offline development harness for authenticated SQL state.
// It opens no HTTP/P2P listener, wallet, miner, or existing Explorer schema.
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/craigderington/constella/explorer/internal/consensus"
	"github.com/craigderington/constella/explorer/internal/proto"
	"github.com/craigderington/constella/explorer/internal/store"
	"github.com/lib/pq"
)

type marker struct{ Format, Network, Genesis, SourceSHA256, Socket, Database, User, Schema string }

var identifier = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
var schemaName = regexp.MustCompile(`^constella_state_dev_[0-9a-f]{24}$`)

func main() {
	log.SetFlags(0)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch {
	case len(os.Args) == 4 && os.Args[1] == "init":
		err = initialize(ctx, os.Args[2], os.Args[3])
	case len(os.Args) == 3 && os.Args[1] == "run":
		err = run(ctx, os.Args[2])
	default:
		err = manage(ctx, os.Args[1:])
	}
	if err != nil {
		log.Fatal(err)
	}
}
func private(path string) error {
	clean, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return err
	}
	if resolved != clean {
		return errors.New("development path cannot contain symlinks")
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Getuid()) {
		return errors.New("development directory must be owned by this user with mode 0700")
	}
	return nil
}
func (m marker) dsn() (string, error) {
	// A private local UNIX socket is mandatory. Arbitrary DSNs, service files,
	// hostnames and TCP destinations are deliberately not supported by this tool.
	if !filepath.IsAbs(m.Socket) || filepath.Clean(m.Socket) != m.Socket || !identifier.MatchString(m.Database) ||
		!(m.Database == "state_dev" || len(m.Database) > 19 && m.Database[:19] == "constella_state_dev") || !identifier.MatchString(m.User) || !schemaName.MatchString(m.Schema) {
		return "", errors.New("invalid isolated development database settings")
	}
	if err := private(filepath.Dir(m.Socket)); err != nil {
		return "", fmt.Errorf("private SQL socket parent: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(m.Socket)
	if err != nil || resolved != m.Socket {
		return "", errors.New("SQL socket directory must exist without symlinks")
	}
	q := url.Values{"host": {m.Socket}, "sslmode": {"disable"}, "search_path": {m.Schema}}
	u := url.URL{Scheme: "postgresql", User: url.User(m.User), Path: "/" + m.Database, RawQuery: q.Encode()}
	return u.String(), nil
}
func initialize(ctx context.Context, source, destination string) error {
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	g := proto.Genesis()
	gid := g.ID()
	m := marker{Format: "CONSTELLA-SQL-DEV1", Network: proto.ChainIDHex(), Genesis: hex.EncodeToString(gid[:]),
		Socket: os.Getenv("CONSTELLA_STATE_DEV_SOCKET"), Database: os.Getenv("CONSTELLA_STATE_DEV_DATABASE"), User: os.Getenv("CONSTELLA_STATE_DEV_USER"), Schema: "constella_state_dev_" + hex.EncodeToString(nonce[:])}
	dsn, err := m.dsn()
	if err != nil {
		return err
	}
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("source must be a regular history file")
	}
	from, err := os.Open(source)
	if err != nil {
		return err
	}
	defer from.Close()
	if err := os.Mkdir(destination, 0700); err != nil {
		return err
	}
	if err := private(destination); err != nil {
		return err
	}
	root, err := os.OpenRoot(destination)
	if err != nil {
		return err
	}
	defer root.Close()
	to, err := root.OpenFile("source.history", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(to, hash), from)
	syncErr := to.Sync()
	closeErr := to.Close()
	if err := errors.Join(copyErr, syncErr, closeErr); err != nil {
		return err
	}
	m.SourceSHA256 = hex.EncodeToString(hash.Sum(nil))
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(m.Schema)); err != nil {
		return err
	}
	// No replacement, DROP, migration or pre-existing schema is permitted.
	if err := saveMarker(root, m); err != nil {
		return err
	}
	st, chain, _, err := open(ctx, m)
	if err != nil {
		return err
	}
	defer st.DB.Close()
	defer chain.Close()
	return nil
}
func saveMarker(root *os.Root, m marker) error {
	f, err := root.OpenFile("development.json", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	encodeErr := json.NewEncoder(f).Encode(m)
	syncErr := f.Sync()
	closeErr := f.Close()
	if err := errors.Join(encodeErr, syncErr, closeErr); err != nil {
		return err
	}
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
func open(ctx context.Context, m marker) (*store.Store, *consensus.Chain, *store.AuthenticatedLedger, error) {
	dsn, err := m.dsn()
	if err != nil {
		return nil, nil, nil, err
	}
	st, err := store.Open(ctx, dsn)
	if err != nil {
		return nil, nil, nil, err
	}
	h, err := st.NewDurableHistory(ctx)
	if err != nil {
		st.DB.Close()
		return nil, nil, nil, err
	}
	chain, err := consensus.NewDiskChain(h, 512)
	if err != nil {
		h.Close()
		st.DB.Close()
		return nil, nil, nil, err
	}
	ledger, err := st.OpenAuthenticated(ctx, chain)
	if err != nil {
		chain.Close()
		st.DB.Close()
		return nil, nil, nil, err
	}
	return st, chain, ledger, nil
}
func run(ctx context.Context, path string) error {
	if err := private(path); err != nil {
		return err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range []string{"wallet.key", "node.key", "peers.dat"} {
		if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return errors.New("development directory contains identity files or cannot be inspected")
		}
	}
	info, err := root.Lstat("development.json")
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 8192 {
		return errors.New("invalid development marker")
	}
	f, err := root.Open("development.json")
	if err != nil {
		return err
	}
	var m marker
	d := json.NewDecoder(io.LimitReader(f, 8193))
	d.DisallowUnknownFields()
	err = d.Decode(&m)
	if err == nil {
		if err = d.Decode(new(any)); errors.Is(err, io.EOF) {
			err = nil
		} else if err == nil {
			err = errors.New("trailing marker data")
		}
	}
	f.Close()
	if err != nil {
		return err
	}
	g := proto.Genesis()
	gid := g.ID()
	if m.Format != "CONSTELLA-SQL-DEV1" || m.Network != proto.ChainIDHex() || m.Genesis != hex.EncodeToString(gid[:]) {
		return errors.New("development marker belongs to another protocol/network")
	}
	info, err = root.Lstat("source.history")
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("invalid development source")
	}
	input, err := root.Open("source.history")
	if err != nil {
		return err
	}
	defer input.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, input); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != m.SourceSHA256 {
		return errors.New("pinned development source checksum mismatch")
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return err
	}
	started := time.Now()
	st, chain, ledger, err := open(ctx, m)
	if err != nil {
		return err
	}
	defer st.DB.Close()
	defer chain.Close()
	// Verified history may have committed a share before accounting was killed.
	if err := ledger.Sync(ctx); err != nil {
		return err
	}
	records := 0
	for ctx.Err() == nil {
		var header [2]byte
		_, err := io.ReadFull(input, header[:])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		length := int(binary.LittleEndian.Uint16(header[:]))
		if length < proto.ShareSize+4 || length > 4096 {
			return errors.New("invalid bounded history record length")
		}
		raw := make([]byte, length)
		if _, err := io.ReadFull(input, raw); err != nil {
			return err
		}
		msg, err := proto.ParseMsg(raw)
		if err != nil {
			return err
		}
		added, _, err := chain.AddAt(msg, 0)
		if err != nil {
			return fmt.Errorf("record %d: %w", records+1, err)
		}
		if len(added) > 0 {
			if err := ledger.Sync(ctx); err != nil {
				return fmt.Errorf("accounting record %d: %w", records+1, err)
			}
		}
		records++
		if records%256 == 0 {
			log.Printf("verified/accounted %d source records; height %d", records, chain.Tip.Height)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if chain.OrphanCount() != 0 {
		return errors.New("source has unresolved orphans")
	}
	c, err := ledger.Checkpoint(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"network": m.Network, "genesis": m.Genesis, "source_sha256": m.SourceSHA256, "source_records": records,
		"height": c.Height, "tip": hex.EncodeToString(c.Tip[:]), "accounts": c.Accounts, "records": c.Records, "map_root": hex.EncodeToString(c.MapRoot[:]), "checkpoint": hex.EncodeToString(c.Commitment[:]),
		"escrow": c.Escrow, "txs": c.Txs, "sci_paid": c.SciPaid, "blocks": c.Blocks, "sci_claims": c.SciClaims, "elapsed_seconds": time.Since(started).Seconds(), "verified_cache": chain.CacheLen()})
}
