package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sowerchurch/sower-ai-factory/internal/config"
)

func TestHelpIsSuccess(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"status", "--help"}} {
		var out, errOut bytes.Buffer
		if err := Execute(args, &out, &errOut); err != nil {
			t.Fatalf("Execute(%v): %v", args, err)
		}
		if out.Len() == 0 && errOut.Len() == 0 {
			t.Fatalf("no help output for %v", args)
		}
	}
	var out, errOut bytes.Buffer
	if err := Execute([]string{"status", "--help"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "-json") || strings.Contains(errOut.String(), "account-id") {
		t.Fatalf("not command-specific help: %s", errOut.String())
	}
}

func TestStrictFlagsAndMalformedArguments(t *testing.T) {
	for _, args := range [][]string{{"status", "--enable"}, {"install", "--wat"}, {"status", "extra"}} {
		var out, stderr bytes.Buffer
		if err := Execute(args, &out, &stderr); err == nil {
			t.Errorf("expected rejection for %v", args)
		}
	}
}

func TestConfigProfileMismatchAndInstallConfigRejected(t *testing.T) {
	for _, args := range [][]string{{"status", "--profile", "/tmp/profile-a", "--config", "/tmp/profile-b/runtime.json"}, {"install", "--config", "/tmp/runtime.json"}} {
		var out, stderr bytes.Buffer
		err := Execute(args, &out, &stderr)
		if err == nil {
			t.Errorf("expected rejection for %v", args)
		}
	}
}

func TestIssuePositionalsAndFlagsAfterIssueParse(t *testing.T) {
	fs := flag.NewFlagSet(string(CommandRecover), flag.ContinueOnError)
	fs.String("reason", "", "")
	got := reorderPositionals([]string{"ISSUE-1", "--reason", "because"}, fs)
	if strings.Join(got, " ") != "--reason because ISSUE-1" {
		t.Fatalf("unexpected reordered args %v", got)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"cancel", "--issue", "A", "B"}, "not both"},
		{[]string{"cancel"}, "cancel requires one issue identifier"},
		{[]string{"recover", "ISSUE-1"}, "recover requires an issue identifier and --reason"},
		{[]string{"recover", "ISSUE-1", "--reason"}, "recover requires an issue identifier and --reason"},
	} {
		var out, stderr bytes.Buffer
		err := Execute(tc.args, &out, &stderr)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Execute(%v) error = %v, want %q", tc.args, err, tc.want)
		}
	}
	if _, err := os.Stat(home); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("validation created files in home: %v", entries)
	}
}

func TestVersion(t *testing.T) {
	var out, stderr bytes.Buffer
	if err := Execute([]string{"version"}, &out, &stderr, Options{Version: "test-version", Commit: "test-commit"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "test-version") {
		t.Fatalf("version output %q", out.String())
	}
}

func TestRegistryExtension(t *testing.T) {
	const extra Command = "test-command"
	commands := append(builtinCommands(), command{
		name: extra, aliases: []string{"test-alias"}, usage: "[--message TEXT]", positional: true,
		configure: func(fs *flag.FlagSet, i *invocation) {
			fs.StringVar(&i.reason, "message", "default", "test message")
		},
		run: func(i *invocation) error {
			_, err := fmt.Fprintln(i.out, i.reason)
			return err
		},
	})
	for _, name := range []string{string(extra), "test-alias"} {
		var out, stderr bytes.Buffer
		if err := executeCommands([]string{name, "--message", "works"}, &out, &stderr, Options{}, commands); err != nil {
			t.Fatal(err)
		}
		if out.String() != "works\n" {
			t.Fatalf("extension output: %q", out.String())
		}
	}
	for _, args := range [][]string{nil, {string(CommandHelp)}} {
		var out, stderr bytes.Buffer
		if err := executeCommands(args, &out, &stderr, Options{}, commands); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), string(extra)+" [--message TEXT]") {
			t.Fatalf("extension missing from help: %s", out.String())
		}
	}
}

func TestBuiltinRegistryCoverageAndAliases(t *testing.T) {
	want := map[Command]bool{
		CommandInstall: false, CommandCheck: false, CommandDoctor: false,
		CommandRunOnce: false, CommandStart: false, CommandStatus: false, CommandWatch: false, CommandLogs: false, CommandCancel: false,
		CommandRecover: false, CommandVersion: false, CommandHelp: false,
	}
	for _, c := range builtinCommands() {
		seen, ok := want[c.name]
		if !ok || seen || c.run == nil {
			t.Fatalf("invalid builtin registration: %s", c.name)
		}
		want[c.name] = true
		for _, name := range append([]string{string(c.name)}, c.aliases...) {
			var out, stderr bytes.Buffer
			if err := Execute([]string{name, "--help"}, &out, &stderr); err != nil {
				t.Fatalf("%s help: %v", name, err)
			}
		}
	}
	for name, seen := range want {
		if !seen {
			t.Errorf("unregistered enum: %s", name)
		}
	}
	for _, alias := range []string{"--version", "-version", string(CommandVersion)} {
		var out, stderr bytes.Buffer
		if err := Execute([]string{alias}, &out, &stderr, Options{Version: "v1", Commit: "abc"}); err != nil || out.String() != "sower-factory v1 (abc)\n" {
			t.Fatalf("version alias %s: output=%q err=%v", alias, out.String(), err)
		}
	}
}

