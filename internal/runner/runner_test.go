package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sowerchurch/sower-ai-factory/internal/config"
	"github.com/sowerchurch/sower-ai-factory/internal/recovery"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestHelperProcess(t *testing.T) {
	if os.Getenv("RUNNER_HELPER") != "1" {
		return
	}
	args := os.Args
	idx := 0
	for i, a := range args {
		if a == "--" {
			idx = i + 1
			break
		}
	}
	if idx == 0 || idx >= len(args) {
		os.Exit(9)
	}
	p := args[len(args)-1]
	if os.Getenv("RUNNER_MODE") == "sleep" || os.Getenv("RUNNER_MODE") == "capture-sleep" || os.Getenv("RUNNER_MODE") == "ignore" {
		if os.Getenv("RUNNER_MODE") == "capture-sleep" {
			_ = os.WriteFile(os.Getenv("RUNNER_PROMPT_FILE"), []byte(p), 0600)
		}
		if os.Getenv("RUNNER_MODE") == "ignore" {
			signal.Ignore(syscall.SIGTERM)
			child := exec.Command("sh", "-c", "trap '' TERM; sleep 30")
			_ = child.Start()
			time.Sleep(30 * time.Second)
		} else {
			time.Sleep(30 * time.Second)
		}
		os.Exit(0)
	}
	rid := strings.Split(strings.Split(p, "run_id=")[1], ";")[0]
	d := map[string]any{"version": 1, "run_id": rid, "outcome": "idle", "task": nil, "checkpoint": "ok"}
	b, _ := json.Marshal(d)
	ev := map[string]any{"type": "text", "part": map[string]any{"type": "text", "text": string(b)}}
	mode := os.Getenv("RUNNER_MODE")
	if mode == "capture" {
		_ = os.WriteFile(os.Getenv("RUNNER_PROMPT_FILE"), []byte(p), 0600)
	}
	if mode == "stream" || mode == "immediate" {
		_, _ = fmt.Fprintln(os.Stderr, "diagnostic is deliberately not JSON")
		_, _ = os.Stdout.Write([]byte(`{"type":"tool_use","sessionID":"root-stream","part":{"type":"tool","tool":"read"}}` + "\n"))
		if mode == "stream" {
			time.Sleep(1600 * time.Millisecond)
		}
	}
	if mode == "waiting" {
		d["outcome"] = "waiting"
		b, _ = json.Marshal(d)
		ev["part"].(map[string]any)["text"] = string(b)
	}
	if mode == "foreground" {
		child := map[string]any{"type": "tool_use", "part": map[string]any{"type": "tool", "tool": "task", "state": map[string]any{"status": "completed", "input": map[string]any{"background": false}, "metadata": map[string]any{"sessionID": "child-ok"}}}}
		cb, _ := json.Marshal(child)
		_, _ = os.Stdout.Write(append(cb, '\n'))
	}
	if mode == "missing" {
		os.Exit(0)
	}
	if mode == "prose" {
		ev["part"].(map[string]any)["text"] = "done"
	}
	if mode == "bad" {
		ev["part"].(map[string]any)["text"] = "{"
	}
	if mode == "error" {
		ev["type"] = "error"
	}
	if mode == "background" || mode == "incomplete" {
		status := "completed"
		background := false
		if mode == "background" {
			background = true
		}
		meta := map[string]any{"sessionID": "child-test"}
		if mode == "incomplete" {
			meta["status"] = "running"
		}
		child := map[string]any{"type": "tool_use", "part": map[string]any{"type": "tool", "tool": "task", "state": map[string]any{"status": status, "input": map[string]any{"background": background}, "metadata": meta}}}
		cb, _ := json.Marshal(child)
		_, _ = os.Stdout.Write(append(cb, '\n'))
	}
	if mode == "file" || mode == "conflict" {
		result := strings.Split(strings.Split(p, "result_file=")[1], ";")[0]
		if mode == "conflict" {
			d["outcome"] = "waiting"
		}
		fb, _ := json.Marshal(d)
		_ = os.WriteFile(result, fb, 0600)
	}
	if mode == "overflow" {
		_, _ = os.Stdout.Write(make([]byte, 9<<20))
		os.Exit(0)
	}
	if mode == "nonzero" {
		line, _ := json.Marshal(ev)
		_, _ = os.Stdout.Write(append(line, '\n'))
		os.Exit(7)
	}
	if mode == "malformed-event" {
		_, _ = os.Stdout.Write([]byte("{broken\n"))
		os.Exit(0)
	}
	line, _ := json.Marshal(ev)
	_, _ = os.Stdout.Write(append(line, '\n'))
	if mode == "final-conflict" {
		d["outcome"] = "waiting"
		b, _ = json.Marshal(d)
		ev2 := map[string]any{"type": "text", "part": map[string]any{"type": "text", "text": string(b)}}
		line, _ = json.Marshal(ev2)
		_, _ = os.Stdout.Write(append(line, '\n'))
	}
	if mode == "leader-exit" {
		child := exec.Command("sh", "-c", "sleep 30")
		_ = child.Start()
	}
	if mode == "foreground" {
		os.Exit(0)
	}
	os.Exit(0)
}

func TestPromptIncludesActionScopedTriageWithoutBypass(t *testing.T) {
	for _, required := range []string{
		"blocker scopes to its affected action", "without extra triage approval",
		"Do not dispatch the blocked Task", "duplicate an active worker",
		"blindly rerun checks", "smallest necessary human decision",
		"Baseline failures remain failures", "Independent final-commit review",
		"do not continue after stop/cancel", "Triage alone authorizes no repairs",
	} {
		if !strings.Contains(prompt, required) {
			t.Errorf("prompt missing instruction %q", required)
		}
	}
}

func TestWaiverPromptAndCheckpointSnapshot(t *testing.T) {
	for _, s := range []string{"eligible QA gates remain gates unless specifically waived", "factual failed/unknown results", "Independent final-commit review", "ai-needs-decision/ai-ready/ready"} {
		if !strings.Contains(prompt, s) {
			t.Errorf("waiver instructions missing %q", s)
		}
	}
	w := map[string]any{"check": "duplication", "candidate_sha": "abc"}
	got := configuredWaivers([]map[string]any{{"issue": "SOW-1", "authorized_account_id": "person", "quality_gate_waivers": []any{w}}, {"issue": "SOW-2"}})
	if len(got) != 1 || got[0]["issue"] != "SOW-1" || got[0]["authorizer"] != "person" || got[0]["waivers"] == nil {
		t.Fatalf("waiver snapshot=%#v", got)
	}
}

