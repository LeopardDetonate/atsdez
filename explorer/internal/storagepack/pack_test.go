package storagepack

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPinnedPublicationBoundsAndCorruption(t *testing.T) {
	limits := Limits{Bytes: 1024, Rows: 8, Files: 2}
	destination := filepath.Join(t.TempDir(), "bundle")
	w, err := New(destination, Manifest{Kind: "test", Network: "fixture"}, limits)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.Add("records.rows", func(emit func([]byte) error) error {
		for _, s := range []string{"one", "two", "three"} {
			if err := emit([]byte(s)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pin, err := w.Publish()
	if err != nil {
		t.Fatal(err)
	}
	r, err := Open(destination, pin, limits)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var got []string
	if err := r.Visit("records.rows", func(b []byte) error { got = append(got, string(b)); return nil }); err != nil || strings.Join(got, ",") != "one,two,three" {
		t.Fatal(got, err)
	}
	if _, err := New(destination, Manifest{}, limits); err == nil {
		t.Fatal("existing destination accepted")
	}
	if _, err := Open(destination, strings.Repeat("0", 64), limits); err == nil {
		t.Fatal("unselected publisher digest accepted")
	}
	if _, err := Open(destination, pin, Limits{Bytes: 1, Rows: 1, Files: 2}); err == nil {
		t.Fatal("explicit limits ignored")
	}
	payload := filepath.Join(destination, "records.rows")
	original, err := os.ReadFile(payload)
	if err != nil {
		t.Fatal(err)
	}
	changed := append([]byte(nil), original...)
	changed[len(changed)-1] ^= 1
	if err := os.WriteFile(payload, changed, 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(); err == nil {
		t.Fatal("corrupt same-length payload accepted")
	}
	if err := os.WriteFile(payload, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destination, "wallet.key"), []byte("not a key"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(destination, pin, limits); err == nil {
		t.Fatal("secret/unknown extra file accepted")
	}
}
func TestManifestAmbiguityTraversalAndIncompletePublication(t *testing.T) {
	limits := Limits{Bytes: 1024, Rows: 4, Files: 2}
	parent := t.TempDir()
	dest := filepath.Join(parent, "bundle")
	w, err := New(dest, Manifest{Kind: "test"}, limits)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.Add("../escape.rows", func(func([]byte) error) error { return nil }); err == nil {
		t.Fatal("traversal accepted")
	}
	if err := w.Add("ok.rows", func(emit func([]byte) error) error { return emit([]byte("hello")) }); err != nil {
		t.Fatal(err)
	}
	// Another creator wins the destination. Neither its data nor the staging
	// payload is overwritten/deleted by the losing publisher.
	if err := os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Publish(); err == nil {
		t.Fatal("publication race overwrote destination")
	}
	if _, err := Open(dest, strings.Repeat("0", 64), limits); err == nil {
		t.Fatal("incomplete destination accepted")
	}
	b, _ := json.Marshal(Manifest{Format: "CSTL-PACK1"})
	b = append([]byte(" "), b...)
	sum := sha256.Sum256(b)
	if err := os.WriteFile(filepath.Join(dest, "manifest.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dest, hex.EncodeToString(sum[:]), limits); err == nil {
		t.Fatal("noncanonical manifest accepted")
	}
	if _, err := Open(filepath.Join(parent, "missing"), strings.Repeat("0", 64), limits); !errors.Is(err, ErrUnavailable) {
		t.Fatal("missing archive not availability failure", err)
	}
}

func TestSymlinkAndChangedPayloadRefused(t *testing.T) {
	limits := Limits{Bytes: 1024, Rows: 8, Files: 2}
	parent := t.TempDir()
	dest := filepath.Join(parent, "bundle")
	writer, err := New(dest, Manifest{Kind: "test"}, limits)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := writer.Add("data.rows", func(emit func([]byte) error) error { return emit([]byte("record")) }); err != nil {
		t.Fatal(err)
	}
	pin, err := writer.Publish()
	if err != nil {
		t.Fatal(err)
	}
	reader, err := Open(dest, pin, limits)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	file := filepath.Join(dest, "data.rows")
	held := filepath.Join(parent, "outside.rows")
	if err := os.Rename(file, held); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(held, file); err != nil {
		t.Fatal(err)
	}
	if opened, err := Open(dest, pin, limits); err == nil {
		opened.Close()
		t.Fatal("symlink imported")
	}
	if err := reader.Verify(); err == nil {
		t.Fatal("payload replacement followed symlink")
	}
}