func TestStartCLIFlow(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile")
	t.Setenv("HOME", t.TempDir())
	var out, stderr bytes.Buffer
	if err := Execute([]string{"start", "--profile", profile, "--config", filepath.Join(profile, "missing.json")}, &out, &stderr); err == nil || !strings.Contains(err.Error(), "--config") {
		t.Fatalf("start --config error = %v", err)
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("--config rejection mutated profile: %v", err)
	}

	// Seed Companion in the profile as setup.Install expects; this exercises
	// the real setup.Install -> Check -> config load path.
	companionDir := filepath.Join(profile, "companion", "bin")
	if err := os.MkdirAll(companionDir, 0700); err != nil {
		t.Fatal(err)
	}
	companion := filepath.Join(companionDir, "companion")
	script := "#!/bin/sh\numask 077\ncase \"$*\" in *'config get remote'*) echo 'https://github.com/sowerchurch/sower-ai-guardrails.git';; *' init '*) while [ $# -gt 0 ]; do if [ \"$1\" = --config ]; then shift; printf 'remote: https://github.com/sowerchurch/sower-ai-guardrails.git\\n' > \"$1\"; fi; shift; done;; esac\n"
	if err := os.WriteFile(companion, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", companionDir)
	called := 0
	oldDoctor, oldRun := startDoctor, startRun
	startDoctor = func(c config.Config) (map[string]any, bool) { return map[string]any{"ready": true}, true }
	startRun = func(_ context.Context, c config.Config, stdout io.Writer, progress ...io.Writer) error {
		called++
		return json.NewEncoder(stdout).Encode(map[string]any{"state": "completed"})
	}
	t.Cleanup(func() { startDoctor, startRun = oldDoctor, oldRun })
	out.Reset()
	stderr.Reset()
	err := Execute([]string{"start", "--profile", profile}, &out, &stderr)
	if err == nil || !strings.Contains(err.Error(), "--enable") || called != 0 {
		t.Fatalf("disabled start: err=%v launches=%d", err, called)
	}
	if out.Len() != 0 {
		t.Fatalf("setup chatter should not be stdout: %q", out.String())
	}
	if !strings.Contains(stderr.String(), "Preparing profile") {
		t.Fatalf("missing progress: %q", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(profile, "factory", "runtime.json")); err != nil {
		t.Fatalf("setup did not create config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(profile, "companion", "config.yaml"), []byte("remote: https://github.com/sowerchurch/sower-ai-guardrails.git\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(profile, "companion", "config.yaml"), 0600); err != nil {
		t.Fatal(err)
	}
	missingProfile := filepath.Join(t.TempDir(), "missing-prerequisite-profile")
	t.Setenv("PATH", "")
	out.Reset()
	stderr.Reset()
	if err := Execute([]string{"start", "--profile", missingProfile}, &out, &stderr); err == nil || called != 0 {
		t.Fatalf("missing prerequisite: err=%v launches=%d", err, called)
	}
	if _, err := os.Stat(filepath.Join(missingProfile, "factory", "runtime.json")); !os.IsNotExist(err) {
		t.Fatalf("missing prerequisite published runtime config: %v", err)
	}
	t.Setenv("PATH", companionDir)
	// Existing consent enables one bounded launch; no setup output goes to stdout.
	runtimeConfig := map[string]any{"version": 1, "enabled": true, "auto_approve": true, "authorized_account_ids": []string{"operator"}, "project_dir": t.TempDir()}
	b, _ := json.Marshal(runtimeConfig)
	if err := os.WriteFile(filepath.Join(profile, "factory", "runtime.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	stderr.Reset()
	if err := Execute([]string{"start", "--profile", profile}, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	if called != 1 || !strings.Contains(out.String(), `"state":"completed"`) {
		t.Fatalf("launches=%d stdout=%q", called, out.String())
	}
	if !strings.Contains(stderr.String(), "authentication is not verified") {
		t.Fatalf("offline status missing: %q", stderr.String())
	}
}

func TestUnknownAndDuplicateCommands(t *testing.T) {
	var out, stderr bytes.Buffer
	if err := Execute([]string{"unknown"}, &out, &stderr); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("unknown command: %v", err)
	}
	commands := builtinCommands()
	commands = append(commands, commands[0])
	if err := executeCommands([]string{string(CommandHelp)}, &out, &stderr, Options{}, commands); err == nil || !strings.Contains(err.Error(), "duplicate command") {
		t.Fatalf("duplicate registration: %v", err)
	}
}

func TestReorderPositionalsUsesFlagMetadata(t *testing.T) {
	for _, tc := range []struct {
		args          []string
		issue, reason string
		json          bool
	}{
		{[]string{"A", "--reason", "because", "--json"}, "A", "because", true},
		{[]string{"--reason=because", "A"}, "A", "because", false},
		{[]string{"--reason", "because", "--", "-A"}, "-A", "because", false},
	} {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		reason := fs.String("reason", "", "")
		json := fs.Bool("json", false, "")
		if err := fs.Parse(reorderPositionals(tc.args, fs)); err != nil {
			t.Fatal(err)
		}
		if fs.NArg() != 1 || fs.Arg(0) != tc.issue || *reason != tc.reason || *json != tc.json {
			t.Fatalf("parse(%v): args=%v reason=%q json=%v", tc.args, fs.Args(), *reason, *json)
		}
	}
}
