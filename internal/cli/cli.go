// Package cli bootstraps the local factory application.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sowerchurch/sower-ai-factory/internal/config"
	"github.com/sowerchurch/sower-ai-factory/internal/factory"
	"github.com/sowerchurch/sower-ai-factory/internal/model"
	"github.com/sowerchurch/sower-ai-factory/internal/opencode"
	"github.com/sowerchurch/sower-ai-factory/internal/store"
	"github.com/sowerchurch/sower-ai-factory/internal/web"
)

type Options struct{ Version, Commit string }

func Execute(args []string, out, errOut io.Writer, options ...Options) error {
	build := Options{"dev", "unknown"}
	if len(options) > 0 {
		build = options[0]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(out, "Usage: sower-factory web [flags]\nCommands: web, help, version")
		return err
	}
	if args[0] == "version" || args[0] == "--version" || args[0] == "-version" {
		if len(args) != 1 {
			return errors.New("version accepts no arguments")
		}
		_, err := fmt.Fprintf(out, "sower-factory %s (%s)\n", build.Version, build.Commit)
		return err
	}
	if args[0] != "web" {
		return fmt.Errorf("unknown command %q (see --help)", args[0])
	}
	fs := flag.NewFlagSet("web", flag.ContinueOnError)
	fs.SetOutput(errOut)
	var flags model.Config
	var path string
	fs.StringVar(&flags.ProjectDir, "project-dir", "", "Git repository root")
	fs.StringVar(&flags.Listen, "listen", "", "loopback listener")
	fs.StringVar(&flags.StateDir, "state-dir", "", "private state directory")
	fs.StringVar(&path, "config", "", "web JSON configuration")
	fs.StringVar(&flags.OpenCodeURL, "opencode-url", "", "OpenCode server URL")
	fs.StringVar(&flags.OpenCodeBin, "opencode-bin", "", "OpenCode executable")
	fs.StringVar(&flags.Model, "model", "", "provider/model")
	fs.StringVar(&flags.TestCommand, "test-command", "", "test command")
	fs.StringVar(&flags.QualityCommand, "quality-command", "", "quality command")
	fs.IntVar(&flags.TimeoutSeconds, "timeout", 0, "run timeout in seconds")
	fs.IntVar(&flags.MaxAttempts, "max-attempts", 0, "maximum attempts")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	cfg := model.Config{Listen: "127.0.0.1:8787", OpenCodeBin: "opencode", TimeoutSeconds: 3600, MaxAttempts: 3}
	if path != "" {
		if err := config.LoadWeb(path, &cfg); err != nil {
			return err
		}
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "project-dir":
			cfg.ProjectDir = flags.ProjectDir
		case "listen":
			cfg.Listen = flags.Listen
		case "state-dir":
			cfg.StateDir = flags.StateDir
		case "opencode-url":
			cfg.OpenCodeURL = flags.OpenCodeURL
		case "opencode-bin":
			cfg.OpenCodeBin = flags.OpenCodeBin
		case "model":
			cfg.Model = flags.Model
		case "test-command":
			cfg.TestCommand = flags.TestCommand
		case "quality-command":
			cfg.QualityCommand = flags.QualityCommand
		case "timeout":
			cfg.TimeoutSeconds = flags.TimeoutSeconds
		case "max-attempts":
			cfg.MaxAttempts = flags.MaxAttempts
		}
	})
	if err := config.PrepareWeb(&cfg); err != nil {
		return err
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "test-command":
			cfg.TestCommand = flags.TestCommand
		case "quality-command":
			cfg.QualityCommand = flags.QualityCommand
		}
	})
	return serve(cfg, build.Version, out)
}

func serve(cfg model.Config, version string, out io.Writer) (result error) {
	lock, err := repositoryLock(cfg)
	if err != nil {
		return err
	}
	defer func() {
		if e := lock.Close(); result == nil {
			result = e
		}
	}()
	st, err := store.Open(cfg.StateDir)
	if err != nil {
		return err
	}
	defer func() {
		if e := st.Close(); result == nil {
			result = e
		}
	}()
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	runtime := opencode.New(opencode.Config{URL: cfg.OpenCodeURL, Token: cfg.OpenCodeToken, Binary: cfg.OpenCodeBin, Directory: cfg.ProjectDir})
	engine, err := factory.New(context.Background(), cfg, st, runtime)
	if err != nil {
		return err
	}
	defer func() {
		if e := engine.Close(); result == nil {
			result = e
		}
	}()
	server := &http.Server{Handler: web.New(cfg, version, engine, st, runtime, listener.Addr()), ReadHeaderTimeout: 5 * time.Second}
	if _, err = fmt.Fprintf(out, "http://%s\n", listener.Addr()); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	select {
	case err = <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err = server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return err
		}
		err = <-done
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

func repositoryLock(cfg model.Config) (*os.File, error) {
	b, err := exec.Command("git", "-C", cfg.ProjectDir, "rev-parse", "--git-path", "sower-factory-web.lock").Output()
	if err != nil {
		return nil, fmt.Errorf("git lock path: %w", err)
	}
	path := strings.TrimSpace(string(b))
	if !filepath.IsAbs(path) {
		path = filepath.Join(cfg.ProjectDir, path)
	}
	if err = store.SafePath(path); err != nil {
		return nil, err
	}
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	fail := func(e error) (*os.File, error) { f.Close(); return nil, e }
	st, err := f.Stat()
	if err != nil {
		return fail(err)
	}
	if !st.Mode().IsRegular() {
		return fail(errors.New("repository lock must be a regular file"))
	}
	if stat, ok := st.Sys().(*syscall.Stat_t); ok && stat.Nlink != 1 {
		return fail(errors.New("repository lock must not be hard linked"))
	}
	if err = f.Chmod(0600); err != nil {
		return fail(err)
	}
	if err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fail(errors.New("another sower-factory web process holds the repository lock"))
	}
	old, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return fail(err)
	}
	if len(old) > 4096 {
		return fail(errors.New("invalid repository lock identity"))
	}
	previous := strings.TrimSpace(string(old))
	if previous != "" && previous != cfg.StateDir {
		if !filepath.IsAbs(previous) {
			return fail(errors.New("unknown previous state directory; use the original --state-dir"))
		}
		if err = store.SafePath(previous); err != nil {
			return fail(fmt.Errorf("previous state directory: %w", err))
		}
		if st, e := os.Lstat(filepath.Join(previous, "web.sqlite3")); e != nil || !st.Mode().IsRegular() {
			return fail(fmt.Errorf("previous state unavailable; restart with --state-dir %s", previous))
		}
		prior, e := store.Open(previous)
		if e != nil {
			return fail(fmt.Errorf("cannot inspect previous --state-dir %s: %w", previous, e))
		}
		runs, e := prior.List()
		closeErr := prior.Close()
		if e == nil {
			e = closeErr
		}
		if e != nil {
			return fail(e)
		}
		for _, r := range runs {
			if r.Status == "running" || r.Status == "waiting_for_connection" {
				return fail(fmt.Errorf("previous run may be active; restart with --state-dir %s", previous))
			}
		}
	}
	if _, err = f.Seek(0, 0); err != nil {
		return fail(err)
	}
	if _, err = f.WriteString(cfg.StateDir + "\n"); err != nil {
		return fail(err)
	}
	if err = f.Truncate(int64(len(cfg.StateDir) + 1)); err != nil {
		return fail(err)
	}
	if err = f.Sync(); err != nil {
		return fail(err)
	}
	return f, nil
}
