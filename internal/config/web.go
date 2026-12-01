package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/sowerchurch/sower-ai-factory/internal/model"
	"github.com/sowerchurch/sower-ai-factory/internal/store"
)

func LoadWeb(path string, cfg *model.Config) error {
	if err := store.SafePath(path); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return errors.New("config must be a regular file under 1 MiB")
	}
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err = d.Decode(cfg); err != nil {
		return fmt.Errorf("invalid web config (legacy Jira configs are unsupported): %w", err)
	}
	var extra any
	if err = d.Decode(&extra); err != io.EOF {
		return errors.New("config must contain exactly one JSON object")
	}
	return nil
}

func PrepareWeb(cfg *model.Config) error {
	if cfg.ProjectDir == "" {
		cfg.ProjectDir = "."
	}
	project, err := filepath.Abs(cfg.ProjectDir)
	if err != nil {
		return err
	}
	project, err = filepath.EvalSymlinks(project)
	if err != nil {
		return fmt.Errorf("project directory: %w", err)
	}
	cmd := exec.Command("git", "-C", project, "rev-parse", "--show-toplevel")
	b, err := cmd.Output()
	if err != nil {
		return errors.New("project must be a Git repository root")
	}
	root, err := filepath.EvalSymlinks(strings.TrimSpace(string(b)))
	if err != nil {
		return err
	}
	if project != root {
		return errors.New("--project-dir must be the Git repository root")
	}
	cfg.ProjectDir = root
	if cfg.StateDir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		h := sha256.Sum256([]byte(root))
		cfg.StateDir = filepath.Join(base, "sower-ai-factory", "web", hex.EncodeToString(h[:]))
	}
	cfg.StateDir, err = filepath.Abs(cfg.StateDir)
	if err != nil {
		return err
	}
	if err = store.SafePath(cfg.StateDir); err != nil {
		return err
	}
	rel, err := filepath.Rel(root, cfg.StateDir)
	if err != nil {
		return err
	}
	if rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return errors.New("state directory must be outside the project repository")
	}
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:8787"
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil || port == "" {
		return errors.New("listen must be a loopback host and port")
	}
	ip := net.ParseIP(host)
	if !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
		return errors.New("listen must use a literal loopback address or localhost")
	}
	if cfg.OpenCodeBin == "" {
		cfg.OpenCodeBin = "opencode"
	}
	if cfg.TimeoutSeconds < 1 || cfg.TimeoutSeconds > 86400 {
		return errors.New("timeout must be between 1 and 86400 seconds")
	}
	if cfg.MaxAttempts < 1 || cfg.MaxAttempts > 5 {
		return errors.New("max-attempts must be between 1 and 5")
	}
	if cfg.OpenCodeURL != "" {
		u, e := url.Parse(cfg.OpenCodeURL)
		if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return errors.New("opencode-url must be an HTTP(S) URL without credentials")
		}
	}
	if cfg.Model != "" {
		provider, name, ok := strings.Cut(cfg.Model, "/")
		if !ok || provider == "" || name == "" {
			return errors.New("model must be provider/model[#variant]")
		}
		name, variant, hasVariant := strings.Cut(name, "#")
		if name == "" || (hasVariant && variant == "") {
			return errors.New("invalid model variant")
		}
	}
	if st, e := os.Stat(filepath.Join(root, "go.mod")); e == nil && st.Mode().IsRegular() {
		if cfg.TestCommand == "" {
			cfg.TestCommand = "go test ./..."
		}
		if cfg.QualityCommand == "" {
			cfg.QualityCommand = "go vet ./..."
		}
	}
	cfg.OpenCodeToken = os.Getenv("SOWER_OPENCODE_TOKEN")
	return nil
}
