package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
		CommandRunOnce: false, CommandStart: false, CommandStatus: false, CommandBackground: false, CommandWatch: false, CommandLogs: false, CommandCancel: false,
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

func TestBackgroundActionsAndOwnership(t *testing.T) {
	oldHome, oldXDG, oldOS, oldCtl := os.Getenv("HOME"), os.Getenv("XDG_CONFIG_HOME"), backgroundGOOS, backgroundSystemctl
	t.Cleanup(func() {
		os.Setenv("HOME", oldHome)
		os.Setenv("XDG_CONFIG_HOME", oldXDG)
		backgroundGOOS, backgroundSystemctl = oldOS, oldCtl
	})
	home := t.TempDir()
	os.Setenv("HOME", home)
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	profile := filepath.Join(home, "profile")
	units := filepath.Join(profile, "systemd")
	if err := os.MkdirAll(units, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"sower-ai-factory.service": "svc profile-one", "sower-ai-factory.timer": "timer profile-one"} {
		if err := os.WriteFile(filepath.Join(units, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	dst := filepath.Join(home, "xdg", "systemd", "user")
	if err := os.MkdirAll(dst, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"sower-ai-factory.service": "svc profile-one", "sower-ai-factory.timer": "timer profile-one"} {
		if err := os.WriteFile(filepath.Join(dst, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var calls [][]string
	backgroundGOOS = "linux"
	backgroundSystemctl = func(a ...string) ([]byte, error) {
		calls = append(calls, append([]string{}, a...))
		return []byte("ActiveState=inactive"), nil
	}
	invoke := func(action string) error {
		var out, stderr bytes.Buffer
		return Execute([]string{"background", action, "--profile", profile}, &out, &stderr)
	}
	if err := invoke("disable"); err != nil {
		t.Fatal(err)
	}
	calls = nil
	if err := os.Remove(filepath.Join(dst, "sower-ai-factory.timer")); err != nil {
		t.Fatal(err)
	}
	if err := invoke("disable"); err == nil || len(calls) != 0 {
		t.Fatalf("missing pair should not disable: err=%v calls=%v", err, calls)
	}
	if err := os.WriteFile(filepath.Join(dst, "sower-ai-factory.timer"), []byte("timer profile-one"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := invoke("disable"); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || strings.Join(calls[0], " ") != "--user disable --now sower-ai-factory.timer" {
		t.Fatalf("calls: %v", calls)
	}
	calls = nil
	if err := invoke("status"); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 {
		t.Fatalf("expected timer and service queries, got %v", calls)
	}
	if !strings.Contains(strings.Join(calls[0], " "), "NextElapseUSecMonotonic") {
		t.Fatalf("monotonic timer property missing: %v", calls[0])
	}
	// Neither action needs valid runtime configuration.
	if err := os.MkdirAll(filepath.Join(profile, "factory"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "factory", "runtime.json"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := invoke("status"); err != nil {
		t.Fatal(err)
	}
	if err := invoke("disable"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dst, "sower-ai-factory.timer")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(units, "sower-ai-factory.timer"), filepath.Join(dst, "sower-ai-factory.timer")); err != nil {
		t.Fatal(err)
	}
	if err := invoke("disable"); err == nil {
		t.Fatal("expected symlink ownership conflict")
	}
	backgroundGOOS = "darwin"
	if err := invoke("disable"); err == nil {
		t.Fatal("expected unsupported platform error")
	}
}

func TestBackgroundEnableFlow(t *testing.T) {
	if backgroundGOOS != "linux" {
		t.Skip("installed systemd units are generated only on Linux")
	}
	oldOS, oldCtl, oldDoc := backgroundGOOS, backgroundSystemctl, backgroundDoctor
	t.Cleanup(func() { backgroundGOOS, backgroundSystemctl, backgroundDoctor = oldOS, oldCtl, oldDoc })
	backgroundGOOS = "linux"
	var doctorBins []string
	backgroundDoctor = func(c config.Config) (map[string]any, bool) {
		doctorBins = append(doctorBins, c.OpenCodeBin)
		return map[string]any{"ready": true}, true
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	profile := filepath.Join(home, "profile")
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\numask 077\ncase \"$*\" in *'config get remote'*) echo 'https://github.com/sowerchurch/sower-ai-guardrails.git';; *' init '*) while [ $# -gt 0 ]; do if [ \"$1\" = --config ]; then shift; printf 'remote: https://github.com/sowerchurch/sower-ai-guardrails.git\\n' > \"$1\"; fi; shift; done;; esac\n"
	comp := filepath.Join(bin, "companion")
	if err := os.WriteFile(comp, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	opencode := filepath.Join(bin, "opencode")
	if err := os.WriteFile(opencode, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	var out, stderr bytes.Buffer
	if err := Execute([]string{"install", "--profile", profile}, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	rp := filepath.Join(profile, "factory", "runtime.json")
	b, _ := json.Marshal(map[string]any{"version": 1, "enabled": true, "auto_approve": true, "authorized_account_ids": []string{"operator"}, "project_dir": home, "unknown_extension": "preserve-me"})
	if err := os.WriteFile(rp, b, 0600); err != nil {
		t.Fatal(err)
	}
	calls := [][]string{}
	backgroundSystemctl = func(a ...string) ([]byte, error) { calls = append(calls, append([]string{}, a...)); return nil, nil }
	invoke := func(args ...string) error { out.Reset(); stderr.Reset(); return Execute(args, &out, &stderr) }
	if err := invoke("background", "--profile", profile, "enable"); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if len(calls) != 2 || strings.Join(calls[0], " ") != "--user daemon-reload" || strings.Join(calls[1], " ") != "--user enable --now sower-ai-factory.timer" {
		t.Fatalf("calls: %v", calls)
	}

	var persisted map[string]any
	if b, err := os.ReadFile(rp); err != nil {
		t.Fatal(err)
	} else if err := json.Unmarshal(b, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted["opencode_bin"] != opencode || persisted["unknown_extension"] != "preserve-me" {
		t.Fatalf("runtime config not pinned/preserved: %v", persisted)
	}
	if st, err := os.Stat(rp); err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("runtime mode: %v %v", st, err)
	}
	if len(doctorBins) != 1 || doctorBins[0] != opencode {
		t.Fatalf("doctor executable: %v", doctorBins)
	}
	// A service-manager-style PATH containing another OpenCode must not affect subsequent enables.
	servicePath := filepath.Join(home, "service-bin")
	if err := os.MkdirAll(servicePath, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(servicePath, "opencode"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", servicePath+string(os.PathListSeparator)+bin)

	if err := invoke("background", "enable", "--profile", profile); err != nil {
		t.Fatalf("repeat enable: %v", err)
	}
	if doctorBins[len(doctorBins)-1] != opencode {
		t.Fatalf("PATH overrode pinned executable: %v", doctorBins)
	}
	// An explicitly configured absolute executable is honored, too.
	custom := filepath.Join(home, "custom-opencode")
	if err := os.WriteFile(custom, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	b, _ = os.ReadFile(rp)
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	raw["opencode_bin"], _ = json.Marshal(custom)
	b, _ = json.Marshal(raw)
	if err := os.WriteFile(rp, b, 0600); err != nil {
		t.Fatal(err)
	}
	if err := invoke("background", "enable", "--profile", profile); err != nil {
		t.Fatal(err)
	}
	if doctorBins[len(doctorBins)-1] != custom {
		t.Fatalf("explicit path not honored: %v", doctorBins)
	}
	// Missing executable fails before config mutation or activation.
	missing := filepath.Join(home, "missing-opencode")
	raw["opencode_bin"], _ = json.Marshal(missing)
	b, _ = json.Marshal(raw)
	if err := os.WriteFile(rp, b, 0600); err != nil {
		t.Fatal(err)
	}
	beforeConfig, _ := os.ReadFile(rp)
	beforeCalls := len(calls)
	if err := invoke("background", "enable", "--profile", profile); err == nil || len(calls) != beforeCalls {
		t.Fatalf("missing executable: err=%v calls=%v", err, calls)
	}
	afterConfig, _ := os.ReadFile(rp)
	if !bytes.Equal(beforeConfig, afterConfig) {
		t.Fatal("missing executable mutated config")
	}
	raw["opencode_bin"], _ = json.Marshal(opencode)
	b, _ = json.Marshal(raw)
	if err := os.WriteFile(rp, b, 0600); err != nil {
		t.Fatal(err)
	}
	for _, failed := range []string{"daemon-reload", "enable"} {
		failDir := filepath.Join(home, "fail-"+failed)
		t.Setenv("XDG_CONFIG_HOME", failDir)
		backgroundSystemctl = func(a ...string) ([]byte, error) {
			joined := strings.Join(a, " ")
			if (failed == "daemon-reload" && joined == "--user daemon-reload") || (failed == "enable" && strings.Contains(joined, " enable --now ")) {
				return []byte("injected"), errors.New("injected failure")
			}
			return nil, nil
		}
		err := invoke("background", "enable", "--profile", profile)
		if err == nil || !strings.Contains(err.Error(), "systemctl") {
			t.Fatalf("%s failure: %v", failed, err)
		}
	}
	backgroundSystemctl = func(a ...string) ([]byte, error) { calls = append(calls, append([]string{}, a...)); return nil, nil }
	// Conflict discovered in timer must not publish the missing service.
	dir := filepath.Join(home, "other")
	t.Setenv("XDG_CONFIG_HOME", dir)
	userUnits := filepath.Join(dir, "systemd", "user")
	if err := os.MkdirAll(userUnits, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userUnits, "sower-ai-factory.timer"), []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := invoke("background", "enable", "--profile", profile); err == nil {
		t.Fatal("expected timer conflict")
	}
	if _, err := os.Lstat(filepath.Join(userUnits, "sower-ai-factory.service")); !os.IsNotExist(err) {
		t.Fatalf("service was installed before timer preflight: %v", err)
	}
	// Dangling symlink is rejected without creating its target.
	if err := os.Remove(filepath.Join(userUnits, "sower-ai-factory.timer")); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "dangling-target")
	if err := os.Symlink(target, filepath.Join(userUnits, "sower-ai-factory.timer")); err != nil {
		t.Fatal(err)
	}
	if err := invoke("background", "enable", "--profile", profile); err == nil {
		t.Fatal("expected dangling symlink conflict")
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("dangling target created: %v", err)
	}
	// Consent-disabled runtime never reaches systemd.
	if err := os.Remove(filepath.Join(userUnits, "sower-ai-factory.timer")); err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(map[string]any{"version": 1, "enabled": false, "auto_approve": false, "authorized_account_ids": []string{"operator"}, "project_dir": home})
	if err := os.WriteFile(rp, b, 0600); err != nil {
		t.Fatal(err)
	}
	before := len(calls)
	if err := invoke("background", "enable", "--profile", profile); err == nil || len(calls) != before {
		t.Fatalf("consent-disabled activation: err=%v calls=%v", err, calls)
	}
	// Exact historical timer with selected-profile service is safely upgraded.
	b, _ = json.Marshal(map[string]any{"version": 1, "enabled": true, "auto_approve": true, "authorized_account_ids": []string{"operator"}, "project_dir": home, "opencode_bin": opencode})
	if err := os.WriteFile(rp, b, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	userUnits = filepath.Join(home, "xdg", "systemd", "user")
	legacy := "[Unit]\nDescription=Schedule Sower AI Factory (manual user timer)\n\n[Timer]\nOnBootSec=10min\nOnUnitInactiveSec=15min\nAccuracySec=5min\nUnit=sower-ai-factory.service\n\n[Install]\nWantedBy=timers.target\n"
	if err := os.WriteFile(filepath.Join(userUnits, "sower-ai-factory.timer"), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	if err := invoke("background", "status", "--profile", profile); err != nil || strings.Contains(out.String(), "conflict") {
		t.Fatalf("legacy ownership status: %v %s", err, out.String())
	}
	if err := invoke("background", "disable", "--profile", profile); err != nil {
		t.Fatalf("legacy timer disable: %v", err)
	}
	serviceBytes, err := os.ReadFile(filepath.Join(profile, "systemd", "sower-ai-factory.service"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userUnits, "sower-ai-factory.service"), []byte("foreign profile"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := invoke("background", "enable", "--profile", profile); err == nil {
		t.Fatal("legacy timer with foreign service must not be upgraded")
	}
	if err := os.WriteFile(filepath.Join(userUnits, "sower-ai-factory.service"), serviceBytes, 0600); err != nil {
		t.Fatal(err)
	}
	calls = nil
	if err := invoke("background", "enable", "--profile", profile); err != nil {
		t.Fatalf("legacy timer upgrade: %v", err)
	}
	updated, err := os.ReadFile(filepath.Join(userUnits, "sower-ai-factory.timer"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(updated), "15min") || !strings.Contains(string(updated), "OnUnitInactiveSec=1min") {
		t.Fatalf("timer not upgraded: %s", updated)
	}
	if len(calls) != 3 || strings.Join(calls[2], " ") != "--user restart sower-ai-factory.timer" {
		t.Fatalf("upgrade systemctl calls: %v", calls)
	}
}

func TestPersistOpenCodeBinRejectsSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.json")
	if err := os.WriteFile(target, []byte(`{"preserve":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "runtime.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := persistOpenCodeBin(link, "/bin/opencode"); err == nil {
		t.Fatal("expected symlink rejection")
	}
	b, err := os.ReadFile(target)
	if err != nil || string(b) != `{"preserve":true}` {
		t.Fatalf("symlink target changed: %q %v", b, err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "absent"), link); err != nil {
		t.Fatal(err)
	}
	if err := persistOpenCodeBin(link, "/bin/opencode"); err == nil {
		t.Fatal("expected dangling symlink rejection")
	}

}

func TestBackgroundSystemctlFailureAndParser(t *testing.T) {
	oldOS, oldCtl := backgroundGOOS, backgroundSystemctl
	t.Cleanup(func() { backgroundGOOS, backgroundSystemctl = oldOS, oldCtl })
	backgroundGOOS = "linux"
	backgroundSystemctl = func(...string) ([]byte, error) { return []byte("no bus"), errors.New("failed") }
	var out, stderr bytes.Buffer
	if err := Execute([]string{"background", "status"}, &out, &stderr); err == nil || !strings.Contains(err.Error(), "systemctl status") {
		t.Fatalf("error: %v", err)
	}
	if err := Execute([]string{"background", "unknown"}, &out, &stderr); err == nil {
		t.Fatal("expected invalid action")
	}
	out.Reset()
	stderr.Reset()
	if err := Execute([]string{"background", "--help"}, &out, &stderr); err != nil || !strings.Contains(out.String()+stderr.String(), "enable|disable|status") {
		t.Fatalf("help: %v %q %q", err, out.String(), stderr.String())
	}
	backgroundGOOS = "darwin"
	if err := Execute([]string{"background", "status"}, &out, &stderr); err == nil || !strings.Contains(err.Error(), "only on Linux") {
		t.Fatalf("error: %v", err)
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
