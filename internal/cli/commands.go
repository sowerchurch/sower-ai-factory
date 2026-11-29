package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/sowerchurch/sower-ai-factory/internal/config"
	"github.com/sowerchurch/sower-ai-factory/internal/runner"
	"github.com/sowerchurch/sower-ai-factory/internal/setup"
)

var startDoctor = runner.Doctor
var startRun = runner.Run
var backgroundGOOS = runtime.GOOS
var backgroundDoctor = runner.Doctor
var backgroundSystemctl = func(args ...string) ([]byte, error) { return exec.Command("systemctl", args...).CombinedOutput() }

func builtinCommands() []command {
	return []command{
		{name: CommandInstall, usage: "[flags] [--account-id ID] [--project-dir DIR] [--enable]", profile: true,
			configure: func(fs *flag.FlagSet, i *invocation) {
				fs.StringVar(&i.account, "account-id", "", "account ID")
				fs.StringVar(&i.project, "project-dir", "", "project directory")
				fs.BoolVar(&i.enable, "enable", false, "consent to enabling automatic tools; does not approve tasks")
			}, run: install},
		{name: CommandCheck, usage: "[flags]", profile: true, run: check},
		{name: CommandStart, usage: "[flags] [--account-id ID] [--project-dir DIR] [--enable]", profile: true,
			configure: func(fs *flag.FlagSet, i *invocation) {
				fs.StringVar(&i.account, "account-id", "", "account ID")
				fs.StringVar(&i.project, "project-dir", "", "project directory")
				fs.BoolVar(&i.enable, "enable", false, "consent to enabling automatic tools; does not approve tasks")
			}, run: start},
		{name: CommandDoctor, usage: "[flags] [--json]", profile: true, runtime: true, configure: jsonFlag, run: doctor},
		{name: CommandRunOnce, usage: "[flags]", profile: true, runtime: true, run: runOnce},
		{name: CommandStatus, usage: "[flags] [--json]", profile: true, runtime: true, configure: jsonFlag, run: status},
		{name: CommandBackground, usage: "enable|disable|status [--profile DIR]", profile: true, positional: true, validate: validateBackground, run: background},
		{name: CommandWatch, usage: "[flags]", profile: true, runtime: true, run: watch},
		{name: CommandLogs, usage: "[flags] [--follow] [--stderr]", profile: true, runtime: true, configure: func(fs *flag.FlagSet, i *invocation) {
			fs.BoolVar(&i.follow, "follow", false, "follow current log")
			fs.BoolVar(&i.stderr, "stderr", false, "show diagnostics instead of JSON events")
		}, run: logs},
		{name: CommandCancel, usage: "[flags] ISSUE|run:ID", profile: true, runtime: true, positional: true,
			configure: issueFlag, validate: validateCancel, run: func(i *invocation) error {
				return runner.Cancel(i.cfg, i.issue)
			}},
		{name: CommandRecover, usage: "[flags] ISSUE|run:ID --reason TEXT", profile: true, runtime: true, positional: true,
			configure: func(fs *flag.FlagSet, i *invocation) {
				issueFlag(fs, i)
				fs.StringVar(&i.reason, "reason", "", "recovery reason")
			}, validate: validateRecover, run: func(i *invocation) error {
				return runner.Recover(i.cfg, i.issue, i.reason)
			}},
		{name: CommandVersion, aliases: []string{"--version", "-version"}, validate: func(_ *invocation, args []string) error {
			if len(args) != 0 {
				return errors.New("version does not accept arguments")
			}
			return nil
		}, run: func(i *invocation) error {
			_, err := fmt.Fprintf(i.out, "sower-factory %s (%s)\n", i.build.Version, i.build.Commit)
			return err
		}},
		{name: CommandHelp, aliases: []string{"-h", "--help"}, validate: func(_ *invocation, _ []string) error { return nil }, run: func(i *invocation) error {
			usage(i.out, i.commands)
			return nil
		}},
	}
}

func jsonFlag(fs *flag.FlagSet, i *invocation) {
	fs.BoolVar(&i.json, "json", false, "print as JSON")
}

func issueFlag(fs *flag.FlagSet, i *invocation) {
	fs.StringVar(&i.issue, "issue", "", "issue identifier or run:<run_id> (also accepted positionally)")
}

func resolveIssue(i *invocation, args []string) error {
	if i.issue != "" && len(args) != 0 {
		return errors.New("provide issue either positionally or with --issue, not both")
	}
	if i.issue == "" && len(args) == 1 {
		i.issue = args[0]
	}
	return nil
}

