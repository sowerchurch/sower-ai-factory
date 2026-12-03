package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sowerchurch/sower-ai-factory/internal/model"
	"github.com/sowerchurch/sower-ai-factory/internal/opencode"
	"github.com/sowerchurch/sower-ai-factory/internal/store"
)

type fakeRuntime struct {
	mu           sync.Mutex
	options      map[string]opencode.SessionOptions
	requests     []opencode.Request
	interrupts   []string
	interruptErr error
	send         func(context.Context, opencode.SessionOptions, opencode.Request) (opencode.Reply, error)
}

func (f *fakeRuntime) Health(context.Context) (opencode.Info, error) {
	return opencode.Info{Version: "2.0"}, nil
}
func (f *fakeRuntime) Create(_ context.Context, o opencode.SessionOptions) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.options == nil {
		f.options = map[string]opencode.SessionOptions{}
	}
	f.options[o.ID] = o
	return o.ID, nil
}
func (f *fakeRuntime) Send(ctx context.Context, req opencode.Request, _ func(opencode.Event) error) (opencode.Reply, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	o := f.options[req.SessionID]
	f.mu.Unlock()
	return f.send(ctx, o, req)
}
func (f *fakeRuntime) Interrupt(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.interrupts = append(f.interrupts, id)
	return f.interruptErr
}

func gitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
func fixture(t *testing.T, rt *fakeRuntime, opts model.Config) (*Engine, *store.Store, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(dir, "repo")
	if err = os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	gitTest(t, repo, "init", "-q")
	gitTest(t, repo, "config", "user.name", "Factory Test")
	gitTest(t, repo, "config", "user.email", "factory@example.test")
	if err = os.WriteFile(filepath.Join(repo, "README"), []byte("initial\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, repo, "add", "README")
	gitTest(t, repo, "commit", "-qm", "initial")
	st, err := store.Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	opts.ProjectDir = repo
	if opts.TimeoutSeconds == 0 {
		opts.TimeoutSeconds = 10
	}
	eng, err := New(context.Background(), opts, st, rt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng, st, repo
}
func finish(t *testing.T, e *Engine, st *store.Store, r model.Run) model.Run {
	t.Helper()
	e.mu.Lock()
	done := e.done
	e.mu.Unlock()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("run did not finish")
	}
	got, err := st.Get(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}
func reply(v any) opencode.Reply { b, _ := json.Marshal(v); return opencode.Reply{Text: string(b)} }

func TestOrchestratorStageContracts(t *testing.T) {
	for _, role := range []string{"builder", "scout"} {
		t.Run(role, func(t *testing.T) {
			const prompt = "Inspect the game without changing unrelated files."
			rt := &fakeRuntime{send: func(_ context.Context, o opencode.SessionOptions, req opencode.Request) (opencode.Reply, error) {
				if !strings.Contains(req.Text, prompt) || !strings.Contains(req.Text, "installed OMO Slim Orchestrator") {
					t.Errorf("missing request or runtime contract: %s", req.Text)
				}
				if role == "builder" {
					if !strings.Contains(req.Text, "Use native specialists") || !strings.Contains(req.Text, `Configured test command: "npm test"`) || strings.Contains(req.Text, "delegation are unavailable") {
						t.Errorf("builder cannot delegate or verify: %s", req.Text)
					}
					return reply(model.Envelope{Status: "success"}), nil
				}
				if !strings.Contains(req.Text, "forbids shell access and delegation") {
					t.Errorf("narrow stage lost constraints: %s", req.Text)
				}
				path := filepath.Join(o.HandoffDir, "scout_findings.md")
				if err := os.WriteFile(path, []byte("findings"), 0600); err != nil {
					return opencode.Reply{}, err
				}
				return reply(model.Envelope{Status: "success", Artifacts: []string{path}}), nil
			}}
			e, st, _ := fixture(t, rt, model.Config{TestCommand: "npm test"})
			r, err := e.Start(model.StartRequest{Workflow: "prompt", Agent: role, Prompt: prompt})
			if err != nil {
				t.Fatal(err)
			}
			got := finish(t, e, st, r)
			if got.Status != "accepted" || got.RuntimeAgent != "orchestrator" {
				t.Fatalf("run: %+v", got)
			}
		})
	}
}

func unbornFixture(t *testing.T, rt *fakeRuntime) (*Engine, *store.Store, string) {
	t.Helper()
	root := unbornRepo(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e, err := New(context.Background(), model.Config{ProjectDir: root, TestCommand: "true", MaxAttempts: 1}, st, rt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e, st, root
}

func TestUnbornPromptScout(t *testing.T) {
	rt := &fakeRuntime{send: func(_ context.Context, o opencode.SessionOptions, _ opencode.Request) (opencode.Reply, error) {
		p := filepath.Join(o.HandoffDir, "scout_findings.md")
		if err := os.WriteFile(p, []byte("findings"), 0600); err != nil {
			return opencode.Reply{}, err
		}
		return reply(model.Envelope{Status: "success", Artifacts: []string{p}}), nil
	}}
	e, st, root := unbornFixture(t, rt)
	r, err := e.Start(model.StartRequest{Workflow: "prompt", Agent: "scout", Prompt: "find"})
	if err != nil {
		t.Fatal(err)
	}
	got := finish(t, e, st, r)
	if got.Status != "accepted" || got.Baseline != "" {
		t.Fatalf("run: %+v", got)
	}
	if s := snapshot(t, root); s.Head != "" {
		t.Fatal("scout created a commit")
	}
}

func TestUnbornPolicies(t *testing.T) {
	rt := &fakeRuntime{send: func(_ context.Context, o opencode.SessionOptions, _ opencode.Request) (opencode.Reply, error) {
		if err := os.WriteFile(filepath.Join(o.Directory, "forbidden"), []byte("keep"), 0600); err != nil {
			return opencode.Reply{}, err
		}
		return reply(model.Envelope{Status: "success"}), nil
	}}
	e, st, root := unbornFixture(t, rt)
	r, err := e.Start(model.StartRequest{Workflow: "prompt", Agent: "scout", Prompt: "find"})
	if err != nil {
		t.Fatal(err)
	}
	got := finish(t, e, st, r)
	if got.Status != "failed" || !strings.Contains(got.Error, "write policy") {
		t.Fatalf("scout wrote file: %+v", got)
	}
	if _, err := e.Start(model.StartRequest{Workflow: "plan_build", Prompt: "build"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "clean checkout") {
		t.Fatalf("dirty unborn checkout accepted: %v", err)
	}
	testGit(t, root, "add", "forbidden")
	index := testGit(t, root, "ls-files", "--stage")
	if _, err := e.Start(model.StartRequest{Workflow: "plan_build", Prompt: "build"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("staged unborn checkout accepted: %v", err)
	}
	if testGit(t, root, "ls-files", "--stage") != index {
		t.Fatal("staged content changed")
	}
}

func TestUnbornSimpleSDLCLifecycle(t *testing.T) {
	rt := &fakeRuntime{send: func(_ context.Context, o opencode.SessionOptions, req opencode.Request) (opencode.Reply, error) {
		write := func(p, text string) error {
			if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
				return err
			}
			return os.WriteFile(p, []byte(text), 0600)
		}
		env := model.Envelope{Status: "success", Summary: o.Role}
		switch o.Role {
		case "planner":
			p := filepath.Join(o.HandoffDir, "plan.md")
			if err := write(p, "plan"); err != nil {
				return opencode.Reply{}, err
			}
			if err := write(filepath.Join(o.Directory, "specs/plan.md"), "plan"); err != nil {
				return opencode.Reply{}, err
			}
			env.Artifacts = []string{p, "specs/plan.md"}
		case "builder":
			if err := write(filepath.Join(o.Directory, "game.txt"), "tic-tac-toe"); err != nil {
				return opencode.Reply{}, err
			}
			env.ChangedFiles = []string{"game.txt"}
		case "reviewer":
			p := filepath.Join(o.HandoffDir, "review.md")
			if err := write(p, "approved"); err != nil {
				return opencode.Reply{}, err
			}
			yes := true
			env.Approved, env.Artifacts = &yes, []string{p}
		case "documenter":
			diff, err := os.ReadFile(filepath.Join(o.HandoffDir, "changes.diff"))
			if err != nil {
				return opencode.Reply{}, err
			}
			if !strings.Contains(string(diff), "+tic-tac-toe") || !strings.Contains(string(diff), "+plan") {
				return opencode.Reply{}, fmt.Errorf("missing root diff: %s", diff)
			}
			p := filepath.Join(o.HandoffDir, "document.md")
			if err := write(p, "document"); err != nil {
				return opencode.Reply{}, err
			}
			if err := write(filepath.Join(o.Directory, "app_docs/game.md"), "game"); err != nil {
				return opencode.Reply{}, err
			}
			env.DocumentPath, env.Artifacts = "app_docs/game.md", []string{p, "app_docs/game.md"}
		}
		return reply(env), nil
	}}
	e, st, root := unbornFixture(t, rt)
	r, err := e.Start(model.StartRequest{Workflow: "simple_sdlc", Prompt: "build"})
	if err != nil {
		t.Fatal(err)
	}
	got := finish(t, e, st, r)
	if got.Status != "accepted" {
		t.Fatalf("run: %+v", got)
	}
	if count := testGit(t, root, "rev-list", "--count", "HEAD"); count != "3" {
		t.Fatalf("commits: %s", count)
	}
	if parents := strings.Fields(testGit(t, root, "rev-list", "--parents", "--max-parents=0", "HEAD")); len(parents) != 1 {
		t.Fatalf("root parents: %v", parents)
	}
	if err := requireClean(context.Background(), root); err != nil {
		t.Fatal(err)
	}
}

func TestCorrectionReusesSessionAndPersistsAudit(t *testing.T) {
	calls := 0
	rt := &fakeRuntime{}
	rt.send = func(_ context.Context, o opencode.SessionOptions, _ opencode.Request) (opencode.Reply, error) {
		calls++
		if calls == 1 {
			return opencode.Reply{Text: "invalid"}, nil
		}
		p := filepath.Join(o.HandoffDir, "scout_findings.md")
		if err := os.WriteFile(p, []byte("found"), 0600); err != nil {
			return opencode.Reply{}, err
		}
		return reply(model.Envelope{Status: "success", Artifacts: []string{p}}), nil
	}
	e, st, _ := fixture(t, rt, model.Config{})
	started, err := e.Start(model.StartRequest{Workflow: "scout", Prompt: "find it"})
	if err != nil {
		t.Fatal(err)
	}
	got := finish(t, e, st, started)
	if got.Status != "accepted" || calls != 2 {
		t.Fatalf("run=%+v calls=%d", got, calls)
	}
	if len(rt.requests) != 2 || rt.requests[0].SessionID != rt.requests[1].SessionID || rt.requests[0].MessageID == rt.requests[1].MessageID {
		t.Fatalf("requests: %+v", rt.requests)
	}
	page, err := st.Events(got.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	invalid := false
	for _, ev := range page.Events {
		if ev.Name == "invalid" {
			invalid = true
		}
	}
	if !invalid {
		t.Fatal("invalid attempt not persisted")
	}
	if _, err = os.Stat(filepath.Join(got.ArtifactDir, got.Phases[0].ID+"-2-prompt.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestFixRetestsBeforeCommit(t *testing.T) {
	calls := 0
	rt := &fakeRuntime{}
	rt.send = func(_ context.Context, o opencode.SessionOptions, _ opencode.Request) (opencode.Reply, error) {
		if o.Role == "planner" {
			if err := os.MkdirAll(filepath.Join(o.Directory, "specs"), 0700); err != nil {
				return opencode.Reply{}, err
			}
			a := filepath.Join(o.HandoffDir, "plan.md")
			b := filepath.Join(o.Directory, "specs", "plan.md")
			if err := os.WriteFile(a, []byte("plan"), 0600); err != nil {
				return opencode.Reply{}, err
			}
			if err := os.WriteFile(b, []byte("plan"), 0600); err != nil {
				return opencode.Reply{}, err
			}
			return reply(model.Envelope{Status: "success", Summary: "plan", Artifacts: []string{a, "specs/plan.md"}}), nil
		}
		calls++
		content := "no\n"
		if calls > 1 {
			content = "yes\n"
		}
		if err := os.WriteFile(filepath.Join(o.Directory, "result.txt"), []byte(content), 0600); err != nil {
			return opencode.Reply{}, err
		}
		return reply(model.Envelope{Status: "success", Summary: "build", ChangedFiles: []string{"result.txt"}}), nil
	}
	e, st, repo := fixture(t, rt, model.Config{TestCommand: "grep -q yes result.txt"})
	started, err := e.Start(model.StartRequest{Workflow: "plan_build_test", Prompt: "build"})
	if err != nil {
		t.Fatal(err)
	}
	got := finish(t, e, st, started)
	if got.Status != "accepted" || calls != 2 {
		t.Fatalf("run=%+v calls=%d", got, calls)
	}
	if gitTest(t, repo, "show", "HEAD:result.txt") != "yes" {
		t.Fatal("committed wrong content")
	}
	tests := 0
	for _, p := range got.Phases {
		if strings.HasPrefix(p.Name, "test_") {
			tests++
			wantExit := 1
			if tests == 2 {
				wantExit = 0
			}
			if len(p.Checks) != 1 || p.Checks[0].Command != "grep -q yes result.txt" || p.Checks[0].ExitCode != wantExit || p.Checks[0].DurationSeconds <= 0 {
				t.Fatalf("test command evidence: %+v", p.Checks)
			}
		}
	}
	if tests != 2 {
		t.Fatalf("got %d tests", tests)
	}
}

func TestCancellationSettlesAndRecovery(t *testing.T) {
	entered := make(chan struct{})
	rt := &fakeRuntime{}
	rt.send = func(ctx context.Context, _ opencode.SessionOptions, _ opencode.Request) (opencode.Reply, error) {
		close(entered)
		<-ctx.Done()
		return opencode.Reply{}, ctx.Err()
	}
	e, st, _ := fixture(t, rt, model.Config{})
	started, err := e.Start(model.StartRequest{Workflow: "scout", Prompt: "find"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if err = e.Cancel(started.ID); err != nil {
		t.Fatal(err)
	}
	got := finish(t, e, st, started)
	if got.Status != "cancelled" || len(rt.interrupts) != 1 {
		t.Fatalf("run=%+v interrupts=%v", got, rt.interrupts)
	}
	old := model.Run{ID: "run_old", Status: "running", Runtime: "local-service", Sessions: map[string]string{"scout": "ses_sower_old"}, Phases: []model.Phase{{Status: "running"}}}
	if err = st.Save(old, model.Event{RunID: old.ID}); err != nil {
		t.Fatal(err)
	}
	recovered, err := New(context.Background(), e.cfg, st, rt)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	old, err = st.Get(old.ID)
	if err != nil || old.Status != "interrupted" || old.Phases[0].Status != "interrupted" || len(rt.interrupts) != 2 {
		t.Fatalf("recovered=%+v interrupts=%v err=%v", old, rt.interrupts, err)
	}
}

func TestInventoryAndValidation(t *testing.T) {
	if len(Agents()) != 5 || len(Workflows()) != 12 {
		t.Fatalf("agents=%d workflows=%d", len(Agents()), len(Workflows()))
	}
	rt := &fakeRuntime{}
	e, _, _ := fixture(t, rt, model.Config{})
	if _, err := e.Start(model.StartRequest{Workflow: "quality"}); err == nil {
		t.Fatal("missing commands accepted")
	}
	if _, err := e.Start(model.StartRequest{Workflow: "scout", Prompt: strings.Repeat("x", 32001)}); err == nil {
		t.Fatal("oversized prompt accepted")
	}
}

func TestCommandTimeoutKillsDescendants(t *testing.T) {
	rt := &fakeRuntime{}
	e, st, repo := fixture(t, rt, model.Config{TimeoutSeconds: 1, TestCommand: "(sleep 2; echo survived > escaped) & wait", QualityCommand: "true"})
	started, err := e.Start(model.StartRequest{Workflow: "quality"})
	if err != nil {
		t.Fatal(err)
	}
	got := finish(t, e, st, started)
	if got.Status != "interrupted" {
		t.Fatalf("run status %s error %s", got.Status, got.Error)
	}
	time.Sleep(2200 * time.Millisecond)
	if _, err = os.Stat(filepath.Join(repo, "escaped")); !os.IsNotExist(err) {
		t.Fatalf("descendant survived: %v", err)
	}
}

func TestArtifactEscapeRejected(t *testing.T) {
	rt := &fakeRuntime{}
	rt.send = func(_ context.Context, o opencode.SessionOptions, _ opencode.Request) (opencode.Reply, error) {
		outside := filepath.Join(filepath.Dir(o.Directory), "outside")
		if err := os.WriteFile(outside, []byte("secret"), 0600); err != nil {
			return opencode.Reply{}, err
		}
		link := filepath.Join(o.HandoffDir, "scout_findings.md")
		if err := os.Symlink(outside, link); err != nil && !os.IsExist(err) {
			return opencode.Reply{}, err
		}
		return reply(model.Envelope{Status: "success", Artifacts: []string{link}}), nil
	}
	e, st, _ := fixture(t, rt, model.Config{MaxAttempts: 1})
	started, err := e.Start(model.StartRequest{Workflow: "scout", Prompt: "find"})
	if err != nil {
		t.Fatal(err)
	}
	got := finish(t, e, st, started)
	if got.Status != "failed" {
		t.Fatal(fmt.Sprintf("escape accepted: %+v", got))
	}
}

func TestReviewRejectionFailsRun(t *testing.T) {
	rt := &fakeRuntime{}
	rt.send = func(_ context.Context, o opencode.SessionOptions, _ opencode.Request) (opencode.Reply, error) {
		if o.Role == "builder" {
			if err := os.WriteFile(filepath.Join(o.Directory, "result.txt"), []byte("work"), 0600); err != nil {
				return opencode.Reply{}, err
			}
			return reply(model.Envelope{Status: "success", ChangedFiles: []string{"result.txt"}}), nil
		}
		p := filepath.Join(o.HandoffDir, "review.md")
		if err := os.WriteFile(p, []byte("not approved"), 0600); err != nil {
			return opencode.Reply{}, err
		}
		no := false
		return reply(model.Envelope{Status: "success", Approved: &no, Blocking: []string{"not done"}, Artifacts: []string{p}}), nil
	}
	e, st, _ := fixture(t, rt, model.Config{MaxAttempts: 1})
	started, err := e.Start(model.StartRequest{Workflow: "build_review", Prompt: "build"})
	if err != nil {
		t.Fatal(err)
	}
	got := finish(t, e, st, started)
	if got.Status != "failed" || !strings.Contains(got.Error, "not approved") {
		t.Fatalf("review failure: %+v", got)
	}
}

func TestFailedSettlementKeepsFactoryBusyAndCloseFails(t *testing.T) {
	entered := make(chan struct{})
	rt := &fakeRuntime{interruptErr: fmt.Errorf("interrupt unavailable")}
	rt.send = func(ctx context.Context, _ opencode.SessionOptions, _ opencode.Request) (opencode.Reply, error) {
		close(entered)
		<-ctx.Done()
		return opencode.Reply{}, ctx.Err()
	}
	e, st, _ := fixture(t, rt, model.Config{})
	run, err := e.Start(model.StartRequest{Workflow: "scout", Prompt: "find"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if err = e.Cancel(run.ID); err != nil {
		t.Fatal(err)
	}
	got := finish(t, e, st, run)
	if got.Status != "running" {
		t.Fatalf("unsettled run finalized: %s", got.Status)
	}
	if _, err = e.Start(model.StartRequest{Workflow: "scout", Prompt: "other"}); !errors.Is(err, ErrBusy) {
		t.Fatalf("factory not busy: %v", err)
	}
	if err = e.Close(); err == nil {
		t.Fatal("Close hid settlement failure")
	}
}

func TestRecoverySettlesRecordedCommand(t *testing.T) {
	rt := &fakeRuntime{}
	e, st, _ := fixture(t, rt, model.Config{})
	run := model.Run{ID: "run_command", Status: "running", Runtime: "local-service", Sessions: map[string]string{}, Phases: []model.Phase{{ID: "phase_old", Status: "running"}}}
	run.ArtifactDir = filepath.Join(st.Dir(), "runs", run.ID)
	if err := os.MkdirAll(run.ArtifactDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(run, model.Event{RunID: run.ID}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", "exec sleep 30")
	setProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	process, err := inspectSpawn(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.recordProcess(&run, "phase_old", process); err != nil {
		t.Fatal(err)
	}
	recovered, err := New(context.Background(), e.cfg, st, rt)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	got, err := st.Get(run.ID)
	if err != nil || got.Status != "interrupted" {
		t.Fatalf("run=%+v err=%v", got, err)
	}
	if err = cmd.Wait(); err == nil {
		t.Fatal("recovered command was not terminated")
	}
	if _, err = os.Stat(filepath.Join(run.ArtifactDir, "phase_old-process.json")); !os.IsNotExist(err) {
		t.Fatalf("process record retained: %v", err)
	}
}
