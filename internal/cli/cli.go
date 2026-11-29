package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sowerchurch/sower-ai-factory/internal/config"
)

type Options struct{ Version, Commit string }

// Command is the enum of built-in CLI command names.
type Command string

const (
	CommandInstall    Command = "install"
	CommandCheck      Command = "check"
	CommandDoctor     Command = "doctor"
	CommandRunOnce    Command = "run-once"
	CommandStart      Command = "start"
	CommandStatus     Command = "status"
	CommandBackground Command = "background"
	CommandWatch      Command = "watch"
	CommandLogs       Command = "logs"
	CommandCancel     Command = "cancel"
	CommandRecover    Command = "recover"
	CommandVersion    Command = "version"
	CommandHelp       Command = "help"
)

type command struct {
	name                         Command
	aliases                      []string
	usage                        string
	profile, runtime, positional bool
	configure                    func(*flag.FlagSet, *invocation)
	validate                     func(*invocation, []string) error
	run                          func(*invocation) error
}

type invocation struct {
	out, errOut                                          io.Writer
	build                                                Options
	commands                                             []command
	profile, configPath, account, project, issue, reason string
	enable, json, follow, stderr                         bool
	cfg                                                  config.Config
	backgroundAction                                     string
}

func Execute(args []string, out, errOut io.Writer, options ...Options) error {
	build := Options{Version: "dev", Commit: "unknown"}
	if len(options) != 0 {
		build = options[0]
	}
	return executeCommands(args, out, errOut, build, builtinCommands())
}

// Definitions own flags, validation and execution; dispatch is independent of
// the built-in command set.
func executeCommands(args []string, out, errOut io.Writer, build Options, commands []command) error {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return errors.New("supported platforms are Linux and macOS")
	}
	i := &invocation{out: out, errOut: errOut, build: build, commands: commands}
	if len(args) == 0 {
		usage(out, commands)
		return nil
	}
	registry := make(map[string]command)
	for _, c := range commands {
		for _, name := range append([]string{string(c.name)}, c.aliases...) {
			if _, exists := registry[name]; exists {
				return fmt.Errorf("duplicate command %q", name)
			}
			registry[name] = c
		}
	}
	c, ok := registry[args[0]]
	if !ok {
		return fmt.Errorf("unknown command %q (see --help)", args[0])
	}
	fs := flag.NewFlagSet(string(c.name), flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() {
		fmt.Fprintf(errOut, "Usage: sower-factory %s %s\n", c.name, c.usage)
		fs.PrintDefaults()
	}
	if c.profile {
		fs.StringVar(&i.profile, "profile", "", fmt.Sprintf("profile directory (defaults to %s)", defaultProfileHelp()))
		fs.StringVar(&i.configPath, "config", "", "runtime config path (defaults to <profile>/factory/runtime.json)")
	}
	if c.configure != nil {
		c.configure(fs, i)
	}
	remaining := args[1:]
	if c.positional {
		remaining = reorderPositionals(remaining, fs)
	}
	if err := fs.Parse(remaining); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if c.validate != nil {
		if err := c.validate(i, fs.Args()); err != nil {
			return err
		}
	} else if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if c.profile {
		if i.profile != "" && i.configPath != "" && !within(i.profile, i.configPath) {
			return errors.New("--config must be inside the --profile directory when both are supplied")
		}
		if i.profile == "" {
			var err error
			i.profile, err = config.DefaultProfile()
			if err != nil {
				return err
			}
		}
		if !c.runtime && i.configPath != "" {
			return fmt.Errorf("--config is not valid for %s; use --profile", c.name)
		}
	}
	if c.runtime {
		path := i.configPath
		if path == "" {
			path = filepath.Join(i.profile, "factory", "runtime.json")
		}
		cfg, err := config.Load(path)
		if err != nil {
			return err
		}
		if err := cfg.Validate(false); err != nil {
			return err
		}
		i.cfg = cfg
	}
	return c.run(i)
}

func defaultProfileHelp() string {
	p, err := config.DefaultProfile()
	if err != nil {
		return "the platform config directory/sower-ai-factory"
	}
	return p
}

func reorderPositionals(args []string, fs *flag.FlagSet) []string {
	var flags, pos []string
	endFlags := false
	for n := 0; n < len(args); n++ {
		a := args[n]
		if a == "--" && !endFlags {
			endFlags = true
			continue
		}
		if !endFlags && strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			f := fs.Lookup(strings.TrimLeft(a, "-"))
			if f != nil && !strings.Contains(a, "=") {
				boolean, ok := f.Value.(interface{ IsBoolFlag() bool })
				if (!ok || !boolean.IsBoolFlag()) && n+1 < len(args) && !strings.HasPrefix(args[n+1], "-") {
					flags = append(flags, args[n+1])
					n++
				}
			}
		} else {
			pos = append(pos, a)
		}
	}
	if endFlags {
		flags = append(flags, "--")
	}
	return append(flags, pos...)
}

func within(profile, path string) bool {
	p, err := filepath.Abs(profile)
	if err != nil {
		return false
	}
	q, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(p, q)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func printJSON(w io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(b))
	return err
}

func printMap(w io.Writer, m map[string]any) {
	for k, v := range m {
		fmt.Fprintf(w, "%s: %v\n", k, v)
	}
}

func usage(w io.Writer, commands []command) {
	fmt.Fprintln(w, "Usage: sower-factory <command> [flags]\nCommands:")
	for _, c := range commands {
		fmt.Fprintf(w, "  %s %s\n", c.name, c.usage)
	}
	fmt.Fprintln(w, "Common flags: --profile DIR; runtime commands also accept --config FILE\nInstall/check never activate a service. --enable consents only to automatic tools, not task approval.")
}
