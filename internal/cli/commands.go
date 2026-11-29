package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/sowerchurch/sower-ai-factory/internal/config"
	"github.com/sowerchurch/sower-ai-factory/internal/runner"
	"github.com/sowerchurch/sower-ai-factory/internal/setup"
)

var startDoctor = runner.Doctor
var startRun = runner.Run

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
