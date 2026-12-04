package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDevelopmentDestinationGuards(t *testing.T) {
	parent := t.TempDir()
	if err := os.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(parent, "socket")
	if err := os.Mkdir(socket, 0700); err != nil {
		t.Fatal(err)
	}
	good := marker{Socket: socket, Database: "state_dev", User: "constella", Schema: "constella_state_dev_0123456789abcdef01234567"}
	if _, err := good.dsn(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*marker){
		func(m *marker) { m.Socket = "production.example" },
		func(m *marker) { m.Socket = "/var/run/postgresql" },
		func(m *marker) { m.Database = "production" },
		func(m *marker) { m.User = "constella host=remote" },
		func(m *marker) { m.Schema = "public" },
	} {
		m := good
		change(&m)
		if _, err := m.dsn(); err == nil {
			t.Fatal("unsafe database destination accepted")
		}
	}
	if err := os.Chmod(parent, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := good.dsn(); err == nil {
		t.Fatal("public socket parent accepted")
	}
	if err := os.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(parent, "linked")
	if err := os.Symlink(socket, linked); err != nil {
		t.Fatal(err)
	}
	m := good
	m.Socket = linked
	if _, err := m.dsn(); err == nil {
		t.Fatal("socket symlink accepted")
	}
}
func TestRunRefusesUnmarkedAndIdentityDirectories(t *testing.T) {
	dir := t.TempDir()
	if err := run(t.Context(), dir); err == nil {
		t.Fatal("unmarked directory accepted")
	}
	if err := os.WriteFile(filepath.Join(dir, "wallet.key"), []byte("fixture, not a key"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), dir); err == nil {
		t.Fatal("identity directory accepted")
	}
}