func validateCancel(i *invocation, args []string) error {
	if err := resolveIssue(i, args); err != nil {
		return err
	}
	if i.issue == "" || len(args) > 1 {
		return errors.New("cancel requires one issue identifier")
	}
	return nil
}

func validateRecover(i *invocation, args []string) error {
	if err := resolveIssue(i, args); err != nil {
		return err
	}
	if i.issue == "" || i.reason == "" || len(args) > 1 {
		return errors.New("recover requires an issue identifier and --reason")
	}
	return nil
}

func validateBackground(i *invocation, args []string) error {
	if len(args) != 1 {
		return errors.New("background requires enable, disable, or status")
	}
	switch args[0] {
	case "enable", "disable", "status":
		i.backgroundAction = args[0]
	default:
		return errors.New("background requires enable, disable, or status")
	}
	return nil
}

func background(i *invocation) error {
	if backgroundGOOS != "linux" {
		return errors.New("background scheduling is supported only on Linux with user systemd")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(home, ".config")
	}
	unitDir := filepath.Join(base, "systemd", "user")
	timer := filepath.Join(unitDir, "sower-ai-factory.timer")
	service := filepath.Join(unitDir, "sower-ai-factory.service")
	profile, err := filepath.Abs(i.profile)
	if err != nil {
		return err
	}
	installedService := filepath.Join(profile, "systemd", "sower-ai-factory.service")
	installedTimer := filepath.Join(profile, "systemd", "sower-ai-factory.timer")
	legacyTimerData := []byte("[Unit]\nDescription=Schedule Sower AI Factory (manual user timer)\n\n[Timer]\nOnBootSec=10min\nOnUnitInactiveSec=15min\nAccuracySec=5min\nUnit=sower-ai-factory.service\n\n[Install]\nWantedBy=timers.target\n")
	serviceData, err := os.ReadFile(installedService)
	if err != nil && i.backgroundAction == "enable" {
		return fmt.Errorf("installed service unit unavailable: %w", err)
	}
	timerData, timerErr := os.ReadFile(installedTimer)
	if timerErr != nil && i.backgroundAction == "enable" {
		return fmt.Errorf("installed timer unit unavailable: %w", timerErr)
	}
	ownership := func(path string, expected []byte) (bool, error) {
		st, e := os.Lstat(path)
		if os.IsNotExist(e) {
			return false, nil
		}
		if e != nil {
			return false, e
		}
		if !st.Mode().IsRegular() {
			return false, fmt.Errorf("unit path %s is not a regular file; refusing foreign symlink or file", path)
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return false, e
		}
		if string(b) != string(expected) {
			return false, fmt.Errorf("unit conflict at %s; refusing foreign or different-profile unit", path)
		}
		return true, nil
	}
	legacyTimerOwned := func() (bool, error) {
		ownedService, e := ownership(service, serviceData)
		if e != nil || !ownedService {
			return false, e
		}
		st, e := os.Lstat(timer)
		if os.IsNotExist(e) {
			return false, nil
		}
		if e != nil {
			return false, e
		}
		if !st.Mode().IsRegular() {
			return false, fmt.Errorf("unit path %s is not a regular file; refusing foreign symlink or file", timer)
		}
		b, e := os.ReadFile(timer)
		if e != nil {
			return false, e
		}
		return string(b) == string(legacyTimerData), nil
	}
	if i.backgroundAction == "status" {
		for n, p := range []string{service, timer} {
			expected := serviceData
			if n == 1 {
				expected = timerData
			}
			if expected == nil {
				fmt.Fprintf(i.out, "%s ownership: profile units unavailable\n", filepath.Base(p))
				continue
			}
			ok, e := ownership(p, expected)
			if n == 1 && e != nil {
				if legacy, legacyErr := legacyTimerOwned(); legacyErr == nil && legacy {
					ok, e = true, nil
				}
			}
			if e != nil {
				fmt.Fprintf(i.out, "%s ownership: conflict (%v)\n", filepath.Base(p), e)
			} else if ok {
				fmt.Fprintf(i.out, "%s ownership: selected profile\n", filepath.Base(p))
			} else {
				fmt.Fprintf(i.out, "%s ownership: not installed for selected profile\n", filepath.Base(p))
			}
		}
		for _, unit := range []string{"sower-ai-factory.timer", "sower-ai-factory.service"} {
			out, e := backgroundSystemctl("--user", "show", unit, "--property=LoadState,ActiveState,SubState,UnitFileState,NextElapseUSecRealtime,NextElapseUSecMonotonic")
			if e != nil {
				return fmt.Errorf("systemctl status %s failed: %w: %s", unit, e, strings.TrimSpace(string(out)))
			}
			fmt.Fprintf(i.out, "%s: %s\n", unit, strings.TrimSpace(string(out)))
		}
		return nil
	}
	if i.backgroundAction == "disable" {
		for n, p := range []string{service, timer} {
			expected := serviceData
			if n == 1 {
				expected = timerData
			}
			if expected == nil {
				return errors.New("cannot verify selected profile ownership; refusing to disable shared timer")
			}
			owned, e := ownership(p, expected)
			if n == 1 && e != nil {
				if legacy, legacyErr := legacyTimerOwned(); legacyErr == nil && legacy {
					owned, e = true, nil
				}
			}
			if e != nil {
				return e
			}
			if !owned {
				return fmt.Errorf("%s is not installed for selected profile; refusing to disable shared timer", filepath.Base(p))
			}
		}
		out, e := backgroundSystemctl("--user", "disable", "--now", "sower-ai-factory.timer")
		if e != nil {
			return fmt.Errorf("systemctl disable failed (units may remain active): %w: %s", e, strings.TrimSpace(string(out)))
		}
		fmt.Fprintln(i.out, "Background timer disabled.")
		return nil
	}
	if err := setup.Check(i.profile); err != nil {
		return fmt.Errorf("profile is not installed and ready: %w", err)
	}
	cfg, err := config.Load(filepath.Join(i.profile, "factory", "runtime.json"))
	if err != nil {
		return err
	}
	if err = cfg.Validate(false); err != nil {
		return err
	}
	if !cfg.Enabled || !cfg.AutoApprove {
		return errors.New("automatic tools are disabled; background enable does not grant consent (use install/start --enable explicitly)")
	}
	// Pin the executable selected in this invocation's environment before
	// systemd starts the service under its independently managed PATH.
	opencodeBin := cfg.OpenCodeBin
	if filepath.IsAbs(opencodeBin) {
		st, statErr := os.Stat(opencodeBin)
		if statErr != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 {
			return fmt.Errorf("configured opencode executable is unavailable: %s", opencodeBin)
		}
	} else {
		opencodeBin, err = exec.LookPath(opencodeBin)
		if err != nil {
			return fmt.Errorf("resolve opencode executable: %w", err)
		}
	}
	opencodeBin, err = filepath.Abs(opencodeBin)
	if err != nil {
		return err
	}
	cfg.OpenCodeBin = opencodeBin
	report, healthy := backgroundDoctor(cfg)
	if !healthy {
		return fmt.Errorf("doctor found issues; background timer was not enabled: %v", report)
	}
	// Preflight the pair before publishing either unit.
	serviceExists, err := ownership(service, serviceData)
	if err != nil {
		return err
	}
	timerExists, err := ownership(timer, timerData)
	legacyTimer := false
	if err != nil {
		legacyTimer, err = legacyTimerOwned()
		if err != nil {
			return err
		}
		if !legacyTimer {
			return fmt.Errorf("unit conflict at %s; refusing foreign or different-profile unit", timer)
		}
	}
	if !timerExists {
		legacyTimer, err = legacyTimerOwned()
		if err != nil {
			return err
		}
		if !legacyTimer {
			if _, e := os.Lstat(timer); e == nil {
				return fmt.Errorf("unit conflict at %s; refusing foreign or different-profile unit", timer)
			} else if !os.IsNotExist(e) {
				return e
			}
		}
	}
	if legacyTimer && !serviceExists {
		return errors.New("legacy timer is not owned by the selected profile; refusing replacement")
	}
	// Mutate only after both unit paths have passed conflict preflight.
	runtimePath := filepath.Join(i.profile, "factory", "runtime.json")
	if err = persistOpenCodeBin(runtimePath, opencodeBin); err != nil {
		return err
	}
	if err = os.MkdirAll(unitDir, 0700); err != nil {
		return err
	}
	for _, pair := range []struct {
		path   string
		data   []byte
		exists bool
	}{{service, serviceData, serviceExists}, {timer, timerData, timerExists || legacyTimer}} {
		if pair.path == timer && legacyTimer {
			if err := replaceLegacyTimer(timer, legacyTimerData, timerData); err != nil {
				return err
			}
			continue
		}
		if pair.exists {
			continue
		}
		f, e := os.OpenFile(pair.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return fmt.Errorf("install unit %s (activation may be partial): %w", filepath.Base(pair.path), e)
		}
		_, e = f.Write(pair.data)
		if e == nil {
			e = f.Sync()
		}
		ce := f.Close()
		if e == nil {
			e = ce
		}
		if e != nil {
			return fmt.Errorf("write unit %s: %w", filepath.Base(pair.path), e)
		}
	}
	argsList := [][]string{{"--user", "daemon-reload"}, {"--user", "enable", "--now", "sower-ai-factory.timer"}}
	if legacyTimer {
		argsList = append(argsList, []string{"--user", "restart", "sower-ai-factory.timer"})
	}
	for _, args := range argsList {
		out, e := backgroundSystemctl(args...)
		if e != nil {
			return fmt.Errorf("systemctl %s failed; activation may be partial: %w: %s", strings.Join(args[1:], " "), e, strings.TrimSpace(string(out)))
		}
	}
	fmt.Fprintf(i.out, "Background timer enabled (1-minute cadence); opencode=%s\n", opencodeBin)
	return nil
}

