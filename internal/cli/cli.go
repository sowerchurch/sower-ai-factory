package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sowerchurch/sower-ai-factory/internal/config"
	"github.com/sowerchurch/sower-ai-factory/internal/jira"
	"github.com/sowerchurch/sower-ai-factory/internal/multica"
	"github.com/sowerchurch/sower-ai-factory/internal/store"
)

type Options struct{ Version, Commit string }

// httpClientForCLI is nil in production and lets same-package integration tests
// trust their local TLS fixtures without weakening production TLS verification.
var httpClientForCLI func() *http.Client

const helpText = `Usage: sower-factory <command> [flags]
Commands: sync, run, import ISSUE_ID, status, check, help, version
Flags: --config FILE (strict JSON {jira,multica}), --state-dir DIR, --interval seconds (run only)
Secrets are read only from SOWER_JIRA_TOKEN and SOWER_MULTICA_TOKEN or saved credentials.
Enabled sync/import requires Jira enabled with board_ids and Multica enabled with project;
configure both trigger_status and target_status for Multica completion transitions.`

func Execute(args []string, out, errOut io.Writer, options ...Options) error {
	b := Options{"dev", "unknown"}
	if len(options) > 0 {
		b = options[0]
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, e := fmt.Fprintln(out, helpText)
		return e
	}
	if args[0] == "version" || args[0] == "--version" {
		if len(args) != 1 {
			return errors.New("version accepts no arguments")
		}
		_, e := fmt.Fprintf(out, "sower-factory %s (%s)\n", b.Version, b.Commit)
		return e
	}
	cmd := args[0]
	if cmd != "sync" && cmd != "run" && cmd != "import" && cmd != "status" && cmd != "check" {
		return fmt.Errorf("unknown command %q (see help)", cmd)
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	for _, a := range args[1:] {
		if a == "--help" || a == "-h" {
			_, e := fmt.Fprintf(out, "Usage: sower-factory %s [flags]", cmd)
			if cmd == "import" {
				_, e = fmt.Fprintf(out, " ISSUE_ID")
			}
			if e == nil {
				_, e = fmt.Fprintln(out, "\nFlags: --config FILE --state-dir DIR")
			}
			return e
		}
	}
	configPath := ""
	stateDir := ""
	interval := 0
	fs.StringVar(&configPath, "config", "", "connector JSON config")
	fs.StringVar(&stateDir, "state-dir", "", "state directory")
	fs.IntVar(&interval, "interval", 0, "poll interval in seconds (run only)")
	if e := fs.Parse(args[1:]); e != nil {
		return errors.New("invalid command flags")
	}
	if cmd == "import" {
		if fs.NArg() != 1 {
			return errors.New("import requires exactly one ISSUE_ID")
		}
	} else if fs.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if cmd != "run" && interval != 0 {
		return errors.New("--interval is only valid for run")
	}
	if interval != 0 && (interval < 30 || interval > 86400) {
		return errors.New("interval must be between 30 and 86400 seconds")
	}
	defaultState := stateDir == ""
	if defaultState {
		base, e := os.UserConfigDir()
		if e != nil {
			return e
		}
		stateDir = filepath.Join(base, "sower-ai-factory", "connector")
	}
	stateDir, e := filepath.Abs(stateDir)
	if e != nil {
		return e
	}
	if e = store.SafePath(stateDir); e != nil {
		return e
	}
	if defaultState {
		base, _ := os.UserConfigDir()
		legacy, _ := filepath.Glob(filepath.Join(base, "sower-ai-factory", "web", "*", "web.sqlite3"))
		if len(legacy) > 0 && !fileExists(filepath.Join(stateDir, "web.sqlite3")) {
			profiles := make([]string, 0, len(legacy))
			for _, p := range legacy {
				profiles = append(profiles, filepath.Dir(p))
			}
			return fmt.Errorf("legacy web state detected; select the intended profile with --state-dir: %s", strings.Join(profiles, ", "))
		}
	}
	st, e := store.Open(stateDir)
	if e != nil {
		return e
	}
	defer st.Close()
	js := jira.New(st)
	if e = js.InitError(); e != nil {
		return errors.New("Jira state unavailable")
	}
	ms := multica.New(st, js)
	if httpClientForCLI != nil {
		client := httpClientForCLI()
		js.SetHTTPClient(client)
		ms.SetHTTPClient(client)
	}
	if cmd == "status" && configPath != "" {
		return errors.New("status is read-only and does not accept --config")
	}
	if configPath != "" {
		cf, err := config.LoadConnector(configPath)
		if err != nil {
			e = err
			return e
		}
		if tok := os.Getenv("SOWER_JIRA_TOKEN"); tok != "" {
			if _, e = js.SetToken(tok); e != nil {
				return e
			}
		}
		if tok := os.Getenv("SOWER_MULTICA_TOKEN"); tok != "" {
			if _, e = ms.SetToken(tok); e != nil {
				return e
			}
		}
		if _, e = js.Save(cf.Jira); e != nil {
			return e
		}
		if _, e = ms.SaveConfig(cf.Multica); e != nil {
			return e
		}
	} else {
		if cmd != "status" {
			if tok := os.Getenv("SOWER_JIRA_TOKEN"); tok != "" {
				if _, e = js.SetToken(tok); e != nil {
					return e
				}
			}
			if tok := os.Getenv("SOWER_MULTICA_TOKEN"); tok != "" {
				if _, e = ms.SetToken(tok); e != nil {
					return e
				}
			}
		}
	}
	if cmd == "status" {
		return json.NewEncoder(out).Encode(struct {
			Jira    jira.State    `json:"jira"`
			Multica multica.State `json:"multica"`
		}{js.Snapshot(), ms.Snapshot()})
	}
	validate := func() error {
		jc, mc := js.Snapshot().Config, ms.Snapshot().Config
		if !jc.Enabled || !mc.Enabled || len(jc.BoardIDs) == 0 || strings.TrimSpace(mc.Project) == "" {
			return errors.New("sync/import requires enabled Jira with board_ids and enabled Multica with project")
		}
		if strings.TrimSpace(mc.TriggerStatus) == "" || strings.TrimSpace(mc.TargetStatus) == "" {
			return errors.New("sync/import requires nonempty Multica trigger_status and target_status")
		}
		return nil
	}
	if cmd == "check" {
		if !js.Snapshot().Config.Enabled && !ms.Snapshot().Config.Enabled {
			return errors.New("integrations are not configured")
		}
		ctx, c := context.WithTimeout(context.Background(), 30*time.Second)
		defer c()
		jc := js.Snapshot().Config
		if jc.Enabled && (jc.SiteURL == "" || jc.Email == "" || !js.TokenConfigured() || len(jc.BoardIDs) == 0) {
			return errors.New("Jira connection is not configured")
		}
		if jc.Enabled {
			if err := js.TestConnection(ctx); err != nil {
				return errors.New("Jira connectivity check failed")
			}
		}
		if ms.Snapshot().Config.Enabled {
			if e = ms.TestConnection(ctx); e != nil {
				return errors.New("Multica connectivity check failed")
			}
		}
		_, e = fmt.Fprintln(out, "ok")
		return e
	}
	executeSync := func(ctx context.Context) error {
		if e := validate(); e != nil {
			return e
		}
		s := js.Sync(ctx)
		if s.Error != "" {
			return errors.New("Jira sync failed; Multica dispatch skipped")
		}
		m := ms.Sync(ctx)
		if m.Error != "" {
			return errors.New(m.Error)
		}
		for _, x := range m.Mappings {
			if x.EpicID != "" && x.ParentEpicID == "" {
				continue
			}
			if x.State != "created" {
				return fmt.Errorf("Multica issue %s requires attention (state %s): %s", x.IssueKey, x.State, x.Error)
			}
		}
		return nil
	}
	if cmd == "import" {
		if e = validate(); e != nil {
			return e
		}
		ctx, c := context.WithTimeout(context.Background(), 60*time.Second)
		defer c()
		s := js.Sync(ctx)
		if s.Error != "" {
			return errors.New("Jira sync failed; import skipped")
		}
		state, err := ms.Import(ctx, fs.Arg(0))
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(state)
	}
	if cmd == "sync" {
		ctx, c := context.WithTimeout(context.Background(), 60*time.Second)
		defer c()
		if err := executeSync(ctx); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(struct {
			Jira    jira.State    `json:"jira"`
			Multica multica.State `json:"multica"`
		}{js.Snapshot(), ms.Snapshot()})
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	first, cancel := context.WithTimeout(ctx, 60*time.Second)
	e = executeSync(first)
	cancel()
	if e != nil {
		return e
	}
	seconds := interval
	if seconds == 0 {
		seconds = js.Snapshot().Config.PollSeconds
		if ms.Snapshot().Config.PollSeconds > seconds {
			seconds = ms.Snapshot().Config.PollSeconds
		}
		if seconds < 30 {
			seconds = 60
		}
	}
	for {
		t := time.NewTimer(time.Duration(seconds) * time.Second)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
		c, cancel := context.WithTimeout(ctx, 60*time.Second)
		e = executeSync(c)
		cancel()
		if e != nil {
			return e
		}
	}
}
func fileExists(p string) bool { st, e := os.Stat(p); return e == nil && st.Mode().IsRegular() }