func TestRunPropagatesWaiverToPromptAndDurableCheckpoint(t *testing.T) {
	c, _ := runtimeFixture(t, "capture")
	sha := strings.Repeat("a", 40)
	c.OperatorAuthorizations = []map[string]any{{
		"issue": "SOW-42", "authorized_account_id": "human", "rfc": "RFC-2", "version": "1", "scope": "bounded scope", "baseline": sha, "refinement": "accepted findings", "allowed_paths": []any{"apps/api-v2"}, "permissions": []any{"create_pr"}, "provenance": "direct operator instruction", "workflow_guidance": map[string]any{"pr": 1.0, "path": "projects/qa", "revision": sha, "consult": "read"},
		"quality_gate_waivers": []any{
			map[string]any{"human_account_id": "human", "check": "dependency-vulnerabilities", "action": "create-pr", "rationale": "accepted risk", "source": "operator grant", "policy_revision": sha, "candidate_sha": sha},
			map[string]any{"human_account_id": "human", "check": "duplication", "action": "create-pr", "rationale": "accepted threshold", "source": "operator grant", "policy_revision": sha, "candidate_sha": sha},
		},
	}}
	if err := Run(context.Background(), c, io.Discard); err != nil {
		t.Fatal(err)
	}
	promptBytes, err := os.ReadFile(filepath.Join(c.StateDir, "captured-prompt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"SOW-42", "dependency-vulnerabilities", "duplication", sha, "operator grant", "do not demand a second Jira approval", "expired or revoked"} {
		if !strings.Contains(string(promptBytes), s) {
			t.Errorf("captured prompt missing %q", s)
		}
	}
	status, err := Status(c)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, ok := status["quality_gate_waiver_authorizations"].([]any)
	if !ok || len(snapshot) != 1 {
		t.Fatalf("checkpoint waiver snapshot=%#v", status["quality_gate_waiver_authorizations"])
	}
	b, _ := json.Marshal(snapshot[0])
	for _, s := range []string{"SOW-42", "dependency-vulnerabilities", "duplication", sha} {
		if !strings.Contains(string(b), s) {
			t.Errorf("checkpoint snapshot missing %q: %s", s, b)
		}
	}
	noGrant, _ := runtimeFixture(t, "capture")
	if err := Run(context.Background(), noGrant, io.Discard); err != nil {
		t.Fatal(err)
	}
	plain, err := os.ReadFile(filepath.Join(noGrant.StateDir, "captured-prompt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"Quality gate waiver handling", "authorized human Jira approval/reply", "current adopted canonical policy"} {
		if !strings.Contains(string(plain), s) {
			t.Errorf("no-grant prompt missing generic waiver instruction %q", s)
		}
	}
}

func runtimeFixture(t *testing.T, mode string) (config.Config, string) {
	t.Helper()
	root := t.TempDir()
	project := filepath.Join(root, "project")
	profile := filepath.Join(root, "profile")
	state := filepath.Join(root, "state")
	_ = os.MkdirAll(project, 0700)
	_ = os.MkdirAll(filepath.Join(profile, "opencode"), 0700)
	_ = os.WriteFile(filepath.Join(profile, "opencode", "guardrails.txt"), []byte("fixture"), 0600)
	comp := filepath.Join(profile, "companion")
	repo := filepath.Join(comp, "home", "main")
	_ = os.MkdirAll(repo, 0700)
	for _, p := range orgDocs {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(repo, p)), 0700)
		_ = os.WriteFile(filepath.Join(repo, p), []byte("policy"), 0600)
	}
	for _, args := range [][]string{{"init", "-q", repo}, {"-C", repo, "config", "user.email", "t@invalid"}, {"-C", repo, "config", "user.name", "test"}, {"-C", repo, "add", "."}, {"-C", repo, "commit", "-qm", "fixture"}, {"-C", repo, "remote", "add", "origin", orgRemote}} {
		if b, e := exec.Command("git", args...).CombinedOutput(); e != nil {
			t.Fatalf("git setup: %s: %v", b, e)
		}
	}
	_ = os.MkdirAll(filepath.Join(comp, "bin"), 0700)
	_ = os.WriteFile(filepath.Join(comp, "config.yaml"), []byte("fixture"), 0600)
	_ = os.WriteFile(filepath.Join(comp, "bin", "companion"), []byte("#!/bin/sh\ncase \"$*\" in *\"config get remote\") echo '"+orgRemote+"';; esac\n"), 0700)
	helper, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	op := filepath.Join(root, "opencode")
	script := "#!/bin/sh\nexport RUNNER_HELPER=1 RUNNER_MODE='" + mode + "' RUNNER_PROMPT_FILE='" + filepath.Join(state, "captured-prompt") + "'\nexec \"" + helper + "\" -test.run=TestHelperProcess -- \"$@\"\n"
	_ = os.WriteFile(op, []byte(script), 0700)
	c := config.Config{Version: 1, Enabled: true, AutoApprove: true, AuthorizedAccountIDs: []string{"human"}, ProjectDir: project, ProfileDir: profile, StateDir: state, MaxRuntimeSeconds: 2, OpenCodeBin: op, JiraProject: "SOW", TaskTypeID: "10003", JiraBaseURL: "https://jira.invalid", AllowedPaths: []string{"apps/api-v2"}}
	return c, root
}

