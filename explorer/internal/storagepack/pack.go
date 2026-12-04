// Package storagepack provides bounded, immutable development storage bundles.
// A checksum establishes byte identity, never historical validation or trust.
package storagepack

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
)

const MaxRow = 4 << 20
const MaxManifest = 64 << 10

var ErrUnavailable = errors.New("archive data unavailable")
var fileName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}\.rows$`)

type File struct {
	Name        string
	Bytes, Rows uint64
	SHA256      string
}
type Manifest struct {
	Format, Kind, Network, Genesis, Tip, Checkpoint, Layout string
	Parent, Last                                            string
	Height, Work, Low, High                                 uint64
	Files                                                   []File
}
type Limits struct {
	Bytes, Rows uint64
	Files       int
}

func (l Limits) valid() bool {
	return l.Bytes > 0 && l.Bytes < 1<<63-1 && l.Rows > 0 && l.Rows < 1<<63 && l.Files > 0 && l.Files <= 64
}

// Writer owns a new private staging directory. Failed exports remain staged
// for diagnosis. A create-only destination publishes its manifest atomically
// only after every payload is durable; readers refuse incomplete directories.
type Writer struct {
	root                *os.Root
	path, destination   string
	manifest            Manifest
	limits              Limits
	usedBytes, usedRows uint64
}

func New(destination string, m Manifest, limits Limits) (*Writer, error) {
	if !limits.valid() {
		return nil, errors.New("explicit nonzero bundle limits required")
	}
	dest, err := filepath.Abs(destination)
	if err != nil {
		return nil, err
	}
	parent := filepath.Dir(dest)
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil || resolved != parent {
		return nil, errors.New("bundle parent must exist without symlinks")
	}
	if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("bundle destination already exists or cannot be inspected")
	}
	stage, err := os.MkdirTemp(parent, ".constella-pack-")
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(stage)
	if err != nil {
		return nil, err
	}
	m.Format = "CSTL-PACK1"
	m.Files = nil
	return &Writer{root: root, path: stage, destination: dest, manifest: m, limits: limits}, nil
}
func (w *Writer) Close() error { return w.root.Close() }
func (w *Writer) Add(name string, produce func(func([]byte) error) error) error {
	if !fileName.MatchString(name) || len(w.manifest.Files) >= w.limits.Files || slices.ContainsFunc(w.manifest.Files, func(f File) bool { return f.Name == name }) {
		return errors.New("invalid/duplicate bundle section")
	}
	f, err := w.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	out := io.MultiWriter(f, h)
	var size, rows uint64
	err = produce(func(b []byte) error {
		n := uint64(len(b)) + 4
		if len(b) == 0 || len(b) > MaxRow || n > w.limits.Bytes-w.usedBytes || w.usedRows >= w.limits.Rows {
			return errors.New("bundle export exceeds explicit limits")
		}
		header := binary.BigEndian.AppendUint32(nil, uint32(len(b)))
		if _, err := out.Write(header); err != nil {
			return err
		}
		if _, err := out.Write(b); err != nil {
			return err
		}
		size += n
		rows++
		w.usedBytes += n
		w.usedRows++
		return nil
	})
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	w.manifest.Files = append(w.manifest.Files, File{Name: name, Bytes: size, Rows: rows, SHA256: hex.EncodeToString(h.Sum(nil))})
	return nil
}
func (w *Writer) Publish() (string, error) {
	b, err := json.Marshal(w.manifest)
	if err != nil {
		return "", err
	}
	if len(b) > MaxManifest {
		return "", errors.New("bundle manifest too large")
	}
	f, err := w.root.OpenFile("manifest.json", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	_, writeErr := f.Write(b)
	syncErr := f.Sync()
	closeErr := f.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return "", err
	}
	dir, err := w.root.Open(".")
	if err != nil {
		return "", err
	}
	err = dir.Sync()
	dir.Close()
	if err != nil {
		return "", err
	}
	if err := os.Mkdir(w.destination, 0700); err != nil {
		return "", err
	}
	for _, file := range w.manifest.Files {
		if err := os.Rename(filepath.Join(w.path, file.Name), filepath.Join(w.destination, file.Name)); err != nil {
			return "", err
		}
	}
	published, err := os.Open(w.destination)
	if err != nil {
		return "", err
	}
	defer published.Close()
	if err := published.Sync(); err != nil {
		return "", err
	}
	if err := os.Rename(filepath.Join(w.path, "manifest.json"), filepath.Join(w.destination, "manifest.json")); err != nil {
		return "", err
	}
	if err := published.Sync(); err != nil {
		return "", err
	}
	parent, err := os.Open(filepath.Dir(w.destination))
	if err != nil {
		return "", err
	}
	defer parent.Close()
	if err := parent.Sync(); err != nil {
		return "", err
	}
	if err := os.Remove(w.path); err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

type Reader struct {
	root     *os.Root
	Manifest Manifest
	Digest   string
	limits   Limits
}

func Open(path, pinned string, limits Limits) (*Reader, error) {
	if !limits.valid() {
		return nil, errors.New("explicit nonzero bundle limits required")
	}
	expected, err := hex.DecodeString(pinned)
	if err != nil || len(expected) != 32 {
		return nil, errors.New("an externally selected full manifest SHA256 is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil || resolved != abs {
		return nil, fmt.Errorf("%w: missing or symlinked bundle", ErrUnavailable)
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	fail := func(err error) (*Reader, error) { root.Close(); return nil, err }
	info, err := root.Lstat("manifest.json")
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxManifest {
		return fail(errors.New("invalid bundle manifest file"))
	}
	f, err := root.OpenFile("manifest.json", os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fail(err)
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		f.Close()
		return fail(errors.New("unsafe manifest file"))
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxManifest+1))
	f.Close()
	if err != nil {
		return fail(err)
	}
	got := sha256.Sum256(b)
	if !bytes.Equal(got[:], expected) {
		return fail(errors.New("pinned bundle digest mismatch"))
	}
	var m Manifest
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return fail(err)
	}
	canonical, err := json.Marshal(m)
	if err != nil || !bytes.Equal(canonical, b) || m.Format != "CSTL-PACK1" || len(m.Files) > limits.Files {
		return fail(errors.New("noncanonical/incompatible bundle manifest"))
	}
	allowed := map[string]bool{"manifest.json": true}
	var total, rows uint64
	for _, entry := range m.Files {
		digest, err := hex.DecodeString(entry.SHA256)
		if !fileName.MatchString(entry.Name) || allowed[entry.Name] || err != nil || len(digest) != 32 || entry.Bytes > limits.Bytes-total || entry.Rows > limits.Rows-rows {
			return fail(errors.New("bundle section/limits mismatch"))
		}
		info, err := root.Lstat(entry.Name)
		if err != nil || !info.Mode().IsRegular() || info.Size() < 0 || uint64(info.Size()) != entry.Bytes {
			return fail(errors.New("missing, unsafe or incorrectly sized bundle section"))
		}
		total += entry.Bytes
		rows += entry.Rows
		allowed[entry.Name] = true
	}
	dir, err := root.Open(".")
	if err != nil {
		return fail(err)
	}
	names, err := dir.Readdirnames(limits.Files + 2)
	dir.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return fail(err)
	}
	if len(names) != len(allowed) {
		return fail(errors.New("unexpected bundle files"))
	}
	for _, name := range names {
		if !allowed[name] {
			return fail(errors.New("unexpected bundle file"))
		}
	}
	return &Reader{root: root, Manifest: m, Digest: pinned, limits: limits}, nil
}
func (r *Reader) Close() error { return r.root.Close() }

// Visit verifies the complete framing, count and digest, including trailing
// bytes. Callers must roll back ALL effects if it returns any error.
func (r *Reader) Visit(name string, visit func([]byte) error) error {
	i := slices.IndexFunc(r.Manifest.Files, func(f File) bool { return f.Name == name })
	if i < 0 {
		return errors.New("missing required bundle section")
	}
	entry := r.Manifest.Files[i]
	f, err := r.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() < 0 || uint64(info.Size()) != entry.Bytes {
		return errors.New("unsafe or changed bundle file")
	}
	var h hash.Hash = sha256.New()
	input := io.TeeReader(io.LimitReader(f, int64(entry.Bytes)+1), h)
	var size, rows uint64
	for {
		var header [4]byte
		_, err := io.ReadFull(input, header[:])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		n := uint64(binary.BigEndian.Uint32(header[:]))
		if n == 0 || n > MaxRow || size+4+n > entry.Bytes || rows >= entry.Rows {
			return errors.New("invalid bundle row framing/count")
		}
		b := make([]byte, int(n))
		if _, err := io.ReadFull(input, b); err != nil {
			return err
		}
		size += 4 + n
		rows++
		if err := visit(b); err != nil {
			return err
		}
	}
	if size != entry.Bytes || rows != entry.Rows || hex.EncodeToString(h.Sum(nil)) != entry.SHA256 {
		return errors.New("bundle section digest/coverage mismatch")
	}
	return nil
}
func (r *Reader) Verify() error {
	for _, f := range r.Manifest.Files {
		if err := r.Visit(f.Name, func([]byte) error { return nil }); err != nil {
			return err
		}
	}
	return nil
}
