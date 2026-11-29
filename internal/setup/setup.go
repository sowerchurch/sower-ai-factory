package setup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/sowerchurch/sower-ai-factory/internal/config"
	_ "modernc.org/sqlite"
)

//go:embed templates/** legacy-install-hashes.json
var bundle embed.FS

type Options struct {
	AccountID, ProjectDir string
	Enable                bool
}

const manifestName = ".install-manifest.json"
const companionURL = "https://github.com/sowerchurch/sower-ai-guardrails.git"

var effectiveUID = os.Geteuid
var publishFile = atomicWrite

func Install(profile string, o Options) error { return run(profile, o, false) }
func Check(profile string) error              { return run(profile, Options{}, true) }
func digest(b []byte) string                  { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

type operation struct {
	path   string
	data   []byte
	old    []byte
	exists bool
	mode   os.FileMode
	remove bool
}

func run(profile string, o Options, check bool) error {
	if !check && effectiveUID() == 0 {
		return errors.New("refusing to install as root; run as the intended user")
	}
	if profile == "" {
		var e error
		profile, e = config.DefaultProfile()
		if e != nil {
			return e
		}
	}
	if strings.HasPrefix(profile, "~/") {
		h, _ := os.UserHomeDir()
		profile = filepath.Join(h, profile[2:])
	}
	profile, e := filepath.Abs(profile)
	if e != nil {
		return e
	}
	if e = config.RejectSymlinks(profile); e != nil {
		return e
	}
	entries, e := bundleFiles()
	if e != nil {
		return e
	}
	runtimePath := filepath.Join(profile, "factory", "runtime.json")
	if e = config.RejectSymlinks(runtimePath); e != nil {
		return e
	}
	early, _, runtimeExists, er := readRegular(runtimePath, 1<<20, true)
	if er != nil {
		return er
	}
	if !runtimeExists {
		if check {
			return errors.New("runtime configuration is missing; run install")
		}
		for _, it := range entries {
			if it.rel == "factory/runtime.json" {
				early = it.data
				break
			}
		}
	}
	preCfg, er := config.Parse(early, runtimePath)
	if er != nil {
		return er
	}
	lock, er := acquireDispatcherLock(preCfg.StateDir)
	if er != nil {
		return er
	}
	defer lock.Close()
	if st, se := os.Lstat(profile); se == nil {
		if !st.IsDir() {
			return errors.New("profile path is not a directory")
		}
		if st.Mode().Perm()&0077 != 0 && !check {
			if e = os.Chmod(profile, 0700); e != nil {
				return errors.New("profile directory must be private")
			}
		} else if st.Mode().Perm()&0077 != 0 {
			return errors.New("profile directory is not private")
		}
	} else if !os.IsNotExist(se) {
		return se
	}
	manifest := filepath.Join(profile, manifestName)
	if e = config.RejectSymlinks(manifest); e != nil {
		return e
	}
	prev := map[string]string{}
	var manifestOld []byte
	manifestExists := false
	if b, _, exists, er := readRegular(manifest, 1<<20, true); er != nil {
		return er
	} else if exists {
		manifestOld = b
		manifestExists = true
		var m struct {
			Version int               `json:"version"`
			Files   map[string]string `json:"files"`
		}
		if json.Unmarshal(b, &m) != nil || m.Version != 1 || m.Files == nil {
			return errors.New("install manifest is malformed; no files were changed")
		}
		for k, v := range m.Files {
			if filepath.IsAbs(k) || filepath.Clean(k) != k || strings.Contains(k, "\\") || strings.HasPrefix(k, "../") || len(v) != 64 {
				return errors.New("install manifest is malformed; no files were changed")
			}
			decoded, er := hex.DecodeString(v)
			if er != nil || hex.EncodeToString(decoded) != v {
				return errors.New("install manifest is malformed; no files were changed")
			}
		}
		prev = m.Files
	}
	files := map[string]string{}
	ops := []operation{}
	legacy := legacyHashes()
	for _, it := range entries {
		rel := filepath.ToSlash(it.rel)
		if rel != "factory/runtime.json" {
			files[rel] = digest(it.data)
		}
		if rel == "factory/runtime.json" {
			continue
		}
		op, er := plan(profile, rel, it.data, prev, legacy[rel])
		if er != nil {
			return er
		}
		if op != nil {
			ops = append(ops, *op)
		}
	}
	// Effective runtime config is proposed and validated in memory before any publication.
	runtimeRel := "factory/runtime.json"
	runtimePath = filepath.Join(profile, filepath.FromSlash(runtimeRel))
	rt, runtimeStat, runtimeExists, er := readRegular(runtimePath, 1<<20, true)
	if er != nil {
		return er
	}
	if !runtimeExists {
		for _, it := range entries {
			if it.rel == runtimeRel {
				rt = it.data
				break
			}
		}
	}
	if e = config.RejectSymlinks(runtimePath); e != nil {
		return e
	}
	var runtimeMode os.FileMode = 0600
	if runtimeExists {
		runtimeMode = runtimeStat.Mode().Perm()
	}
	var value map[string]any
	if er = json.Unmarshal(rt, &value); er != nil || value == nil {
		return errors.New("runtime config is malformed")
	}
	if o.ProjectDir != "" {
		value["project_dir"] = o.ProjectDir
	}
	idsValue, exists := value["authorized_account_ids"]
	if !exists {
		idsValue = []any{}
		value["authorized_account_ids"] = idsValue
	}
	ids, ok := idsValue.([]any)
	if !ok {
		return errors.New("authorized_account_ids must be a list of strings")
	}
	if len(ids) == 0 && strings.TrimSpace(o.AccountID) != "" {
		value["authorized_account_ids"] = []string{strings.TrimSpace(o.AccountID)}
		ids = []any{o.AccountID}
	}
	if o.Enable {
		if len(ids) == 0 {
			return errors.New("no authorized approver account ID; resolve and verify the human account ID before enabling")
		}
		value["enabled"], value["auto_approve"] = true, true
	}
	runtimeData := append([]byte(nil), rt...)
	if o.ProjectDir != "" || strings.TrimSpace(o.AccountID) != "" || o.Enable {
		runtimeData, er = json.MarshalIndent(value, "", "  ")
		if er != nil {
			return er
		}
		runtimeData = append(runtimeData, '\n')
	}
	cfg, er := config.Parse(runtimeData, runtimePath)
	if er != nil {
		return er
	}
	if er = cfg.Validate(o.Enable); er != nil {
		return er
	}
	if supportsSystemd(runtime.GOOS) {
		exe, er := os.Executable()
		if er != nil {
			return er
		}
		execPath, er := systemdArg(exe)
		if er != nil {
			return er
		}
		profileArg, er := systemdArg(profile)
		if er != nil {
			return er
		}
		service := fmt.Sprintf("[Unit]\nDescription=Sower AI Factory (manual user service)\n\n[Service]\nType=oneshot\nUMask=0077\nKillMode=control-group\nExecStart=%s run-once --profile=%s\nTimeoutStartSec=%ds\n", execPath, profileArg, cfg.MaxRuntimeSeconds+300)
		// A 15-minute cadence is deliberately conservative: this is not cheap or deterministic Jira polling.
		timer := "[Unit]\nDescription=Schedule Sower AI Factory (manual user timer)\n\n[Timer]\nOnBootSec=10min\nOnUnitInactiveSec=15min\nAccuracySec=5min\nUnit=sower-ai-factory.service\n\n[Install]\nWantedBy=timers.target\n"
		for _, f := range []embeddedFile{{"systemd/sower-ai-factory.service", []byte(service)}, {"systemd/sower-ai-factory.timer", []byte(timer)}} {
			rel := f.rel
			files[rel] = digest(f.data)
			if check {
				got, _, exists, er := readRegular(filepath.Join(profile, filepath.FromSlash(rel)), 1<<20, true)
				if er != nil || !exists || !equal(got, f.data) {
					return fmt.Errorf("installed file is missing or differs: %s; run install", rel)
				}
				continue
			}
			op, er := plan(profile, rel, f.data, prev, legacy[rel])
			if er != nil {
				return er
			}
			if op != nil {
				ops = append(ops, *op)
			}
		}
	}
	if !check {
		if er = checkRecovery(cfg.StateDir); er != nil {
			return er
		}
	}
	if check {
		if !runtimeExists {
			return errors.New("runtime configuration is missing; run install")
		}
		for _, it := range entries {
			path := filepath.Join(profile, filepath.FromSlash(it.rel))
			if it.rel == runtimeRel {
				if !manifestExists {
					return errors.New("installed bundle is incomplete; run install")
				}
				continue
			}
			b, _, exists, er := readRegular(path, 1<<20, true)
			if er != nil || !exists || !equal(b, it.data) {
				return fmt.Errorf("installed file is missing or differs: %s; run install", it.rel)
			}
		}
		if !equal(rt, runtimeData) && o.Enable {
			return errors.New("runtime configuration differs; run install")
		}
		return checkStale(profile, prev, files)
	}
	if _, er := os.Stat(runtimePath); os.IsNotExist(er) || !equal(rt, runtimeData) {
		old := rt
		exists := true
		if os.IsNotExist(er) {
			old = nil
			exists = false
		}
		ops = append(ops, operation{path: runtimePath, data: runtimeData, old: old, exists: exists, mode: runtimeMode})
	}
	stale := map[string]bool{}
	for name := range prev {
		if strings.HasPrefix(name, "lib/sower_factory/") {
			stale[name] = true
		}
	}
	for name := range legacy {
		if strings.HasPrefix(name, "lib/sower_factory/") {
			stale[name] = true
		}
	}
	for name := range stale {
		base := strings.TrimPrefix(name, "lib/sower_factory/")
		if base == name || strings.ContainsAny(base, "/\\") || !strings.HasSuffix(base, ".py") || base == ".py" {
			return errors.New("invalid managed runtime path in manifest; no files were changed")
		}
		p := filepath.Join(profile, filepath.FromSlash(name))
		if e = config.RejectSymlinks(p); e != nil {
			return e
		}
		old, st, exists, er := readRegular(p, 1<<20, true)
		if er != nil {
			return er
		}
		if !exists {
			continue
		}
		owned := digest(old) == prev[name]
		for _, h := range legacy[name] {
			if digest(old) == h {
				owned = true
			}
		}
		if !owned {
			return fmt.Errorf("local destination conflict: %s; preserve or reconcile your local edits", name)
		}
		ops = append(ops, operation{path: p, old: old, exists: true, mode: st.Mode().Perm(), remove: true})
	}
	if e = verifyCompanion(profile); e != nil {
		return e
	}
	mb, _ := json.MarshalIndent(map[string]any{"version": 1, "files": files}, "", "  ")
	mb = append(mb, '\n')
	ops = append(ops, operation{path: manifest, data: mb, old: manifestOld, exists: manifestExists, mode: 0600}) // manifest is always last
	if e = initializeCompanion(profile); e != nil {
		return e
	}
	return transact(profile, ops)
}

func supportsSystemd(goos string) bool { return goos == "linux" }

// systemdArg quotes an argument according to systemd's ExecStart word syntax.
// Percent must be doubled because systemd expands specifiers after parsing.
func systemdArg(s string) (string, error) {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("systemd path contains unsupported control character")
		}
		switch r {
		case '\\', '"':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '$':
			b.WriteString("$$") // systemd's literal-dollar escape; no environment expansion
		case '%':
			b.WriteString("%%") // literal, not a systemd specifier
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String(), nil
}

type embeddedFile struct {
	rel  string
	data []byte
}

func bundleFiles() ([]embeddedFile, error) {
	var out []embeddedFile
	var walk func(string) error
	walk = func(d string) error {
		xs, e := bundle.ReadDir(d)
		if e != nil {
			return e
		}
		for _, x := range xs {
			n := filepath.ToSlash(filepath.Join(d, x.Name()))
			if x.IsDir() {
				if e = walk(n); e != nil {
					return e
				}
				continue
			}
			b, e := bundle.ReadFile(n)
			if e != nil {
				return e
			}
			out = append(out, embeddedFile{strings.TrimPrefix(n, "templates/"), b})
		}
		return nil
	}
	e := walk("templates")
	return out, e
}
func plan(profile, rel string, data []byte, previous map[string]string, legacy []string) (*operation, error) {
	p := filepath.Join(profile, filepath.FromSlash(rel))
	if e := config.RejectSymlinks(p); e != nil {
		return nil, e
	}
	old, st, exists, e := readRegular(p, 1<<20, true)
	if e != nil {
		return nil, e
	}
	if !exists {
		return &operation{path: p, data: data}, nil
	}
	if equal(old, data) {
		return nil, nil
	}
	owned := digest(old) == previous[rel]
	for _, h := range legacy {
		owned = owned || digest(old) == h
	}
	if !owned {
		return nil, fmt.Errorf("local destination conflict: %s; preserve or reconcile your local edits", rel)
	}
	return &operation{path: p, data: data, old: old, exists: true, mode: st.Mode().Perm()}, nil
}
func transact(profile string, ops []operation) error {
	created := []string{}
	published := []operation{}
	for _, op := range ops {
		var missing []string
		for p := filepath.Dir(op.path); p != "/"; p = filepath.Dir(p) {
			if _, e := os.Stat(p); os.IsNotExist(e) {
				missing = append(missing, p)
			}
			if p == profile {
				break
			}
		}
		if e := os.MkdirAll(filepath.Dir(op.path), 0700); e != nil {
			return rollback(e, published, created)
		}
		for i := len(missing) - 1; i >= 0; i-- {
			created = append(created, missing[i])
		}
	}
	for _, op := range ops {
		if e := config.RejectSymlinks(op.path); e != nil {
			return rollback(e, published, created)
		}
		now, _, exists, e := readRegular(op.path, 1<<20, false)
		if e != nil {
			return rollback(e, published, created)
		}
		if exists != op.exists || !equal(now, op.old) {
			return rollback(fmt.Errorf("destination changed during installation: %s", op.path), published, created)
		}
		if op.remove {
			if e = os.Remove(op.path); e != nil {
				return rollback(e, published, created)
			}
		} else {
			if e = publishFile(op.path, op.data, 0600); e != nil {
				return rollback(e, published, created)
			}
		}
		published = append(published, op)
		if e = syncDir(filepath.Dir(op.path)); e != nil {
			return rollback(e, published, created)
		}
	}
	return nil
}
func rollback(cause error, pub []operation, dirs []string) error {
	var rollbackErrors []error
	for i := len(pub) - 1; i >= 0; i-- {
		op := pub[i]
		now, _, exists, e := readRegular(op.path, 1<<20, false)
		if op.remove {
			if e == nil && !exists {
				if e = publishFile(op.path, op.old, op.mode); e == nil {
					e = syncDir(filepath.Dir(op.path))
				}
				if e != nil {
					rollbackErrors = append(rollbackErrors, fmt.Errorf("restore %s: %w", op.path, e))
				}
			}
			continue
		}
		if e != nil || !exists || !equal(now, op.data) {
			continue
		}
		if op.exists {
			e = publishFile(op.path, op.old, op.mode)
		} else {
			e = os.Remove(op.path)
		}
		if e == nil {
			e = syncDir(filepath.Dir(op.path))
		}
		if e != nil {
			rollbackErrors = append(rollbackErrors, fmt.Errorf("restore %s: %w", op.path, e))
		}
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if e := os.Remove(dirs[i]); e != nil && !os.IsNotExist(e) {
			rollbackErrors = append(rollbackErrors, fmt.Errorf("remove created directory %s: %w", dirs[i], e))
		}
	}
	return errors.Join(append([]error{cause}, rollbackErrors...)...)
}
func syncDir(p string) error {
	f, e := os.Open(p)
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}
func atomicWrite(p string, b []byte, mode os.FileMode) error {
	if e := config.RejectSymlinks(p); e != nil {
		return e
	}
	if st, e := os.Lstat(p); e == nil && !st.Mode().IsRegular() {
		return errors.New("destination is not a regular file")
	}
	f, e := os.CreateTemp(filepath.Dir(p), ".sower-install-")
	if e != nil {
		return e
	}
	n := f.Name()
	defer os.Remove(n)
	if e = f.Chmod(mode); e == nil {
		_, e = f.Write(b)
	}
	if e == nil {
		e = f.Sync()
	}
	if ce := f.Close(); e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	if e = os.Rename(n, p); e != nil {
		return e
	}
	return syncDir(filepath.Dir(p))
}
func equal(a, b []byte) bool { return string(a) == string(b) }
func readRegular(path string, limit int64, private bool) ([]byte, os.FileInfo, bool, error) {
	fd, e := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if e != nil {
		if errors.Is(e, syscall.ENOENT) {
			return nil, nil, false, nil
		}
		return nil, nil, false, e
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return nil, nil, false, e
	}
	if !st.Mode().IsRegular() {
		return nil, nil, false, fmt.Errorf("not a regular file: %s", path)
	}
	if st.Size() > limit {
		return nil, nil, false, fmt.Errorf("file exceeds size limit: %s", path)
	}
	if private && st.Mode().Perm()&0077 != 0 {
		return nil, nil, false, fmt.Errorf("file permissions are not private: %s", path)
	}
	b, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil {
		return nil, nil, false, e
	}
	if int64(len(b)) > limit {
		return nil, nil, false, fmt.Errorf("file exceeds size limit: %s", path)
	}
	return b, st, true, nil
}
func legacyHashes() map[string][]string {
	b, _ := bundle.ReadFile("legacy-install-hashes.json")
	m := map[string][]string{}
	_ = json.Unmarshal(b, &m)
	return m
}
func checkStale(profile string, prev, current map[string]string) error {
	legacy := legacyHashes()
	for n := range legacy {
		if strings.HasPrefix(n, "lib/sower_factory/") {
			p := filepath.Join(profile, filepath.FromSlash(n))
			if _, e := os.Lstat(p); e == nil {
				return fmt.Errorf("obsolete managed runtime file remains: %s; run install", n)
			}
		}
	}
	for n := range prev {
		if strings.HasPrefix(n, "lib/sower_factory/") {
			if _, e := os.Lstat(filepath.Join(profile, filepath.FromSlash(n))); e == nil {
				return fmt.Errorf("obsolete managed runtime file remains: %s; run install", n)
			}
		}
	}
	return nil
}

func checkRecovery(state string) error {
	if e := config.RejectSymlinks(state); e != nil {
		return e
	}
	checkpoint := filepath.Join(state, "checkpoint.json")
	if e := config.RejectSymlinks(checkpoint); e != nil {
		return e
	}
	var checkpointValue map[string]any
	if b, e := os.ReadFile(checkpoint); e == nil {
		var v map[string]any
		if json.Unmarshal(b, &v) != nil || v == nil {
			return errors.New("checkpoint is malformed; human investigation required")
		}
		if _, ok := v["state"].(string); !ok {
			return errors.New("checkpoint is malformed; human investigation required")
		}
		if v["state"] == "running" || v["state"] == "recovery_required" {
			return errors.New("interrupted run requires human investigation and recovery")
		}
		checkpointValue = v
	} else if !os.IsNotExist(e) {
		return e
	}
	cancel := filepath.Join(state, "cancel-request.json")
	if e := config.RejectSymlinks(cancel); e != nil {
		return e
	}
	if _, e := os.Lstat(cancel); e == nil {
		return errors.New("pending cancellation requires investigation and recovery")
	} else if !os.IsNotExist(e) {
		return e
	}
	for _, p := range mustGlob(filepath.Join(state, "cancel-request-*.json")) {
		if e := config.RejectSymlinks(p); e != nil {
			return e
		}
		return errors.New("pending cancellation requires investigation and recovery")
	}
	latest, dbExists, e := latestRun(state, "factory.sqlite3")
	if e != nil {
		return e
	}
	if dbExists {
		if checkpointValue != nil && (len(latest) == 0 || !sameCheckpoint(checkpointValue, latest)) {
			return errors.New("SQLite run state disagrees with checkpoint.json; human reconciliation required")
		}
		if interrupted(latest) {
			return errors.New("interrupted run requires human investigation and recovery")
		}
	}
	legacy := filepath.Join(state, "runs.sqlite3")
	if e := config.RejectSymlinks(legacy); e != nil {
		return e
	}
	if st, e := os.Lstat(legacy); e == nil {
		if !st.Mode().IsRegular() {
			return errors.New("legacy run database is not regular")
		}
		db, e := sql.Open("sqlite", "file:"+legacy+"?mode=ro")
		if e != nil {
			return e
		}
		defer db.Close()
		var n int
		e = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='runs'").Scan(&n)
		if e != nil {
			return e
		}
		if n > 0 {
			rows, e := db.Query("SELECT payload FROM runs")
			if e != nil {
				return e
			}
			defer rows.Close()
			for rows.Next() {
				var p string
				if e = rows.Scan(&p); e != nil {
					return e
				}
				var v map[string]any
				if json.Unmarshal([]byte(p), &v) != nil {
					return errors.New("malformed legacy run payload requires human reconciliation")
				}
				phase, _ := v["phase"].(string)
				if phase != "ABANDONED" && phase != "CANCELED" && phase != "COMPLETED" {
					return errors.New("unfinished legacy runs require human reconciliation")
				}
			}
			if e = rows.Err(); e != nil {
				return e
			}
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	return nil
}

func acquireDispatcherLock(state string) (*os.File, error) {
	if e := config.RejectSymlinks(state); e != nil {
		return nil, e
	}
	if e := os.MkdirAll(state, 0700); e != nil {
		return nil, e
	}
	if st, e := os.Stat(state); e != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("state directory must be private")
	}
	p := filepath.Join(state, "dispatcher.lock")
	if e := config.RejectSymlinks(p); e != nil {
		return nil, e
	}
	fd, e := syscall.Open(p, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return nil, e
	}
	f := os.NewFile(uintptr(fd), p)
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("dispatcher.lock is not a regular file")
	}
	if st.Mode().Perm()&0077 != 0 {
		f.Close()
		return nil, errors.New("dispatcher.lock permissions are not private")
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		f.Close()
		return nil, errors.New("another dispatcher (including legacy) holds dispatcher.lock")
	}
	return f, nil
}
func mustGlob(p string) []string { x, _ := filepath.Glob(p); return x }
func interrupted(v map[string]any) bool {
	s, _ := v["state"].(string)
	return s == "running" || s == "recovery_required"
}
func sameCheckpoint(a, b map[string]any) bool {
	as, aok := a["state"].(string)
	bs, bok := b["state"].(string)
	if !aok || !bok || as != bs {
		return false
	}
	av, aok := a["run_id"].(string)
	bv, bok := b["run_id"].(string)
	_, aexists := a["run_id"]
	_, bexists := b["run_id"]
	if aexists || bexists {
		return aok && bok && av == bv
	}
	return true
}
func latestRun(state, name string) (map[string]any, bool, error) {
	p := filepath.Join(state, name)
	if e := config.RejectSymlinks(p); e != nil {
		return nil, false, e
	}
	st, e := os.Lstat(p)
	if os.IsNotExist(e) {
		return nil, false, nil
	}
	if e != nil {
		return nil, false, e
	}
	if !st.Mode().IsRegular() {
		return nil, false, errors.New("run database is not a regular file")
	}
	u := (&url.URL{Scheme: "file", Path: p})
	db, e := sql.Open("sqlite", u.String()+"?mode=ro")
	if e != nil {
		return nil, true, e
	}
	defer db.Close()
	var n int
	e = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='runs'").Scan(&n)
	if e != nil {
		return nil, true, e
	}
	if n == 0 {
		return nil, true, errors.New("run database schema is malformed")
	}
	var payload string
	e = db.QueryRow("SELECT payload FROM runs ORDER BY updated DESC,rowid DESC LIMIT 1").Scan(&payload)
	if e == sql.ErrNoRows {
		return map[string]any{}, true, nil
	}
	if e != nil {
		return nil, true, e
	}
	var v map[string]any
	if json.Unmarshal([]byte(payload), &v) != nil || v == nil {
		return nil, true, errors.New("latest run payload is malformed")
	}
	if _, ok := v["state"].(string); !ok {
		return nil, true, errors.New("latest run payload is malformed")
	}
	return v, true, nil
}

func verifyCompanion(profile string) error {
	c := filepath.Join(profile, "companion")
	home := filepath.Join(c, "home")
	cfg := filepath.Join(c, "config.yaml")
	bin := filepath.Join(c, "bin", "companion")
	for _, p := range []string{c, home, cfg, bin} {
		if e := config.RejectSymlinks(p); e != nil {
			return e
		}
	}
	for _, p := range []string{c, home} {
		if st, e := os.Lstat(p); e == nil {
			if !st.IsDir() || st.Mode().Perm()&0077 != 0 {
				return errors.New("Companion directories must be private")
			}
		} else if !os.IsNotExist(e) {
			return e
		}
	}
	exe := bin
	if st, e := os.Stat(exe); e != nil || !st.Mode().IsRegular() {
		exe, e = exec.LookPath("companion")
		if e != nil {
			return errors.New("Companion executable is required; install Companion v0.2.0 first. No managed files were changed")
		}
	}
	if st, e := os.Stat(cfg); e == nil {
		if !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
			return errors.New("Companion config is not a regular file")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "--home", home, "--config", cfg, "config", "get", "remote")
		out, e := cmd.Output()
		if e != nil || strings.TrimSpace(string(out)) != companionURL {
			return errors.New("Companion config uses a different or unverifiable remote; refusing to repoint")
		}
	} else if !os.IsNotExist(e) {
		return e
	} else if xs, e := os.ReadDir(home); e == nil && len(xs) > 0 {
		return errors.New("Companion home is nonempty without config; refusing to reuse unknown store")
	} else if e == nil {
		if st, se := os.Stat(home); se == nil && (!st.IsDir() || st.Mode().Perm()&0077 != 0) {
			return errors.New("Companion home must be a private directory")
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	return nil
}

func initializeCompanion(profile string) error {
	if e := verifyCompanion(profile); e != nil {
		return e
	}
	c := filepath.Join(profile, "companion")
	home := filepath.Join(c, "home")
	cfg := filepath.Join(c, "config.yaml")
	bin := filepath.Join(c, "bin", "companion")
	if e := os.MkdirAll(home, 0700); e != nil {
		return e
	}
	exe := bin
	if st, e := os.Stat(exe); e != nil || !st.Mode().IsRegular() {
		exe, e = exec.LookPath("companion")
		if e != nil {
			return errors.New("Companion executable unavailable")
		}
	}
	if _, e := os.Stat(cfg); os.IsNotExist(e) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "--home", home, "--config", cfg, "init", "--remote", companionURL)
		if out, e := cmd.CombinedOutput(); e != nil {
			return fmt.Errorf("Companion initialization failed and may have left partial Companion state; inspect the isolated companion directory before retrying: %s", strings.TrimSpace(string(out)))
		}
	} else if e != nil {
		return e
	}
	return nil
}