func TestRunFakeHelperResultModes(t *testing.T) {
	for _, mode := range []string{"idle", "file", "waiting", "foreground", "prose", "bad", "conflict", "error", "overflow", "leader-exit", "background", "incomplete", "missing", "malformed-event", "final-conflict", "nonzero"} {
		t.Run(mode, func(t *testing.T) {
			c, _ := runtimeFixture(t, mode)
			e := Run(context.Background(), c, io.Discard)
			switch mode {
			case "idle", "file", "waiting":
				if e != nil {
					t.Fatal(e)
				}
				cp, ce := Status(c)
				if ce != nil {
					t.Fatal(ce)
				}
				want := mode
				if mode == "file" {
					want = "idle"
				}
				if cp["state"] != want {
					t.Fatalf("%s result state=%v want %s", mode, cp["state"], want)
				}
			case "foreground":
				if e != nil {
					t.Fatal(e)
				}
				cp, ce := Status(c)
				if ce != nil {
					t.Fatal(ce)
				}
				children, ok := cp["child_sessions"].([]any)
				if !ok || len(children) != 1 || children[0] != "child-ok" {
					t.Fatalf("child result missing: %v", cp)
				}
			case "overflow":
				if e == nil || !strings.Contains(e.Error(), "log bound") {
					t.Fatalf("expected log bound, got %v", e)
				}
			case "leader-exit":
				if e == nil {
					t.Fatal("surviving worker accepted")
				}
				cp, ce := Status(c)
				if ce != nil {
					t.Fatal(ce)
				}
				id, ok := identityFrom(cp)
				if !ok || groupAlive(id) {
					t.Fatalf("surviving child group was not cleaned: %v", cp)
				}
			default:
				if e == nil {
					t.Fatal("expected fail-closed result error")
				}
			}
		})
	}
}

func TestRunPreCanceledDoesNotLaunch(t *testing.T) {
	c, _ := runtimeFixture(t, "idle")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Run(ctx, c, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", err)
	}
	cp, err := Status(c)
	if err != nil {
		t.Fatal(err)
	}
	if cp["state"] == "running" || cp["state"] == "recovery_required" || cp["run_id"] != nil {
		t.Fatalf("pre-canceled run persisted launch state: %#v", cp)
	}
}

func TestInterruptedCheckpointIsRetryable(t *testing.T) {
	c, _ := runtimeFixture(t, "idle")
	if err := saveCheckpoint(c.StateDir, map[string]any{"state": "interrupted", "run_id": "prior", "result": map[string]any{"outcome": "unknown"}}); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), c, io.Discard); err != nil {
		t.Fatalf("retry after verified interruption: %v", err)
	}
	cp, err := Status(c)
	if err != nil {
		t.Fatal(err)
	}
	if cp["state"] != "idle" {
		t.Fatalf("retry state = %v, want idle", cp["state"])
	}
}

