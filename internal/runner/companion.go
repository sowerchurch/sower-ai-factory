package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const orgRemote = "https://github.com/sowerchurch/sower-ai-guardrails.git"

var orgDocs = []string{"org/standards/jira-task-prototyping.md", "org/standards/companion-first-agent-policy.md", "projects/sowerchurch/sower-monorepo/standards/project-agent-instructions.md"}

type companionSource struct {
	Remote     string   `json:"remote"`
	Revision   string   `json:"revision"`
	Documents  []string `json:"documents"`
	Executable string   `json:"executable"`
	Home       string   `json:"home"`
	Config     string   `json:"config"`
}

func bounded(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	b, e := cmd.Output()
	if ctx.Err() != nil {
		return "", errors.New("organization Companion verification/refresh timed out")
	}
	if e != nil {
		return "", e
	}
	return strings.TrimSpace(string(b)), nil
}
func verifyCompanion(profile string) (companionSource, error) {
	root := filepath.Join(profile, "companion")
	home := filepath.Join(root, "home")
	cfg := filepath.Join(root, "config.yaml")
	repo := filepath.Join(home, "main")
	exe := filepath.Join(root, "bin", "companion")
	for _, p := range []string{root, home, cfg, repo, exe} {
		if e := safe(p); e != nil {
			return companionSource{}, e
		}
	}
	if st, e := os.Stat(exe); e != nil || !st.Mode().IsRegular() {
		found, lookErr := exec.LookPath("companion")
		if lookErr != nil {
			return companionSource{}, errors.New("Companion is required; install the isolated factory Companion")
		}
		exe = found
	}
	if _, e := os.Stat(cfg); e != nil {
		return companionSource{}, errors.New("isolated Companion config is missing; run factory install")
	}
	out, e := bounded(exe, "--home", home, "--config", cfg, "config", "get", "remote")
	if e != nil {
		return companionSource{}, fmt.Errorf("could not verify isolated Companion: %w", e)
	}
	if out != orgRemote {
		return companionSource{}, errors.New("isolated Companion remote mismatch; refusing unexpected store")
	}
	origin, e := bounded("git", "-C", repo, "remote", "get-url", "origin")
	if e != nil || origin != orgRemote {
		return companionSource{}, errors.New("organization Companion clone origin mismatch")
	}
	status, e := bounded("git", "-C", repo, "status", "--porcelain")
	if e != nil || status != "" {
		return companionSource{}, errors.New("organization Companion store is dirty; refusing refresh")
	}
	if _, e = bounded(exe, "--home", home, "--config", cfg, "pull"); e != nil {
		return companionSource{}, fmt.Errorf("could not refresh organization Companion: %w", e)
	}
	status, e = bounded("git", "-C", repo, "status", "--porcelain")
	if e != nil || status != "" {
		return companionSource{}, errors.New("organization Companion store dirty after refresh")
	}
	rev, e := bounded("git", "-C", repo, "rev-parse", "HEAD")
	if e != nil {
		return companionSource{}, e
	}
	for _, name := range orgDocs {
		st, e := os.Stat(filepath.Join(repo, name))
		if e != nil || !st.Mode().IsRegular() {
			return companionSource{}, fmt.Errorf("organization policy document missing: %s", name)
		}
	}
	return companionSource{orgRemote, rev, orgDocs, exe, home, cfg}, nil
}
func mergedEnv(src companionSource) ([]string, error) {
	env := os.Environ()
	var raw string
	for _, item := range env {
		if strings.HasPrefix(item, "OPENCODE_CONFIG_CONTENT=") {
			raw = strings.TrimPrefix(item, "OPENCODE_CONFIG_CONTENT=")
			break
		}
	}
	obj := map[string]any{}
	if raw != "" {
		if e := json.Unmarshal([]byte(raw), &obj); e != nil {
			return nil, errors.New("inherited OPENCODE_CONFIG_CONTENT is invalid JSON")
		}
		if obj == nil {
			return nil, errors.New("inherited OPENCODE_CONFIG_CONTENT must be a JSON object")
		}
	}
	m, ok := obj["mcp"]
	if !ok {
		m = map[string]any{}
		obj["mcp"] = m
	}
	mcp, ok := m.(map[string]any)
	if !ok {
		return nil, errors.New("inherited OpenCode MCP config has conflicting shape")
	}
	s, ok := mcp["servers"]
	if !ok {
		s = map[string]any{}
		mcp["servers"] = s
	}
	servers, ok := s.(map[string]any)
	if !ok {
		return nil, errors.New("inherited OpenCode MCP servers has conflicting shape")
	}
	if old, found := servers["companion"]; found && old != nil {
		if _, ok = old.(map[string]any); !ok {
			return nil, errors.New("inherited Companion MCP has conflicting shape")
		}
	}
	servers["companion"] = map[string]any{"type": "local", "disabled": false, "command": []string{src.Executable, "--home", src.Home, "--config", src.Config, "mcp"}}
	b, e := json.Marshal(obj)
	if e != nil {
		return nil, e
	}
	out := make([]string, 0, len(env)+1)
	for _, v := range env {
		if !strings.HasPrefix(v, "OPENCODE_CONFIG_CONTENT=") {
			out = append(out, v)
		}
	}
	return append(out, "OPENCODE_CONFIG_CONTENT="+string(b)), nil
}
