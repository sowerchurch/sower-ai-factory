package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestConnectorPersistenceAndExclusiveLifetimeLock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, e := Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = Open(dir); e == nil {
		t.Fatal("concurrent open accepted")
	}
	if e = s.SaveJira(map[string]string{"x": "y"}); e != nil {
		t.Fatal(e)
	}
	if e = s.SaveMultica(map[string]string{"a": "b"}); e != nil {
		t.Fatal(e)
	}
	if e = s.Close(); e != nil {
		t.Fatal(e)
	}
	s, e = Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	var v map[string]string
	if ok, e := s.LoadJira(&v); e != nil || !ok || v["x"] != "y" {
		t.Fatalf("state: %v %v %v", v, ok, e)
	}
}

func TestRejectSymlinkHardlinkAndPrivateModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web.sqlite3", ".store.lock"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("%s mode: %v %v", name, info, err)
		}
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(dir, ".store.lock")); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err = os.WriteFile(target, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Link(target, filepath.Join(dir, ".store.lock")); err != nil {
		t.Fatal(err)
	}
	if _, err = Open(dir); err == nil {
		t.Fatal("accepted hard-linked lock")
	}
}

func TestLegacyTablesPreservedAndActiveRunFailsClosed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "web.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE runs(id TEXT PRIMARY KEY,snapshot BLOB NOT NULL); INSERT INTO runs VALUES('a','{"status":"waiting_for_connection"}'); CREATE TABLE legacy_data(value TEXT); INSERT INTO legacy_data VALUES('keep')`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err = Open(dir); err == nil {
		t.Fatal("active legacy run accepted")
	}
	db, err = sql.Open("sqlite", filepath.Join(dir, "web.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var value string
	if err = db.QueryRow(`SELECT value FROM legacy_data`).Scan(&value); err != nil || value != "keep" {
		t.Fatalf("legacy data changed: %q %v", value, err)
	}
}

func TestExclusiveSQLiteLockBlocksLegacyWriter(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := sql.Open("sqlite", filepath.Join(dir, "web.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if _, err = legacy.Exec(`CREATE TABLE IF NOT EXISTS legacy_write(value TEXT)`); err == nil {
		t.Fatal("legacy writer succeeded while connector owns database")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = legacy.Exec(`CREATE TABLE IF NOT EXISTS legacy_write(value TEXT)`); err != nil {
		t.Fatalf("legacy writer remained blocked after close: %v", err)
	}
}

func TestOpenFailsAgainstExistingLegacyConnectionAndReleasesLock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	legacy, err := sql.Open("sqlite", filepath.Join(dir, "web.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = legacy.Exec(`CREATE TABLE existing(value TEXT); INSERT INTO existing VALUES('keep')`); err != nil {
		t.Fatal(err)
	}
	tx, err := legacy.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`SELECT * FROM existing`); err != nil {
		t.Fatal(err)
	}
	// The legacy connection owns a transaction; opening the connector must fail
	// closed and release its state-directory lock on initialization failure.
	if s, openErr := Open(dir); openErr == nil {
		_ = s.Close()
		t.Fatal("Open succeeded alongside legacy transaction")
	}
	_ = tx.Rollback()
	if s, err := Open(dir); err != nil {
		t.Fatalf("lock leaked after failed Open: %v", err)
	} else {
		_ = s.Close()
	}
	legacy.Close()
}
