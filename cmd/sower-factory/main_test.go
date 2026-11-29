package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHelpIsSuccess(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"status", "--help"}} {
		var out, errOut bytes.Buffer
		if err := execute(args, &out, &errOut); err != nil {
			t.Fatalf("execute(%v): %v", args, err)
		}
		if out.Len() == 0 && errOut.Len() == 0 {
			t.Fatalf("no help output for %v", args)
		}
	}
	var out, errOut bytes.Buffer
	if err := execute([]string{"status", "--help"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "-json") || strings.Contains(errOut.String(), "account-id") {
		t.Fatalf("not command-specific help: %s", errOut.String())
	}
}

func TestMigrationPreflight(t *testing.T) {
	home := t.TempDir()
	if err := migrationPreflight("linux", "", home); err != nil {
		t.Fatalf("clean install blocked: %v", err)
	}
	unitDir := filepath.Join(home, ".config", "systemd", "user")
	if err := os.MkdirAll(unitDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unitDir, "sower-ai-factory.service"), []byte("ExecStart=/usr/bin/python -m sower_factory"), 0600); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(home, "new-profile")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	var out, stderr bytes.Buffer
	err := execute([]string{"install", "--profile", profile}, &out, &stderr)
	if err == nil || !strings.Contains(err.Error(), "systemctl --user daemon-reload") {
		t.Fatalf("expected actionable block, got %v", err)
	}
	if _, e := os.Stat(profile); !os.IsNotExist(e) {
		t.Fatalf("preflight mutated profile: %v", e)
	}
	if err := migrationPreflight("darwin", "", home); err != nil {
		t.Fatalf("macOS preflight should bypass: %v", err)
	}
}

func TestStrictFlagsAndMalformedArguments(t *testing.T) {
	for _, args := range [][]string{{"status", "--enable"}, {"install", "--wat"}, {"status", "extra"}} {
		var out, stderr bytes.Buffer
		if err := execute(args, &out, &stderr); err == nil {
			t.Errorf("expected rejection for %v", args)
		}
	}
}

func TestConfigProfileMismatchAndInstallConfigRejected(t *testing.T) {
	for _, args := range [][]string{{"status", "--profile", "/tmp/profile-a", "--config", "/tmp/profile-b/runtime.json"}, {"install", "--config", "/tmp/runtime.json"}} {
		var out, stderr bytes.Buffer
		err := execute(args, &out, &stderr)
		if err == nil {
			t.Errorf("expected rejection for %v", args)
		}
	}
}

func TestIssuePositionalsAndFlagsAfterIssueParse(t *testing.T) {
	got := reorderPositionals([]string{"ISSUE-1", "--reason", "because"}, "recover")
	if strings.Join(got, " ") != "--reason because ISSUE-1" {
		t.Fatalf("unexpected reordered args %v", got)
	}
	var out, stderr bytes.Buffer
	if err := execute([]string{"cancel", "--issue", "A", "B"}, &out, &stderr); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("duplicate issue should reject, got %v", err)
	}
}

func TestVersion(t *testing.T) {
	var out, stderr bytes.Buffer
	if err := execute([]string{"version"}, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), version) {
		t.Fatalf("version output %q", out.String())
	}
}
