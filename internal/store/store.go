// Package store persists connector state and credentials.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	_ "modernc.org/sqlite"
)

type Store struct {
	db   *sql.DB
	dir  string
	lock *os.File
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
	lockPath := filepath.Join(dir, ".store.lock")
	lockFD, err := syscall.Open(lockPath, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	lock := os.NewFile(uintptr(lockFD), lockPath)
	lockInfo, statErr := lock.Stat()
	if statErr != nil {
		lock.Close()
		return nil, statErr
	}
	if !lockInfo.Mode().IsRegular() {
		lock.Close()
		return nil, errors.New("lock is not a regular file")
	}
	if stat, ok := lockInfo.Sys().(*syscall.Stat_t); ok && stat.Nlink != 1 {
		lock.Close()
		return nil, errors.New("lock must not be hard linked")
	}
	if err = lock.Chmod(0600); err == nil {
		err = syscall.Flock(lockFD, syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		lock.Close()
		return nil, fmt.Errorf("state directory is already in use: %w", err)
	}
	fail := func(e error) (*Store, error) { syscall.Flock(lockFD, syscall.LOCK_UN); lock.Close(); return nil, e }
	path := filepath.Join(dir, "web.sqlite3")
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err = SafePath(p); err != nil {
			return fail(err)
		}
	}
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return fail(err)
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
		return fail(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return fail(err)
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{`PRAGMA busy_timeout=5000`, `PRAGMA locking_mode=EXCLUSIVE`, `PRAGMA journal_mode=DELETE`, `CREATE TABLE IF NOT EXISTS jira_state (id INTEGER PRIMARY KEY CHECK(id=1), data BLOB NOT NULL)`, `CREATE TABLE IF NOT EXISTS multica_state (id INTEGER PRIMARY KEY CHECK(id=1), data BLOB NOT NULL)`, `CREATE TABLE IF NOT EXISTS credentials (name TEXT PRIMARY KEY, secret TEXT NOT NULL)`} {
		if _, err = db.Exec(q); err != nil {
			db.Close()
			return fail(fmt.Errorf("initialize store: %w", err))
		}
	}
	var runsTable int
	if err = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='runs'`).Scan(&runsTable); err != nil {
		db.Close()
		return fail(err)
	}
	if runsTable != 0 {
		rows, qerr := db.Query(`SELECT snapshot FROM runs`)
		if qerr != nil {
			db.Close()
			return fail(qerr)
		}
		for rows.Next() {
			var b []byte
			var snapshot struct {
				Status string `json:"status"`
			}
			if qerr = rows.Scan(&b); qerr == nil {
				qerr = json.Unmarshal(b, &snapshot)
			}
			if qerr != nil {
				break
			}
			switch strings.ToLower(snapshot.Status) {
			case "complete", "completed", "failed", "cancelled", "canceled", "interrupted":
			default:
				qerr = errors.New("legacy active or unknown run exists; refusing connector state access")
			}
			if qerr != nil {
				break
			}
		}
		if qerr == nil {
			qerr = rows.Err()
		}
		rows.Close()
		if qerr != nil {
			db.Close()
			return fail(qerr)
		}
	}
	return &Store{db: db, dir: dir, lock: lock}, nil
}

func (s *Store) LoadMultica(v any) (bool, error) {
	var b []byte
	err := s.db.QueryRow(`SELECT data FROM multica_state WHERE id=1`).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(b, v)
}

func (s *Store) SaveMultica(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO multica_state(id,data) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`, b)
	return err
}

// LoadCredential returns a locally stored secret and whether it exists.
func (s *Store) LoadCredential(name string) (string, bool, error) {
	var secret string
	err := s.db.QueryRow(`SELECT secret FROM credentials WHERE name=?`, name).Scan(&secret)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return secret, err == nil, err
}

// SaveCredential atomically replaces or removes a locally stored secret.
func (s *Store) SaveCredential(name, secret string) error {
	_, err := s.db.Exec(`INSERT INTO credentials(name,secret) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET secret=excluded.secret`, name, secret)
	return err
}
func (s *Store) Dir() string { return s.dir }
func (s *Store) Close() error {
	err := s.db.Close()
	if s.lock != nil {
		syscall.Flock(int(s.lock.Fd()), syscall.LOCK_UN)
		if e := s.lock.Close(); err == nil {
			err = e
		}
		s.lock = nil
	}
	return err
}

// LoadJira returns the persisted Jira integration state, if any.
func (s *Store) LoadJira(v any) (bool, error) {
	var b []byte
	err := s.db.QueryRow(`SELECT data FROM jira_state WHERE id=1`).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(b, v)
}

// SaveJira atomically replaces persisted Jira integration state.
func (s *Store) SaveJira(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO jira_state(id,data) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`, b)
	return err
}