func replaceLegacyTimer(path string, legacy, replacement []byte) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("unit path %s is not a regular file; refusing foreign symlink or file", path)
	}
	current, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if string(current) != string(legacy) {
		return fmt.Errorf("unit changed at %s; refusing replacement", path)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".sower-ai-factory.timer-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(replacement)
	}
	if err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err == nil {
		err = ce
	}
	if err != nil {
		return err
	}
	st, err = os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		if err != nil {
			return err
		}
		return fmt.Errorf("unit path %s changed; refusing replacement", path)
	}
	current, err = os.ReadFile(path)
	if err != nil {
		return err
	}
	if string(current) != string(legacy) {
		return fmt.Errorf("unit changed at %s; refusing replacement", path)
	}
	return os.Rename(tmp, path)
}

func persistOpenCodeBin(path, bin string) error {
	if err := config.RejectSymlinks(path); err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(b, &fields); err != nil {
		return err
	}
	value, _ := json.Marshal(bin)
	fields["opencode_bin"] = value
	b, err = json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return err
	}
	if err = config.RejectSymlinks(path); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".runtime-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err == nil {
		err = ce
	}
	if err != nil {
		return err
	}
	if err = config.RejectSymlinks(path); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func install(i *invocation) error {
	if err := setup.Install(i.profile, setup.Options{AccountID: i.account, ProjectDir: i.project, Enable: i.enable}); err != nil {
		return err
	}
	fmt.Fprintln(i.out, "Installation complete; no service was activated.")
	return nil
}

