// Package store persists run snapshots and their ordered events.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/sowerchurch/sower-ai-factory/internal/model"
	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("run not found")
var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

type Store struct {
	db  *sql.DB
	dir string
}

// SafePath rejects symlinks in existing path components.
func SafePath(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	parts := strings.Split(strings.TrimPrefix(abs, string(os.PathSeparator)), string(os.PathSeparator))
	cur := string(os.PathSeparator)
	for _, part := range parts {
		cur = filepath.Join(cur, part)
		st, e := os.Lstat(cur)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return e
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink not allowed: %s", cur)
		}
	}
	return nil
}

func Open(dir string) (*Store, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err = SafePath(dir); err != nil {
		return nil, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("state path is not a directory: %s", dir)
	}
	if err = os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "web.sqlite3")
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err = SafePath(p); err != nil {
			return nil, err
		}
	}
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	st, err = f.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = errors.New("database is not a regular file")
	}
	if err == nil {
		if stat, ok := st.Sys().(*syscall.Stat_t); ok && stat.Nlink != 1 {
			err = errors.New("database must not be hard linked")
		}
	}
	if err == nil {
		err = f.Chmod(0600)
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{`PRAGMA journal_mode=WAL`, `PRAGMA busy_timeout=5000`, `CREATE TABLE IF NOT EXISTS runs (id TEXT PRIMARY KEY, snapshot BLOB NOT NULL)`, `CREATE TABLE IF NOT EXISTS events (seq INTEGER PRIMARY KEY AUTOINCREMENT, run_id TEXT NOT NULL, event BLOB NOT NULL)`, `CREATE INDEX IF NOT EXISTS events_run_seq ON events(run_id, seq)`} {
		if _, err = db.Exec(q); err != nil {
			db.Close()
			return nil, fmt.Errorf("initialize store: %w", err)
		}
	}
	return &Store{db: db, dir: dir}, nil
}
func (s *Store) Dir() string  { return s.dir }
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Save(run model.Run, event model.Event) error {
	if !validID.MatchString(run.ID) || (event.RunID != "" && event.RunID != run.ID) {
		return errors.New("invalid run ID")
	}
	event.RunID = run.ID
	event.Seq = 0
	r, err := json.Marshal(run)
	if err != nil {
		return err
	}
	e, err := json.Marshal(event)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT INTO runs(id,snapshot) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET snapshot=excluded.snapshot`, run.ID, r); err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO events(run_id,event) VALUES(?,?)`, run.ID, e); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Get(id string) (model.Run, error) {
	var run model.Run
	if !validID.MatchString(id) {
		return run, ErrNotFound
	}
	var b []byte
	err := s.db.QueryRow(`SELECT snapshot FROM runs WHERE id=?`, id).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return run, ErrNotFound
	}
	if err != nil {
		return run, err
	}
	err = json.Unmarshal(b, &run)
	return run, err
}
func (s *Store) List() ([]model.Run, error) {
	rows, err := s.db.Query(`SELECT snapshot FROM runs ORDER BY rowid DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := []model.Run{}
	for rows.Next() {
		var b []byte
		var r model.Run
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(b, &r); err != nil {
			return nil, err
		}
		runs = append(runs, r)
	}
	return runs, rows.Err()
}
func (s *Store) Events(id string, after int64) (model.EventsPage, error) {
	p := model.EventsPage{Events: []model.Event{}, Cursor: after}
	if _, err := s.Get(id); err != nil {
		return p, err
	}
	if after < 0 {
		return p, errors.New("invalid event cursor")
	}
	rows, err := s.db.Query(`SELECT seq,event FROM events WHERE run_id=? AND seq>? ORDER BY seq LIMIT 501`, id, after)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int64
		var b []byte
		var e model.Event
		if err = rows.Scan(&seq, &b); err != nil {
			return p, err
		}
		if len(p.Events) == 500 {
			p.HasMore = true
			break
		}
		if err = json.Unmarshal(b, &e); err != nil {
			return p, err
		}
		e.Seq = seq
		p.Cursor = seq
		p.Events = append(p.Events, e)
	}
	return p, rows.Err()
}
