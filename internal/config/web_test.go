package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sowerchurch/sower-ai-factory/internal/model"
)

func TestWebConfigAndValidation(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command("git", "init", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", b, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"model":"provider/name","timeout_seconds":20}`), 0600); err != nil {
		t.Fatal(err)
	}
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := model.Config{ProjectDir: dir, StateDir: state, TimeoutSeconds: 3600, MaxAttempts: 3}
	if err := LoadWeb(path, &cfg); err != nil {
		t.Fatal(err)
	}
	if err := PrepareWeb(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "provider/name" || cfg.TimeoutSeconds != 20 || cfg.TestCommand != "go test ./..." {
		t.Fatalf("config: %+v", cfg)
	}
	for _, tc := range []struct {
		model string
		valid bool
	}{
		{"", true},
		{"provider/model", true},
		{"openrouter/anthropic/claude-sonnet#variant", true},
		{"provider", false},
		{"/model", false},
		{"provider/", false},
		{"provider/#variant", false},
		{"provider/model#", false},
	} {
		t.Run("model="+tc.model, func(t *testing.T) {
			candidate := cfg
			candidate.Model = tc.model
			if err := PrepareWeb(&candidate); (err == nil) != tc.valid {
				t.Fatalf("model %q: %v", tc.model, err)
			}
		})
	}
	cfg.StateDir = filepath.Join(dir, "state")
	if err := PrepareWeb(&cfg); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("in-repo state: %v", err)
	}
	cfg.StateDir = state
	cfg.Listen = "0.0.0.0:8000"
	if err := PrepareWeb(&cfg); err == nil {
		t.Fatal("accepted external listener")
	}
	if err := os.WriteFile(path, []byte(`{"jira_project":"old"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := LoadWeb(path, &cfg); err == nil {
		t.Fatal("accepted legacy config")
	}
}
