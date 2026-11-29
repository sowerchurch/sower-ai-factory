package setup

import (
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/sowerchurch/sower-ai-factory/internal/config"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func TestBundledGuardrailsAllowOnlyNamedQAWaivers(t *testing.T) {
	b, err := bundle.ReadFile("templates/opencode/guardrails.txt")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, phrase := range []string{"Quality gate waivers", "delivery-stop/verdict rule", "failed/unknown", "independent review of the actual final commit", "readiness change", "An unrun waived check remains unknown"} {
		if !strings.Contains(s, phrase) {
			t.Errorf("guardrails missing %q", phrase)
		}
	}
	if strings.Contains(s, "All factory fixes must be generic and Jira-task agnostic. Never inject a\n  Task-specific rule") {
		t.Fatal("legacy blanket prohibition conflicts with explicit waiver rule")
	}
}

func TestCheckRecoveryOnlyAllowsExactNoLaunchMarker(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cp      map[string]any
		wantErr bool
	}{
		{"valid", map[string]any{"state": "launch_failed", "launch_stage": "start_failed_no_child", "run_id": "r"}, false},
		{"pending", map[string]any{"state": "launch_failed", "launch_stage": "spawn_pending", "run_id": "r"}, true},
		{"identity", map[string]any{"state": "launch_failed", "launch_stage": "start_failed_no_child", "identity": map[string]any{}, "run_id": "r"}, true},
		{"uncertain", map[string]any{"state": "launch_failed", "launch_stage": "start_failed_no_child", "uncertain_launch": "false", "run_id": "r"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := t.TempDir()
			b, _ := json.Marshal(tc.cp)
			if err := os.WriteFile(filepath.Join(d, "checkpoint.json"), b, 0600); err != nil {
				t.Fatal(err)
			}
			err := checkRecovery(d, "/tmp/profile 'quoted", "/tmp/custom config.json")
			if (err != nil) != tc.wantErr {
				t.Fatalf("checkRecovery err=%v wantErr=%v", err, tc.wantErr)
			}
			if err != nil && (!strings.Contains(err.Error(), "sower-factory status --config '/tmp/custom config.json' --json") || !strings.Contains(err.Error(), "sower-factory logs --config '/tmp/custom config.json' --stderr") || !strings.Contains(err.Error(), "'run:r'")) {
				t.Fatalf("non-actionable diagnostic: %v", err)
			}
		})
	}
}

func fakeCompanion(t *testing.T, profile string) {
	t.Helper()
	d := filepath.Join(profile, "companion", "bin")
	os.MkdirAll(d, 0700)
	p := filepath.Join(d, "companion")
	script := "#!/bin/sh\ncase \"$*\" in *'config get remote'*) echo '" + companionURL + "';; *' init '*) while [ $# -gt 0 ]; do if [ \"$1\" = --config ]; then shift; printf 'remote: " + companionURL + "\\n' > \"$1\"; chmod 600 \"$1\"; fi; shift; done;; esac\n"
	if e := os.WriteFile(p, []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
}

func TestInstallRejectsActiveLockAndAuthoritativeDBConflict(t *testing.T) {
	effectiveUID = func() int { return 501 }
	defer func() { effectiveUID = os.Geteuid }()
	for _, withDB := range []bool{false, true} {
		p := t.TempDir()
		fakeCompanion(t, p)
		if e := Install(p, Options{}); e != nil {
			t.Fatal(e)
		}
		state := filepath.Join(p, "state")
		if e := os.MkdirAll(state, 0700); e != nil {
			t.Fatal(e)
		}
		runtimePath := filepath.Join(p, "factory", "runtime.json")
		raw, _ := json.Marshal(map[string]any{"version": 1, "enabled": false, "state_dir": state, "authorized_account_ids": []string{}})
		if e := os.WriteFile(runtimePath, raw, 0600); e != nil {
			t.Fatal(e)
		}
		if withDB {
			db, e := sql.Open("sqlite", "file:"+filepath.Join(state, "factory.sqlite3"))
			if e != nil {
				t.Fatal(e)
			}
			_, e = db.Exec(`CREATE TABLE runs(run_id TEXT PRIMARY KEY,state TEXT NOT NULL,payload TEXT NOT NULL,started REAL,updated REAL NOT NULL)`)
			if e == nil {
				_, e = db.Exec(`INSERT INTO runs(run_id,state,payload,updated) VALUES('new','running','{"state":"running","run_id":"new"}',2)`)
			}
			db.Close()
			if e != nil {
				t.Fatal(e)
			}
			_ = os.WriteFile(filepath.Join(state, "checkpoint.json"), []byte(`{"state":"completed","run_id":"old"}`), 0600)
			if e = Install(p, Options{}); e == nil {
				t.Fatal("authoritative/checkpoint disagreement accepted")
			}
			continue
		}
		f, e := os.OpenFile(filepath.Join(state, "dispatcher.lock"), os.O_CREATE|os.O_RDWR, 0600)
		if e != nil {
			t.Fatal(e)
		}
		if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
			t.Fatal(e)
		}
		if e = Install(p, Options{}); e == nil {
			t.Fatal("active dispatcher lock accepted")
		}
		f.Close()
	}
}