func check(i *invocation) error {
	if err := setup.Check(i.profile); err != nil {
		return err
	}
	fmt.Fprintln(i.out, "Installation check passed.")
	return nil
}

func doctor(i *invocation) error {
	report, healthy := runner.Doctor(i.cfg)
	if i.json {
		if err := printJSON(i.out, report); err != nil {
			return err
		}
	} else {
		printMap(i.out, report)
		fmt.Fprintln(i.out, "Authentication status: offline; not verified.")
	}
	if !healthy {
		return errors.New("doctor found issues; unknown checks are not healthy")
	}
	return nil
}

func status(i *invocation) error {
	report, err := runner.Status(i.cfg)
	if err != nil {
		return err
	}
	if i.json {
		return printJSON(i.out, report)
	}
	printMap(i.out, report)
	return nil
}

func watch(i *invocation) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runner.Watch(ctx, i.cfg, i.out)
}
func logs(i *invocation) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runner.Logs(ctx, i.cfg, i.follow, i.stderr, i.out)
}

func runOnce(i *invocation) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runner.Run(ctx, i.cfg, i.out, i.errOut)
}

func start(i *invocation) error {
	fmt.Fprintln(i.errOut, "Preparing profile...")
	if err := setup.Install(i.profile, setup.Options{AccountID: i.account, ProjectDir: i.project, Enable: i.enable}); err != nil {
		return err
	}
	if err := setup.Check(i.profile); err != nil {
		return err
	}
	path := filepath.Join(i.profile, "factory", "runtime.json")
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	if err := cfg.Validate(false); err != nil {
		return err
	}
	if !cfg.Enabled || !cfg.AutoApprove {
		return errors.New("automatic tools are disabled; rerun start with --enable to explicitly consent (this does not approve tasks)")
	}
	i.cfg = cfg
	report, healthy := startDoctor(i.cfg)
	if !healthy {
		return fmt.Errorf("doctor found issues; unknown checks are not healthy: %v", report)
	}
	fmt.Fprintln(i.errOut, "Local readiness checks passed; model/MCP authentication is not verified.")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return startRun(ctx, i.cfg, i.out, i.errOut)
}