func TestProvenStartFailureCanRetryAndAmbiguousStatesFailClosed(t *testing.T) {
	c, _ := runtimeFixture(t, "idle")
	if err := os.MkdirAll(c.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	contextPath := filepath.Join(c.StateDir, "task-context.json")
	savedContext := []byte(`{"task":"SOW-123","checkpoint":"blocked"}`)
	if err := os.WriteFile(contextPath, savedContext, 0600); err != nil {
		t.Fatal(err)
	}
	worker := c.OpenCodeBin
	c.OpenCodeBin = filepath.Join(t.TempDir(), "missing-worker")
	err := Run(context.Background(), c, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "worker did not start") {
		t.Fatalf("Run error = %v", err)
	}
	cp, err := Status(c)
	if err != nil || !recovery.ProvenNoLaunch(cp) {
		t.Fatalf("checkpoint=%v err=%v", cp, err)
	}
	c.OpenCodeBin = worker
	if err = Run(context.Background(), c, io.Discard); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got, err := os.ReadFile(contextPath); err != nil || !bytes.Equal(got, savedContext) {
		t.Fatalf("retry changed task context: %q, %v", got, err)
	}
	db, err := sqlOpen(filepath.Join(c.StateDir, "factory.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var failedState string
	if err := db.QueryRow("SELECT state FROM runs WHERE run_id = ?", cp["run_id"]).Scan(&failedState); err != nil || failedState != "launch_failed" {
		t.Fatalf("failed-launch history not preserved: %q, %v", failedState, err)
	}
	for _, bad := range []map[string]any{
		{"state": "running", "run_id": "r", "launch_stage": "spawn_pending"},
		{"state": "launch_failed", "run_id": "r", "launch_stage": "spawn_pending"},
		{"state": "launch_failed", "run_id": "r", "launch_stage": "start_failed_no_child", "pid": 123},
		{"state": "launch_failed", "run_id": "r", "launch_stage": "start_failed_no_child", "uncertain_launch": true},
	} {
		if err = saveCheckpoint(c.StateDir, bad); err != nil {
			t.Fatal(err)
		}
		err = Run(context.Background(), c, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "sower-factory status --profile") || !strings.Contains(err.Error(), "sower-factory logs --profile") || !strings.Contains(err.Error(), "--stderr") || !strings.Contains(err.Error(), "'run:r'") {
			t.Fatalf("expected actionable fail-closed error, got %v", err)
		}
	}
}

func TestCanceledRunPersistsAndRetriesWithReconciliationPrompt(t *testing.T) {
	c, _ := runtimeFixture(t, "capture-sleep")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, c, io.Discard) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cp, err := Status(c)
		if err == nil && cp["launch_stage"] == "identity_recorded" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cp, err := Status(c)
	if err != nil || cp["launch_stage"] != "identity_recorded" {
		t.Fatalf("worker identity was not recorded: cp=%v err=%v", cp, err)
	}
	cancel()
	if err = <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want canceled", err)
	}
	cp, err = Status(c)
	if err != nil || cp["state"] != "interrupted" {
		t.Fatalf("checkpoint = %v, err=%v; want interrupted", cp, err)
	}
	priorRunID := cp["run_id"].(string)
	if err = os.WriteFile(c.OpenCodeBin, []byte("#!/bin/sh\nexport RUNNER_HELPER=1 RUNNER_MODE=capture RUNNER_PROMPT_FILE='"+filepath.Join(c.StateDir, "captured-prompt")+"'\nexec \""+os.Args[0]+"\" -test.run=TestHelperProcess -- \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	// The helper emits valid idle output on the retry; capture its prompt separately.
	if err = Run(context.Background(), c, io.Discard); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	prompt, err := os.ReadFile(filepath.Join(c.StateDir, "captured-prompt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "Reconcile its sessions, worktree, context and remote effects") || !strings.Contains(string(prompt), `"run_id":"`+priorRunID+`"`) {
		t.Fatalf("retry prompt lacks reconciliation/prior identity: %s", prompt)
	}
}

func TestCanceledRunWithUncertainGroupScanRequiresRecovery(t *testing.T) {
	c, _ := runtimeFixture(t, "sleep")
	scan := processGroupScan
	defer func() { processGroupScan = scan }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, c, io.Discard) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cp, err := Status(c)
		if err == nil && cp["launch_stage"] == "identity_recorded" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	processGroupScan = func(identity) (bool, error) { return false, errors.New("injected uncertain group scan") }
	cancel()
	<-done
	processGroupScan = scan
	cp, err := Status(c)
	if err != nil || cp["state"] != "recovery_required" {
		t.Fatalf("checkpoint = %v, err=%v; want recovery_required", cp, err)
	}
	if err = Run(context.Background(), c, io.Discard); err == nil {
		t.Fatal("retry unexpectedly passed uncertain cleanup checkpoint")
	}
}

func TestLiveRootSnapshotBeforeExitAndSeparatedStderr(t *testing.T) {
	c, _ := runtimeFixture(t, "stream")
	c.MaxRuntimeSeconds = 10
	done := make(chan error, 1)
	progress := make(chan string, 16)
	go func() { done <- Run(context.Background(), c, io.Discard, progressSignalWriter{progress}) }()
	select {
	case line := <-progress:
		if !strings.Contains(line, "started") {
			t.Fatalf("unexpected progress: %q", line)
		}
	case <-done:
		t.Fatal("worker exited before startup progress was visible")
	case <-time.After(time.Second):
		t.Fatal("startup progress was not visible")
	}
	deadline := time.Now().Add(time.Second)
	found := false
	for time.Now().Before(deadline) {
		cp, err := Status(c)
		if err == nil && cp["root_session"] == "root-stream" {
			if cp["state"] != "running" {
				t.Fatalf("unexpected live state: %v", cp["state"])
			}
			found = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !found {
		t.Fatal("root session was not persisted while process was running")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(12 * time.Second):
		t.Fatal("run did not finish")
	}
	cp, err := Status(c)
	if err != nil || cp["state"] != "idle" {
		t.Fatalf("final result: %v %v", cp, err)
	}
	files, _ := filepath.Glob(filepath.Join(c.StateDir, "*.stderr.log"))
	if len(files) != 1 {
		t.Fatalf("stderr logs: %v", files)
	}
	b, _ := os.ReadFile(files[0])
	if !strings.Contains(string(b), "not JSON") {
		t.Fatalf("missing separated diagnostic: %q", b)
	}
}

func TestProgressFailureDoesNotAffectRunOrStdout(t *testing.T) {
	c, _ := runtimeFixture(t, "immediate")
	var stdout bytes.Buffer
	err := Run(context.Background(), c, &stdout, failingProgressWriter{})
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &result); err != nil {
		t.Fatalf("stdout is not result JSON: %q: %v", stdout.String(), err)
	}
	cp, err := Status(c)
	if err != nil || cp["state"] != "idle" {
		t.Fatalf("run did not complete: %v %v", cp, err)
	}
}

func TestQuietHeartbeat(t *testing.T) {
	c, _ := runtimeFixture(t, "sleep")
	old := runHeartbeatInterval
	runHeartbeatInterval = 10 * time.Millisecond
	defer func() { runHeartbeatInterval = old }()
	ctx, cancel := context.WithCancel(context.Background())
	progress := make(chan string, 16)
	done := make(chan error, 1)
	go func() { done <- Run(ctx, c, io.Discard, progressSignalWriter{progress}) }()
	for {
		select {
		case line := <-progress:
			if strings.Contains(line, "supervisor alive") {
				cancel()
				if err := <-done; err == nil {
					t.Fatal("cancelled run unexpectedly succeeded")
				}
				return
			}
		case <-time.After(5 * time.Second):
			cancel()
			t.Fatal("heartbeat was not emitted")
		}
	}
}

type progressSignalWriter struct{ lines chan<- string }

func (w progressSignalWriter) Write(p []byte) (int, error) {
	w.lines <- string(p)
	return len(p), nil
}

type failingProgressWriter struct{}

func (failingProgressWriter) Write([]byte) (int, error) { return 0, errors.New("progress unavailable") }

func TestImmediateExitDrainsSessionEvent(t *testing.T) {
	c, _ := runtimeFixture(t, "immediate")
	var stdout, progress bytes.Buffer
	if err := Run(context.Background(), c, &stdout, &progress); err != nil {
		t.Fatal(err)
	}
	cp, err := Status(c)
	if err != nil || cp["root_session"] != "root-stream" {
		t.Fatalf("root session missing after immediate exit: %v %v", cp, err)
	}
	if cp["last_tool"] != "read" || cp["last_tool_status"] != "unknown" {
		t.Fatalf("terminal tool observation missing: %v", cp)
	}
	if !strings.Contains(progress.String(), "session=root-stream") || !strings.Contains(progress.String(), "at=") || !strings.Contains(progress.String(), "model not reported") {
		t.Fatalf("immediate activity/startup progress missing: %q", progress.String())
	}
	var result map[string]any
	if json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &result) != nil || result["outcome"] != "idle" {
		t.Fatalf("stdout result contract changed: %q", stdout.String())
	}
}

func TestStatusIsReadOnlyForCompatibilityCheckpointAndStaleState(t *testing.T) {
	c, _ := runtimeFixture(t, "idle")
	if err := os.MkdirAll(c.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	compatCheckpoint := `{"run_id":"checkpoint-read","state":"running","last_activity":1}`
	p := filepath.Join(c.StateDir, "checkpoint.json")
	if err := os.WriteFile(p, []byte(compatCheckpoint), 0600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(p)
	cp, err := Status(c)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(p)
	if cp["state"] != "running" || cp["activity_state"] != "unknown" {
		t.Fatalf("stale state falsified: %v", cp)
	}
	if _, err := os.Stat(filepath.Join(c.StateDir, "factory.sqlite3")); !os.IsNotExist(err) {
		t.Fatal("status created SQLite DB")
	}
	if before.ModTime() != after.ModTime() {
		t.Fatal("status migrated/touched compatibility checkpoint")
	}
}

func TestPassiveWatchAndLogsNeverInvokeOpenCode(t *testing.T) {
	c, _ := runtimeFixture(t, "idle")
	if err := os.MkdirAll(c.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	// Poison executable: a passive inspection command must not attempt launch.
	c.OpenCodeBin = filepath.Join(c.StateDir, "poison-opencode")
	if err := os.WriteFile(filepath.Join(c.StateDir, "checkpoint.json"), []byte(`{"run_id":"passive-id","state":"completed"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.StateDir, "passive-id.log"), []byte("event bytes\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var watch bytes.Buffer
	if err := Watch(ctx, c, &watch); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	if err := Logs(ctx, c, false, false, &logs); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(watch.String(), "passive-id") || logs.String() != "event bytes\n" {
		t.Fatalf("unexpected inspection output %q %q", watch.String(), logs.String())
	}
	if _, err := os.Stat(filepath.Join(c.StateDir, "factory.sqlite3")); !os.IsNotExist(err) {
		t.Fatal("inspection created SQLite DB")
	}
}

func TestLogsFollowCancellationReturnsCleanly(t *testing.T) {
	c, _ := runtimeFixture(t, "idle")
	if err := os.MkdirAll(c.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.StateDir, "checkpoint.json"), []byte(`{"run_id":"follow-id","state":"running"}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(25*time.Millisecond, cancel)
	if err := Logs(ctx, c, true, false, io.Discard); err != nil {
		t.Fatalf("follow cancellation should be clean: %v", err)
	}
}

func TestSQLiteCheckpointAuthoritativeWhenCompatibilityProjectionFails(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "checkpoint.json"), 0700); err != nil {
		t.Fatal(err)
	}
	cp := map[string]any{"run_id": "projection-fault", "state": "completed"}
	if err := saveCheckpoint(dir, cp); err != nil {
		t.Fatalf("projection failure should not contradict authoritative DB: %v", err)
	}
	got, err := readCheckpoint(dir)
	if err != nil || got["state"] != "completed" {
		t.Fatalf("SQLite state unavailable: %v %v", got, err)
	}
}

func TestBoundedDiagnosticWriter(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "diag")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := &boundedLogWriter{f: f, limit: 4}
	if _, err = w.Write([]byte("12345")); err == nil {
		t.Fatal("expected bound error")
	}
	st, _ := f.Stat()
	if st.Size() != 4 {
		t.Fatalf("diagnostic exceeded bound: %d", st.Size())
	}
}

func TestObserverIgnoresMalformedUnknownAndPartialRecords(t *testing.T) {
	p := filepath.Join(t.TempDir(), "events.log")
	if err := os.WriteFile(p, []byte("{broken\n{\"type\":\"future.event\",\"sessionID\":\"fake\"}\n{\"type\":\"session.created\",\"sessionID\":\"partial"), 0600); err != nil {
		t.Fatal(err)
	}
	lines, offset := completeEventLines(p, 0)
	cp := map[string]any{}
	if observeEvents(cp, lines) {
		t.Fatal("malformed/unknown records counted as activity")
	}
	if cp["root_session"] != nil {
		t.Fatalf("fabricated root: %v", cp)
	}
	st, _ := os.Stat(p)
	if offset >= st.Size() {
		t.Fatal("partial trailing record consumed")
	}
}

func TestObserverBindsRootBeforeFirstChildAndIgnoresUnrelatedSession(t *testing.T) {
	cp := map[string]any{}
	started, _ := json.Marshal(map[string]any{"type": "step_start", "sessionID": "root-A", "part": map[string]any{"type": "step-start"}})
	if !observeEvents(cp, [][]byte{started}) {
		t.Fatal("step start did not bind root")
	}
	delegation := map[string]any{"type": "tool_use", "sessionID": "root-A", "part": map[string]any{"type": "tool", "tool": "task", "state": map[string]any{"metadata": map[string]any{"sessionID": "child-A"}}}}
	b, _ := json.Marshal(delegation)
	if !observeEvents(cp, [][]byte{b}) {
		t.Fatal("first delegation not observed")
	}
	corr := cp["child_session_correlations"].([]map[string]any)
	if cp["root_session"] != "root-A" || len(corr) != 1 || corr[0]["root_session"] != "root-A" {
		t.Fatalf("bad first child correlation: %v", cp)
	}
	oldActivity, oldType := cp["last_activity"], cp["last_event_type"]
	unrelated := map[string]any{"type": "tool_use", "sessionID": "other-root", "part": map[string]any{"type": "tool", "tool": "read"}}
	b, _ = json.Marshal(unrelated)
	if observeEvents(cp, [][]byte{b}) {
		t.Fatal("unrelated session was counted as activity")
	}
	if cp["last_activity"] != oldActivity || cp["last_event_type"] != oldType || cp["root_session"] != "root-A" {
		t.Fatalf("unrelated event changed snapshot: %v", cp)
	}
}

func TestObserverBindsFirstSafeEventAndRejectsUnboundEvents(t *testing.T) {
	for _, event := range []map[string]any{
		{"type": "step_start", "part": map[string]any{"type": "step-start"}},
		{"type": "step_start", "sessionID": "https://host", "part": map[string]any{"type": "step-start"}},
		{"type": "retry", "sessionID": "bad/id", "attempt": 1},
	} {
		cp := map[string]any{}
		b, _ := json.Marshal(event)
		if observeEvents(cp, [][]byte{b}) || len(cp) != 0 {
			t.Fatalf("unsafe/unbound event mutated checkpoint: %#v", cp)
		}
	}
	for _, typ := range []string{"retry", "error"} {
		cp := map[string]any{}
		b, _ := json.Marshal(map[string]any{"type": typ, "sessionID": "root-first", "message": "SECRET"})
		if !observeEvents(cp, [][]byte{b}) || cp["root_session"] != "root-first" {
			t.Fatalf("%s did not bind first safe event: %v", typ, cp)
		}
	}
	cp := map[string]any{}
	tool, _ := json.Marshal(map[string]any{"type": "tool_use", "sessionID": "legacy-root", "part": map[string]any{"type": "tool", "tool": "read"}})
	if !observeEvents(cp, [][]byte{tool}) || cp["root_session"] != "legacy-root" {
		t.Fatalf("legacy tool-first event did not bind: %v", cp)
	}
}

func TestObserverProjectsOnlySafeCLIActivity(t *testing.T) {
	cp := map[string]any{"requested_agent": "orchestrator", "observed_model": "not_reported"}
	start := map[string]any{"type": "step_start", "sessionID": "root", "agent": "secret\nagent", "part": map[string]any{"type": "step-start"}}
	tool := map[string]any{"type": "tool_use", "sessionID": "root", "part": map[string]any{"type": "tool", "tool": "jira_search", "state": map[string]any{"status": "completed", "input": map[string]any{"token": "SECRET"}, "output": "private"}}}
	text := map[string]any{"type": "text", "sessionID": "root", "part": map[string]any{"type": "text", "text": "private prompt"}}
	var lines [][]byte
	for _, event := range []map[string]any{start, tool, text} {
		b, _ := json.Marshal(event)
		lines = append(lines, b)
	}
	if !observeEvents(cp, lines) {
		t.Fatal("events not observed")
	}
	if cp["root_session"] != "root" || cp["observed_agent"] != "unknown" || cp["observed_model"] != "not_reported" {
		t.Fatalf("bad binding/projection: %v", cp)
	}
	if cp["last_tool"] != "jira_search" || cp["last_tool_status"] != "completed" {
		t.Fatalf("tool state not accurately projected: %v", cp)
	}
	b, _ := json.Marshal(cp)
	for _, secret := range []string{"SECRET", "private", "secret"} {
		if strings.Contains(string(b), secret) {
			t.Fatalf("unsafe field leaked: %s", b)
		}
	}
}

func TestObserverSafeRetryErrorWaitAndRejectsHostileIdentifiers(t *testing.T) {
	cp := map[string]any{}
	events := []map[string]any{
		{"type": "step_finish", "sessionID": "https://evil", "part": map[string]any{"type": "wrong"}},
		{"type": "step_start", "sessionID": "root_ok", "part": map[string]any{"type": "step-start"}},
		{"type": "retry", "sessionID": "root_ok", "attempt": 2, "error": "SECRET", "nextRetryAt": "secret"},
		{"type": "error", "sessionID": "root_ok", "message": "SECRET BODY"},
		{"type": "background_wait", "sessionID": "root_ok", "jobs": []any{map[string]any{"title": "SECRET"}}},
		{"type": "tool_use", "sessionID": "root_ok", "part": map[string]any{"type": "tool", "tool": "https://host/path", "state": map[string]any{"status": "completed"}}},
	}
	var lines [][]byte
	for _, ev := range events {
		b, _ := json.Marshal(ev)
		lines = append(lines, b)
	}
	if !observeEvents(cp, lines) {
		t.Fatal("safe CLI events not observed")
	}
	if cp["root_session"] != "root_ok" || cp["last_tool"] != nil {
		t.Fatalf("hostile ID/tool accepted: %v", cp)
	}
	if cp["latest_activity"] != "background wait observed" {
		t.Fatalf("unexpected activity: %v", cp["latest_activity"])
	}
	b, _ := json.Marshal(cp)
	if strings.Contains(string(b), "SECRET") || strings.Contains(string(b), "https://") {
		t.Fatalf("unsafe data leaked: %s", b)
	}
}

func TestObserverDeduplicatesTextAndKeepsTerminalToolAcrossBatch(t *testing.T) {
	cp := map[string]any{}
	makeEvent := func(typ string, part map[string]any) []byte {
		b, _ := json.Marshal(map[string]any{"type": typ, "sessionID": "root", "part": part})
		return b
	}
	lines := [][]byte{makeEvent("step_start", map[string]any{"type": "step-start"}), makeEvent("tool_use", map[string]any{"type": "tool", "tool": "jira_search", "state": map[string]any{"status": "completed"}}), makeEvent("step_finish", map[string]any{"type": "step-finish"})}
	observeEvents(cp, lines)
	if cp["last_tool"] != "jira_search" || cp["last_tool_status"] != "completed" {
		t.Fatalf("tool transition lost: %v", cp)
	}
	text := makeEvent("text", map[string]any{"type": "text", "text": "sensitive"})
	cp["last_observation_at"] = int64(1)
	observeEvents(cp, [][]byte{text})
	before := cp["progress_observations"]
	observeEvents(cp, [][]byte{text})
	if before == cp["progress_observations"] || cp["last_observation_at"].(int64) <= 1 {
		t.Fatal("repeated text did not refresh observation timestamp")
	}
	b, _ := json.Marshal(cp)
	if strings.Contains(string(b), "sensitive") {
		t.Fatalf("text payload leaked: %s", b)
	}
}

func TestFinalDrainConsumesMultipleBoundedBatches(t *testing.T) {
	p := filepath.Join(t.TempDir(), "events.log")
	data := strings.Repeat("{\"type\":\"future.event\"}\n", 60000)
	data += `{"type":"tool_use","sessionID":"late-root","part":{"type":"tool","tool":"task","state":{"metadata":{"sessionID":"late-child"}}}}` + "\n"
	if err := os.WriteFile(p, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	cp := map[string]any{}
	offset, err := drainEvents(p, 0, cp)
	if err != nil || offset <= 1<<20 || cp["root_session"] != "late-root" {
		t.Fatalf("late event not drained: offset=%d cp=%v err=%v", offset, cp, err)
	}
	if children, ok := cp["child_sessions"].([]string); !ok || len(children) != 1 || children[0] != "late-child" {
		t.Fatalf("late child not drained: %v", cp)
	}
}

func TestInlineConfigAndCompanionPreflightFailures(t *testing.T) {
	src := companionSource{Executable: "/x/companion", Home: "/h", Config: "/c"}
	t.Setenv("OPENCODE_CONFIG_CONTENT", `{"model":"keep","mcp":{"servers":{"other":{"type":"remote"}}}}`)
	merged, e := mergedEnv(src)
	if e != nil {
		t.Fatal(e)
	}
	var mergedRaw string
	for _, v := range merged {
		if strings.HasPrefix(v, "OPENCODE_CONFIG_CONTENT=") {
			mergedRaw = strings.TrimPrefix(v, "OPENCODE_CONFIG_CONTENT=")
		}
	}
	var mergedObj map[string]any
	if json.Unmarshal([]byte(mergedRaw), &mergedObj) != nil || mergedObj["model"] != "keep" {
		t.Fatalf("inline config was not preserved: %s", mergedRaw)
	}
	servers := mergedObj["mcp"].(map[string]any)["servers"].(map[string]any)
	if servers["other"] == nil || servers["companion"].(map[string]any)["disabled"] != false {
		t.Fatalf("Companion merge mismatch: %v", servers)
	}
	for _, raw := range []string{"null", "[]", "{\"mcp\":null}", "{\"mcp\":{\"servers\":[]}}"} {
		t.Run(raw, func(t *testing.T) {
			t.Setenv("OPENCODE_CONFIG_CONTENT", raw)
			if _, e := mergedEnv(src); e == nil {
				t.Fatal("conflicting inline config accepted")
			}
		})
	}
	for _, failure := range []string{"remote", "dirty", "missing"} {
		t.Run(failure, func(t *testing.T) {
			c, _ := runtimeFixture(t, "idle")
			repo := filepath.Join(c.ProfileDir, "companion", "home", "main")
			switch failure {
			case "remote":
				_ = exec.Command("git", "-C", repo, "remote", "set-url", "origin", "https://wrong.invalid/repo").Run()
			case "dirty":
				_ = os.WriteFile(filepath.Join(repo, orgDocs[0]), []byte("changed"), 0600)
			case "missing":
				_ = os.Remove(filepath.Join(repo, orgDocs[0]))
			}
			if e := Run(context.Background(), c, io.Discard); e == nil {
				t.Fatal("preflight failure accepted")
			}
			if _, e := os.Stat(filepath.Join(c.StateDir, "checkpoint.json")); !os.IsNotExist(e) {
				t.Fatal("checkpoint written before Companion preflight")
			}
		})
	}
}

func TestUnknownIssueRequiresRunTargetAndRecoveryTracksUncertainty(t *testing.T) {
	d := t.TempDir()
	cp := map[string]any{"state": "recovery_required", "run_id": "invocation_1", "launch_stage": "spawn_pending"}
	if e := saveCheckpoint(d, cp); e != nil {
		t.Fatal(e)
	}
	c := config.Config{StateDir: d}
	if e := Cancel(c, "SOW-1"); e == nil {
		t.Fatal("unknown issue cancellation accepted")
	}
	if e := Cancel(c, "run:invocation_1"); e != nil {
		t.Fatal(e)
	}
	if e := Recover(c, "SOW-1", "checked"); e == nil {
		t.Fatal("unknown issue recovery accepted")
	}
	if e := Recover(c, "run:invocation_1", "checked process/worktree/remotes"); e != nil {
		t.Fatal(e)
	}
	got, e := Status(c)
	if e != nil || got["uncertain_launch"] != true {
		t.Fatalf("uncertainty not retained: %v %v", got, e)
	}
}

func TestStaleIssueAndRunTraversalRejected(t *testing.T) {
	d := t.TempDir()
	c := config.Config{StateDir: d}
	if e := os.WriteFile(filepath.Join(d, "task-context.json"), []byte(`{"task_key":"SOW-1"}`), 0600); e != nil {
		t.Fatal(e)
	}
	cp := map[string]any{"state": "running", "run_id": "run-1", "result_file": "x", "pid": 0}
	if e := saveCheckpoint(d, cp); e != nil {
		t.Fatal(e)
	}
	if e := Cancel(c, "SOW-1"); e == nil {
		t.Fatal("stale context authorized cancellation")
	}
	if e := Cancel(c, "run:../../checkpoint.json"); e == nil {
		t.Fatal("traversal run target accepted")
	}
	cp["state"] = "recovery_required"
	cp["result"] = map[string]any{"task": "SOW-2"}
	if e := saveCheckpoint(d, cp); e != nil {
		t.Fatal(e)
	}
	if e := Recover(c, "SOW-1", "reviewed"); e == nil {
		t.Fatal("mismatched issue recovered")
	}
	if e := Recover(c, "run:../../checkpoint.json", "reviewed"); e == nil {
		t.Fatal("traversal recovery target accepted")
	}
}

func TestRunTimeoutAndCancellationHelper(t *testing.T) {
	for _, mode := range []string{"sleep", "ignore"} {
		for _, cancel := range []bool{false, true} {
			t.Run(mode+"-"+strconv.FormatBool(cancel), func(t *testing.T) {
				c, _ := runtimeFixture(t, mode)
				c.MaxRuntimeSeconds = 1
				done := make(chan error, 1)
				go func() { done <- Run(context.Background(), c, io.Discard) }()
				if cancel {
					deadline := time.Now().Add(5 * time.Second)
					var cp map[string]any
					for time.Now().Before(deadline) {
						cp, _ = Status(c)
						if cp["state"] == "running" {
							break
						}
						time.Sleep(20 * time.Millisecond)
					}
					rid, _ := cp["run_id"].(string)
					if rid == "" {
						t.Fatal("run did not persist id")
					}
					if e := Cancel(c, "run:"+rid); e != nil {
						t.Fatal(e)
					}
				}
				select {
				case e := <-done:
					if e == nil {
						t.Fatal("expected interruption")
					}
					cp, ce := Status(c)
					if ce != nil {
						t.Fatal(ce)
					}
					if cp["state"] != "recovery_required" {
						t.Fatalf("interrupted state=%v", cp["state"])
					}
				case <-time.After(8 * time.Second):
					t.Fatal("run exceeded cleanup bound")
				}
			})
		}
	}
}

func TestSpawnIdentityFailureReapsAndRecordsPid(t *testing.T) {
	c, _ := runtimeFixture(t, "sleep")
	original := spawnedProcessInspector
	spawnedProcessInspector = func(int) (identity, error) { return identity{}, errors.New("injected identity uncertainty") }
	defer func() { spawnedProcessInspector = original }()
	if e := Run(context.Background(), c, io.Discard); e == nil {
		t.Fatal("identity failure accepted")
	}
	cp, e := Status(c)
	if e != nil {
		t.Fatal(e)
	}
	if cp["state"] != "recovery_required" || cp["uncertain_launch"] != true {
		t.Fatalf("missing uncertainty checkpoint: %v", cp)
	}
	pid, ok := numberInt(cp["pid"])
	if !ok {
		t.Fatalf("PID was not persisted: %v", cp)
	}
	if pidAlive(pid) {
		t.Fatalf("spawned helper %d was not reaped", pid)
	}
}

func TestUnknownProcessGroupScanNeverAuthorizesSignal(t *testing.T) {
	scan, signal := processGroupScan, signalProcessGroup
	defer func() { processGroupScan = scan; signalProcessGroup = signal }()
	called := false
	processGroupScan = func(identity) (bool, error) { return false, errors.New("injected enumeration failure") }
	signalProcessGroup = func(int, syscall.Signal) error { called = true; return nil }
	id := identity{PID: 54321, Group: 54321, Session: 54321, Start: "start", Boot: "boot"}
	if e := terminateGroup(id); e == nil {
		t.Fatal("unknown group scan was treated as safe")
	}
	if called {
		t.Fatal("signal sent without verified group ownership")
	}
}

func TestOldBootIsQuiescentWithoutSignalingCurrentPID(t *testing.T) {
	cmd := exec.Command("sleep", "5")
	setProcessGroup(cmd)
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	current, e := inspect(cmd.Process.Pid)
	if e != nil {
		t.Fatal(e)
	}
	old := current
	old.Boot += "-previous-boot"
	alive, e := scanGroup(old)
	if e != nil || alive {
		t.Fatalf("old boot should be verified quiescent: alive=%v err=%v", alive, e)
	}
	scan, signal := processGroupScan, signalProcessGroup
	defer func() { processGroupScan = scan; signalProcessGroup = signal }()
	signaled := false
	processGroupScan = scanGroup
	signalProcessGroup = func(int, syscall.Signal) error { signaled = true; return nil }
	if e = terminateGroup(old); e != nil {
		t.Fatal(e)
	}
	if signaled {
		t.Fatal("signaled a group from a previous boot")
	}
	d := t.TempDir()
	cp := map[string]any{"state": "recovery_required", "run_id": "old-run", "pid": current.PID, "identity": map[string]any{"pid": current.PID, "group": current.Group, "session": current.Session, "start": current.Start, "boot": old.Boot}}
	if e = saveCheckpoint(d, cp); e != nil {
		t.Fatal(e)
	}
	if e = Recover(config.Config{StateDir: d}, "run:old-run", "reconciled after reboot"); e != nil {
		t.Fatalf("recovery after reboot refused: %v", e)
	}
	if !pidAlive(cmd.Process.Pid) {
		t.Fatal("isolated fixture process was signaled")
	}
}

func TestCheckpointCompatibilityAndCorruption(t *testing.T) {
	d := t.TempDir()
	v := map[string]any{"state": "waiting", "run_id": "checkpoint-x"}
	if e := write(filepath.Join(d, "checkpoint.json"), v); e != nil {
		t.Fatal(e)
	}
	got, e := checkpoint(d)
	if e != nil || got["state"] != "waiting" {
		t.Fatalf("checkpoint fallback: %v %v", got, e)
	}
	if _, e = os.Stat(filepath.Join(d, "factory.sqlite3")); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(d, "checkpoint.json"), []byte("{"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = read(filepath.Join(d, "checkpoint.json")); e == nil {
		t.Fatal("malformed checkpoint accepted")
	}
	d2 := t.TempDir()
	_ = os.WriteFile(filepath.Join(d2, "checkpoint.json"), []byte("{"), 0600)
	if _, e = checkpoint(d2); e == nil {
		t.Fatal("corrupt compatibility checkpoint silently treated as idle")
	}
}
func TestUnfinishedDatabaseRunsGuard(t *testing.T) {
	d := t.TempDir()
	db, e := sqlOpen(filepath.Join(d, "runs.sqlite3"))
	if e != nil {
		t.Fatal(e)
	}
	_, e = db.Exec(`CREATE TABLE runs(run_id TEXT PRIMARY KEY,state TEXT,payload TEXT,started REAL,updated REAL)`)
	if e != nil {
		t.Fatal(e)
	}
	payload, _ := json.Marshal(map[string]any{"phase": "RUNNING"})
	_, e = db.Exec(`INSERT INTO runs VALUES('r','running',?,1,1)`, string(payload))
	db.Close()
	if e != nil {
		t.Fatal(e)
	}
	pending, e := unfinishedDatabaseRun(d)
	if e != nil || !pending {
		t.Fatalf("unfinished database run not detected: %v %v", pending, e)
	}
}
func TestParseEventsRequiresLastFinalAndChecksChildren(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "run.log")
	valid := map[string]any{"version": float64(1), "run_id": "abc", "outcome": "idle", "task": nil, "checkpoint": "ok"}
	b, _ := json.Marshal(valid)
	ev := map[string]any{"type": "text", "part": map[string]any{"type": "text", "text": string(b)}}
	line, _ := json.Marshal(ev)
	if e := os.WriteFile(p, append(append(line, '\n'), []byte(`{"type":"text","part":{"type":"text","text":"prose"}}`)...), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := parseEvents(p, "abc"); e == nil {
		t.Fatal("accepted prose after valid result")
	}
	child := map[string]any{"type": "tool_use", "part": map[string]any{"type": "tool", "tool": "task", "state": map[string]any{"status": "completed", "input": map[string]any{"background": true}}}}
	line, _ = json.Marshal(child)
	if e := os.WriteFile(p, append(append(line, '\n'), append(mustJSON(ev), '\n')...), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := parseEvents(p, "abc"); e == nil {
		t.Fatal("accepted background child")
	}
}

func TestDispatcherLockAndRecoveryLiveProcess(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "dispatcher.lock")
	f, e := lockFile(p)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = lockFile(p); e == nil {
		t.Fatal("second dispatcher acquired lock")
	}
	unlockFile(f)
	// A helper process gives recovery a live PID which must never be signalled.
	cmd := exec.Command("sleep", "5")
	setProcessGroup(cmd)
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	id, e := inspect(cmd.Process.Pid)
	if e != nil {
		t.Fatal(e)
	}
	cp := map[string]any{"state": "recovery_required", "run_id": "r", "pid": id.PID, "identity": map[string]any{"pid": id.PID, "group": id.Group, "session": id.Session, "start": id.Start, "boot": id.Boot}}
	if e = saveCheckpoint(d, cp); e != nil {
		t.Fatal(e)
	}
	if e = Recover(config.Config{StateDir: d}, "run:r", "human checked"); e == nil || !strings.Contains(e.Error(), "active or uncertain") {
		t.Fatalf("expected live-process recovery refusal, got %v", e)
	}
}