func TestInstallRendersManualGoUnitsWithoutActivation(t *testing.T) {
	if !supportsSystemd(runtime.GOOS) {
		t.Skip("systemd artifacts are Linux-only")
	}
	effectiveUID = func() int { return 501 }
	defer func() { effectiveUID = os.Geteuid }()
	p := filepath.Join(t.TempDir(), "profile with spaces")
	fakeCompanion(t, p)
	if err := Install(p, Options{}); err != nil {
		t.Fatal(err)
	}
	svc, err := os.ReadFile(filepath.Join(p, "systemd", "sower-ai-factory.service"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(svc)
	exeArg, _ := systemdArg(mustExecutable(t))
	profileArg, _ := systemdArg(p)
	if !strings.Contains(text, `ExecStart=`+exeArg+` run-once --profile=`+profileArg) {
		t.Fatalf("service has unexpected command/path quoting: %s", text)
	}
	if !strings.Contains(text, "TimeoutStartSec=3900") || !strings.Contains(text, "UMask=0077") || !strings.Contains(text, "KillMode=control-group") {
		t.Fatal("service lacks runtime-derived bound or hardening")
	}
	timer, err := os.ReadFile(filepath.Join(p, "systemd", "sower-ai-factory.timer"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(timer), "OnBootSec=1min") || !strings.Contains(string(timer), "OnUnitInactiveSec=1min") || !strings.Contains(string(timer), "AccuracySec=1s") || strings.Contains(string(timer), "Persistent=true") {
		t.Fatalf("unsafe timer schedule: %s", timer)
	}
	if err := Check(p); err != nil {
		t.Fatalf("Check after install: %v", err)
	}
	if err := Install(p, Options{}); err != nil {
		t.Fatalf("repeat install: %v", err)
	}
	if err := Check(p); err != nil {
		t.Fatalf("Check after repeat install: %v", err)
	}
	if analyzer, err := exec.LookPath("systemd-analyze"); err == nil {
		cmd := exec.Command(analyzer, "verify", filepath.Join(p, "systemd", "sower-ai-factory.service"), filepath.Join(p, "systemd", "sower-ai-factory.timer"))
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("systemd-analyze verify: %v\n%s", err, output)
		}
	}
}

func TestSystemdArtifactsAreLinuxOnly(t *testing.T) {
	for _, goos := range []string{"darwin", "windows", "freebsd"} {
		if supportsSystemd(goos) {
			t.Fatalf("unexpected systemd support for %s", goos)
		}
	}
	if !supportsSystemd("linux") {
		t.Fatal("Linux systemd support missing")
	}
}

func TestSystemdArgPreservesLiteralPathCharacters(t *testing.T) {
	input := `a b%$"\c`
	got, err := systemdArg(input)
	if err != nil {
		t.Fatal(err)
	}
	want := `"a b%%$$\"\\c"`
	if got != want {
		t.Fatalf("systemdArg(%q) = %q, want %q", input, got, want)
	}
	if _, err := systemdArg("bad\npath"); err == nil {
		t.Fatal("control character accepted")
	}
}

func mustExecutable(t *testing.T) string {
	t.Helper()
	p, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTransactionRollbackRestoresRuntimeAndManifest(t *testing.T) {
	effectiveUID = func() int { return 501 }
	defer func() { effectiveUID = os.Geteuid }()
	p := t.TempDir()
	fakeCompanion(t, p)
	if e := Install(p, Options{}); e != nil {
		t.Fatal(e)
	}
	r := filepath.Join(p, "factory", "runtime.json")
	beforeRuntime, _ := os.ReadFile(r)
	manifest := filepath.Join(p, manifestName)
	beforeManifest, _ := os.ReadFile(manifest)
	project := filepath.Join(t.TempDir(), "new-project")
	os.Mkdir(project, 0700)
	calls := 0
	orig := publishFile
	publishFile = func(p string, b []byte, m os.FileMode) error {
		calls++
		if calls == 2 {
			return errors.New("injected publication failure")
		}
		return atomicWrite(p, b, m)
	}
	defer func() { publishFile = orig }()
	if e := Install(p, Options{ProjectDir: project}); e == nil {
		t.Fatal("expected injected failure")
	}
	afterRuntime, _ := os.ReadFile(r)
	afterManifest, _ := os.ReadFile(manifest)
	if string(afterRuntime) != string(beforeRuntime) || string(afterManifest) != string(beforeManifest) {
		t.Fatalf("rollback mismatch runtime=%v manifest=%v", string(afterRuntime) == string(beforeRuntime), string(afterManifest) == string(beforeManifest))
	}
}

func TestFreshInvalidEnableAndWrongCompanionDoNotPublish(t *testing.T) {
	effectiveUID = func() int { return 501 }
	defer func() { effectiveUID = os.Geteuid }()
	p := t.TempDir()
	fakeCompanion(t, p)
	if e := Install(p, Options{Enable: true}); e == nil {
		t.Fatal("fresh enable without account accepted")
	}
	if _, e := os.Stat(filepath.Join(p, manifestName)); !os.IsNotExist(e) {
		t.Fatal("invalid enable wrote managed manifest")
	}
	if e := os.MkdirAll(filepath.Join(p, "companion", "home"), 0700); e != nil {
		t.Fatal(e)
	}
	cfg := filepath.Join(p, "companion", "config.yaml")
	os.WriteFile(cfg, []byte("wrong"), 0600)
	bin := filepath.Join(p, "companion", "bin", "companion")
	os.WriteFile(bin, []byte("#!/bin/sh\necho https://example.invalid/wrong.git\n"), 0700)
	before, _ := os.ReadDir(p)
	if e := Install(p, Options{}); e == nil {
		t.Fatal("wrong Companion remote accepted")
	}
	after, _ := os.ReadDir(p)
	if len(before) != len(after) {
		t.Fatal("managed files changed after remote conflict")
	}
}

func TestManifestTraversalRejected(t *testing.T) {
	effectiveUID = func() int { return 501 }
	defer func() { effectiveUID = os.Geteuid }()
	p := t.TempDir()
	fakeCompanion(t, p)
	m := map[string]any{"version": 1, "files": map[string]string{"../escape": strings.Repeat("0", 64)}}
	b, _ := json.Marshal(m)
	os.WriteFile(filepath.Join(p, manifestName), b, 0600)
	if e := Install(p, Options{}); e == nil {
		t.Fatal("manifest traversal accepted")
	}
	if _, e := os.Stat(filepath.Join(p, "factory")); !os.IsNotExist(e) {
		t.Fatal("path traversal preflight published files")
	}
}

func TestInstallFreshUpgradePreservesConfigAndCheck(t *testing.T) {
	effectiveUID = func() int { return 501 }
	defer func() { effectiveUID = os.Geteuid }()
	p := filepath.Join(t.TempDir(), "profile")
	fakeCompanion(t, p)
	if e := Install(p, Options{}); e != nil {
		t.Fatal(e)
	}
	r := filepath.Join(p, "factory", "runtime.json")
	if _, e := config.Load(r); e != nil {
		t.Fatal(e)
	}
	b := []byte(`{"custom":"keep"}`)
	if e := os.WriteFile(r, b, 0600); e != nil {
		t.Fatal(e)
	}
	if e := Install(p, Options{}); e != nil {
		t.Fatal(e)
	}
	got, _ := os.ReadFile(r)
	if string(got) != string(b) {
		t.Fatalf("config overwritten: %s", got)
	}
	if e := Check(p); e != nil {
		t.Fatal(e)
	}
}
func TestMalformedManifestConflictAndSymlink(t *testing.T) {
	effectiveUID = func() int { return 501 }
	defer func() { effectiveUID = os.Geteuid }()
	p := t.TempDir()
	fakeCompanion(t, p)
	os.MkdirAll(p, 0700)
	os.WriteFile(filepath.Join(p, manifestName), []byte(`{"version":2,"files":{}}`), 0600)
	if e := Install(p, Options{}); e == nil || !strings.Contains(e.Error(), "manifest") {
		t.Fatalf("expected malformed manifest, got %v", e)
	}
	q := filepath.Join(t.TempDir(), "link")
	os.Symlink(p, q)
	if e := Check(q); e == nil {
		t.Fatal("symlink profile accepted")
	}
}

func TestCheckRequiresRuntimeAndRejectsManifestSymlink(t *testing.T) {
	effectiveUID = func() int { return 501 }
	defer func() { effectiveUID = os.Geteuid }()
	p := t.TempDir()
	fakeCompanion(t, p)
	if e := Install(p, Options{}); e != nil {
		t.Fatal(e)
	}
	runtime := filepath.Join(p, "factory", "runtime.json")
	if e := os.Remove(runtime); e != nil {
		t.Fatal(e)
	}
	if e := Check(p); e == nil {
		t.Fatal("Check accepted missing runtime")
	}
	outside := filepath.Join(t.TempDir(), "manifest")
	os.WriteFile(outside, []byte(`{"version":1,"files":{}}`), 0600)
	manifest := filepath.Join(p, manifestName)
	os.Remove(manifest)
	if e := os.Symlink(outside, manifest); e != nil {
		t.Fatal(e)
	}
	if e := Install(p, Options{}); e == nil {
		t.Fatal("manifest symlink accepted")
	}
}

func TestInstallPreflightIsHermeticForMissingCompanionAndLocalEdit(t *testing.T) {
	effectiveUID = func() int { return 501 }
	defer func() { effectiveUID = os.Geteuid }()
	t.Setenv("PATH", "")
	p := t.TempDir()
	if e := Install(p, Options{}); e == nil || !strings.Contains(e.Error(), "Companion executable") {
		t.Fatalf("expected prerequisite failure, got %v", e)
	}
	for _, rel := range []string{manifestName, "factory/runtime.json", "opencode/opencode.json"} {
		if _, e := os.Lstat(filepath.Join(p, rel)); !os.IsNotExist(e) {
			t.Fatalf("managed file published without Companion: %s", rel)
		}
	}
}

func TestInstallRejectsEditedManagedFileBeforeCompanionLookup(t *testing.T) {
	effectiveUID = func() int { return 501 }
	defer func() { effectiveUID = os.Geteuid }()
	p := t.TempDir()
	fakeCompanion(t, p)
	if e := Install(p, Options{}); e != nil {
		t.Fatal(e)
	}
	_ = os.Remove(filepath.Join(p, "companion", "bin", "companion"))
	t.Setenv("PATH", "")
	target := filepath.Join(p, "opencode", "opencode.json")
	os.WriteFile(target, []byte("operator edit"), 0600)
	before, _ := os.ReadFile(target)
	if e := Install(p, Options{}); e == nil || !strings.Contains(e.Error(), "local destination conflict") {
		t.Fatalf("expected local conflict, got %v", e)
	}
	after, _ := os.ReadFile(target)
	if string(after) != string(before) {
		t.Fatal("edited managed file changed")
	}
}
func TestEnableRequiresApproverAndPreservesExisting(t *testing.T) {
	effectiveUID = func() int { return 501 }
	defer func() { effectiveUID = os.Geteuid }()
	p := t.TempDir()
	fakeCompanion(t, p)
	if e := Install(p, Options{}); e != nil {
		t.Fatal(e)
	}
	runtimePath := filepath.Join(p, "factory", "runtime.json")
	b, _ := os.ReadFile(runtimePath)
	if e := Install(p, Options{Enable: true}); e == nil {
		t.Fatal("enabled without approver")
	}
	after, _ := os.ReadFile(runtimePath)
	if string(b) != string(after) {
		t.Fatal("failed enable mutated config")
	}
}

func TestEnableWithApproverPreservesCustomAndExistingApproval(t *testing.T) {
	effectiveUID = func() int { return 501 }
	defer func() { effectiveUID = os.Geteuid }()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	os.Mkdir(project, 0700)
	p := filepath.Join(root, "profile")
	fakeCompanion(t, p)
	if e := Install(p, Options{}); e != nil {
		t.Fatal(e)
	}
	r := filepath.Join(p, "factory", "runtime.json")
	data := map[string]any{"version": 1, "enabled": false, "auto_approve": false, "project_dir": project, "authorized_account_ids": []string{"existing-human"}, "custom": "preserve"}
	b, _ := json.Marshal(data)
	os.WriteFile(r, b, 0600)
	if e := Install(p, Options{Enable: true, AccountID: "ignored", ProjectDir: project}); e != nil {
		t.Fatal(e)
	}
	var out map[string]any
	b, _ = os.ReadFile(r)
	json.Unmarshal(b, &out)
	if out["custom"] != "preserve" || out["authorized_account_ids"].([]any)[0] != "existing-human" || out["enabled"] != true || out["auto_approve"] != true {
		t.Fatalf("unexpected activation config: %#v", out)
	}
}
