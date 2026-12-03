package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sowerchurch/sower-ai-factory/internal/model"
	"github.com/sowerchurch/sower-ai-factory/internal/store"
)

func repo(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command("git", "init", d).CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", b, err)
	}
	return d
}
func TestHelpVersionAndFlags(t *testing.T) {
	var out, errOut bytes.Buffer
	if err := Execute([]string{"--help"}, &out, &errOut); err != nil || !strings.Contains(out.String(), "web") || strings.Contains(out.String(), "run-once") {
		t.Fatalf("help: %s %v", out.String(), err)
	}
	out.Reset()
	if err := Execute([]string{"version"}, &out, &errOut, Options{"1", "abc"}); err != nil || !strings.Contains(out.String(), "1 (abc)") {
		t.Fatalf("version: %s %v", out.String(), err)
	}
	if err := Execute([]string{"start"}, &out, &errOut); err == nil {
		t.Fatal("legacy command accepted")
	}
	d := repo(t)
	p := filepath.Join(d, "config.json")
	if err := os.WriteFile(p, []byte(`{"timeout_seconds":0,"model":"invalid"}`), 0600); err != nil {
		t.Fatal(err)
	}
	err := Execute([]string{"web", "--project-dir", d, "--config", p, "--timeout", "1"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("flag precedence: %v", err)
	}
	err = Execute([]string{"web", "--project-dir", d, "--config", p}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("config timeout ignored: %v", err)
	}
	if err = Execute([]string{"web", "--project-dir", d, "--listen", "0.0.0.0:0"}, &out, &errOut); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("listen: %v", err)
	}
}
func TestRepositoryLockAndPreviousState(t *testing.T) {
	d := repo(t)
	first := filepath.Join(d, "first")
	second := filepath.Join(d, "second")
	s, err := store.Open(first)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Save(model.Run{ID: "run1", Status: "running"}, model.Event{Type: "start"}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	cfg := model.Config{ProjectDir: d, StateDir: first}
	l, err := repositoryLock(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repositoryLock(cfg); err == nil {
		t.Fatal("duplicate lock accepted")
	}
	l.Close()
	cfg.StateDir = second
	if _, err = repositoryLock(cfg); err == nil || !strings.Contains(err.Error(), first) {
		t.Fatalf("orphaned state accepted: %v", err)
	}
	s, err = store.Open(first)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Save(model.Run{ID: "run1", Status: "waiting_for_connection"}, model.Event{Type: "waiting"}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err = repositoryLock(cfg); err == nil || !strings.Contains(err.Error(), first) {
		t.Fatalf("waiting run allowed new state directory: %v", err)
	}
	s, err = store.Open(first)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Save(model.Run{ID: "run1", Status: "done"}, model.Event{Type: "done"}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	l, err = repositoryLock(cfg)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
}
