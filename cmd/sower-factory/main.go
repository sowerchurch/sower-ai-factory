package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/sowerchurch/sower-ai-factory/internal/config"
	"github.com/sowerchurch/sower-ai-factory/internal/runner"
	"github.com/sowerchurch/sower-ai-factory/internal/setup"
)

var version = "dev"
var commit = "unknown"

func main() {
	if err := execute(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "sower-factory:", err)
		os.Exit(1)
	}
}

func execute(args []string, out, errOut io.Writer) error {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return fmt.Errorf("supported platforms are Linux and macOS")
	}
	if len(args) == 0 {
		usage(out)
		return nil
	}
	if args[0] == "--version" || args[0] == "-version" || args[0] == "version" {
		if len(args) > 1 {
			return errors.New("version does not accept arguments")
		}
		fmt.Fprintf(out, "sower-factory %s (%s)\n", version, commit)
		return nil
	}
	cmd := args[0]
	switch cmd {
	case "install", "check", "doctor", "run-once", "status", "cancel", "recover", "help", "-h", "--help":
	default:
		return fmt.Errorf("unknown command %q (see --help)", cmd)
	}
	if cmd == "help" || cmd == "-h" || cmd == "--help" {
		usage(out)
		return nil
	}
	args = reorderPositionals(args[1:], cmd)
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() {
		fmt.Fprintf(errOut, "Usage: sower-factory %s %s\n", cmd, commandUsage(cmd))
		fs.PrintDefaults()
	}
	profileFlag, configFlag := new(string), new(string)
	account, project, reason, issue := new(string), new(string), new(string), new(string)
	enable, jsonOut := new(bool), new(bool)
	fs.StringVar(profileFlag, "profile", "", fmt.Sprintf("profile directory (defaults to %s)", defaultProfileHelp()))
	fs.StringVar(configFlag, "config", "", "runtime config path (defaults to <profile>/factory/runtime.json)")
	if cmd == "install" {
		fs.StringVar(account, "account-id", "", "account ID")
		fs.StringVar(project, "project-dir", "", "project directory")
		fs.BoolVar(enable, "enable", false, "consent to enabling automatic tools; does not approve tasks")
	}
	if cmd == "status" || cmd == "doctor" {
		fs.BoolVar(jsonOut, "json", false, "print as JSON")
	}
	if cmd == "cancel" {
		fs.StringVar(issue, "issue", "", "issue identifier or run:<run_id> (also accepted positionally)")
	}
	if cmd == "recover" {
		fs.StringVar(issue, "issue", "", "issue identifier or run:<run_id> (also accepted positionally)")
		fs.StringVar(reason, "reason", "", "recovery reason")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 && cmd != "cancel" && cmd != "recover" {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if *profileFlag != "" && *configFlag != "" && !within(*profileFlag, *configFlag) {
		return errors.New("--config must be inside the --profile directory when both are supplied")
	}
	profile := *profileFlag
	if profile == "" {
		var e error
		profile, e = config.DefaultProfile()
		if e != nil {
			return e
		}
	}
	if cmd == "install" || cmd == "check" {
		if *configFlag != "" {
			return errors.New("--config is not valid for install/check; use --profile")
		}
		if cmd == "check" {
			if err := setup.Check(profile); err != nil {
				return err
			}
			fmt.Fprintln(out, "Installation check passed.")
			return nil
		}
		if err := preflightMigration(); err != nil {
			return err
		}
		if err := setup.Install(profile, setup.Options{AccountID: *account, ProjectDir: *project, Enable: *enable}); err != nil {
			return err
		}
		fmt.Fprintln(out, "Installation complete; no service was activated.")
		return nil
	}
	path := *configFlag
	if path == "" {
		path = filepath.Join(profile, "factory", "runtime.json")
	}
	cfg, e := config.Load(path)
	if e != nil {
		return e
	}
	if e = cfg.Validate(false); e != nil {
		return e
	}
	switch cmd {
	case "doctor":
		report, healthy := runner.Doctor(cfg)
		if *jsonOut {
			if e := printJSON(out, report); e != nil {
				return e
			}
		} else {
			printMap(out, report)
			fmt.Fprintln(out, "Authentication status: offline; not verified.")
		}
		if !healthy {
			return errors.New("doctor found issues; unknown checks are not healthy")
		}
		return nil
	case "status":
		report, e := runner.Status(cfg)
		if e != nil {
			return e
		}
		if *jsonOut {
			return printJSON(out, report)
		}
		printMap(out, report)
		return nil
	case "cancel":
		if *issue != "" && len(fs.Args()) != 0 {
			return errors.New("provide issue either positionally or with --issue, not both")
		}
		if *issue == "" && len(fs.Args()) == 1 {
			*issue = fs.Arg(0)
		}
		if *issue == "" || len(fs.Args()) > 1 {
			return errors.New("cancel requires one issue identifier")
		}
		return runner.Cancel(cfg, *issue)
	case "recover":
		if *issue != "" && len(fs.Args()) != 0 {
			return errors.New("provide issue either positionally or with --issue, not both")
		}
		if *issue == "" && len(fs.Args()) == 1 {
			*issue = fs.Arg(0)
		}
		if *issue == "" || *reason == "" || len(fs.Args()) > 1 {
			return errors.New("recover requires an issue identifier and --reason")
		}
		return runner.Recover(cfg, *issue, *reason)
	case "run-once":
		if err := preflightMigration(); err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runner.Run(ctx, cfg, out)
	}
	return nil
}

func preflightMigration() error {
	home, e := os.UserHomeDir()
	if e != nil {
		return e
	}
	return migrationPreflight(runtime.GOOS, os.Getenv("XDG_CONFIG_HOME"), home)
}

func defaultProfileHelp() string {
	p, e := config.DefaultProfile()
	if e != nil {
		return "the platform config directory/sower-ai-factory"
	}
	return p
}
func commandUsage(cmd string) string {
	switch cmd {
	case "install":
		return "[flags] [--account-id ID] [--project-dir DIR] [--enable]"
	case "cancel":
		return "[flags] ISSUE"
	case "recover":
		return "[flags] ISSUE --reason TEXT"
	default:
		return "[flags]"
	}
}
func reorderPositionals(args []string, cmd string) []string {
	if cmd != "cancel" && cmd != "recover" {
		return args
	}
	var flags, pos []string
	endFlags := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			knownValue := name == "profile" || name == "config" || name == "issue" || name == "reason"
			if knownValue && !strings.Contains(a, "=") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				flags = append(flags, args[i+1])
				i++
			}
		} else {
			pos = append(pos, a)
		}
	}
	return append(flags, pos...)
}

func within(profile, path string) bool {
	p, e := filepath.Abs(profile)
	if e != nil {
		return false
	}
	q, e := filepath.Abs(path)
	if e != nil {
		return false
	}
	rel, e := filepath.Rel(p, q)
	return e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
func printJSON(w io.Writer, v any) error {
	b, e := json.MarshalIndent(v, "", "  ")
	if e != nil {
		return e
	}
	_, e = fmt.Fprintln(w, string(b))
	return e
}
func printMap(w io.Writer, m map[string]any) {
	for k, v := range m {
		fmt.Fprintf(w, "%s: %v\n", k, v)
	}
}
func usage(w io.Writer) {
	fmt.Fprintln(w, `Usage: sower-factory <command> [flags]
Commands: install, check, doctor, run-once, status, cancel, recover, version
Common flags: --profile DIR; runtime commands also accept --config FILE
install flags: [--account-id ID] [--project-dir DIR] [--enable]
status/doctor: --json
cancel ISSUE|run:ID; recover ISSUE|run:ID --reason TEXT
Install/check never activate a service. --enable consents only to automatic tools, not task approval.`)
}
