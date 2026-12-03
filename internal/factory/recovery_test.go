package factory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sowerchurch/sower-ai-factory/internal/model"
	"github.com/sowerchurch/sower-ai-factory/internal/opencode"
)

type resolverTimeoutRuntime struct{ *questionTestRuntime }

type createRecoveryRuntime struct {
	*fakeRuntime
	create func(context.Context, opencode.SessionOptions) (string, error)
}

func (rt *createRecoveryRuntime) Create(ctx context.Context, opts opencode.SessionOptions) (string, error) {
	return rt.create(ctx, opts)
}

func TestRecoveryDuringSessionCreationUsesPreparedIDs(t *testing.T) {
	entered := make(chan struct{})
	base := &fakeRuntime{send: func(_ context.Context, _ opencode.SessionOptions, req opencode.Request) (opencode.Reply, error) {
		if !req.Resume {
			t.Error("prepared message did not reconcile")
		}
		return reply(model.Envelope{Status: "success"}), nil
	}}
	e, st, _ := fixture(t, base, model.Config{})
	var calls []opencode.SessionOptions
	rt := &createRecoveryRuntime{fakeRuntime: base}
	rt.create = func(ctx context.Context, opts opencode.SessionOptions) (string, error) {
		calls = append(calls, opts)
		if len(calls) == 1 {
			observe := ctx.Value(observerKey{}).(func(opencode.ConnectionEvent) error)
			if err := observe(opencode.ConnectionEvent{Waiting: true, Attempt: 1, RetryAt: time.Now().Add(time.Second), Error: "offline"}); err != nil {
				return "", err
			}
			close(entered)
			<-ctx.Done()
			return "", ctx.Err()
		}
		return base.Create(ctx, opts)
	}
	e.rt = rt
	r, err := e.Start(model.StartRequest{Workflow: "build", Prompt: "build"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	saved, err := st.Get(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	cp := saved.Checkpoint.Phases[0]
	if saved.Status != "waiting_for_connection" || cp.Session == "" || cp.Message == "" || cp.SessionCreated {
		t.Fatalf("unprepared checkpoint: %+v", saved)
	}
	e2, err := New(context.Background(), e.cfg, st, rt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e2.Close() })
	got := finish(t, e2, st, r)
	if got.Status != "accepted" {
		t.Fatalf("run: %+v", got)
	}
	if len(calls) != 2 || calls[0].ID != calls[1].ID || calls[1].Resume || len(base.requests) != 1 || base.requests[0].MessageID != cp.Message || base.requests[0].SessionID != cp.Session {
		t.Fatalf("identities not reconciled: %+v %+v", calls, base.requests)
	}
}

func TestRecoveryMissingConfirmedSessionDoesNotRecreate(t *testing.T) {
	entered := make(chan struct{})
	base := &fakeRuntime{send: func(ctx context.Context, _ opencode.SessionOptions, _ opencode.Request) (opencode.Reply, error) {
		close(entered)
		<-ctx.Done()
		return opencode.Reply{}, ctx.Err()
	}}
	e, st, _ := fixture(t, base, model.Config{})
	r, err := e.Start(model.StartRequest{Workflow: "build", Prompt: "build"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	saved, err := st.Get(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !saved.Checkpoint.Phases[0].SessionCreated {
		t.Fatal("session creation was not persisted")
	}
	called := false
	rt := &createRecoveryRuntime{fakeRuntime: base}
	rt.create = func(_ context.Context, opts opencode.SessionOptions) (string, error) {
		called = true
		if !opts.Resume {
			t.Error("missing confirmed session could be recreated")
		}
		return "", errors.New("confirmed session missing")
	}
	e2, err := New(context.Background(), e.cfg, st, rt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e2.Close() })
	got := finish(t, e2, st, r)
	if !called || got.Status != "failed" || !strings.Contains(got.Error, "session missing") || len(base.requests) != 1 {
		t.Fatalf("run: %+v requests=%+v", got, base.requests)
	}
}

func (rt *resolverTimeoutRuntime) Send(ctx context.Context, req opencode.Request, cb func(opencode.Event) error) (opencode.Reply, error) {
	rt.mu.Lock()
	role := rt.options[req.SessionID].Role
	rt.mu.Unlock()
	if role == "resolver" {
		observe := ctx.Value(observerKey{}).(func(opencode.ConnectionEvent) error)
		if err := observe(opencode.ConnectionEvent{Waiting: true, Source: "transport", Attempt: 1, RetryAt: time.Now().Add(time.Second), Error: "offline"}); err != nil {
			return opencode.Reply{}, err
		}
		return opencode.Reply{}, errors.New("resolver timed out")
	}
	result, err := rt.questionTestRuntime.Send(ctx, req, cb)
	if err != nil {
		return result, err
	}
	<-ctx.Done()
	return opencode.Reply{}, ctx.Err()
}

func TestResolverWaitClearedBeforeHumanAndBudgetResumes(t *testing.T) {
	e, st, rt := questionFixture(t, questionResolution{})
	e.cfg.TimeoutSeconds = 1
	e.rt = &resolverTimeoutRuntime{rt}
	r, err := e.Start(model.StartRequest{Workflow: "prompt", Agent: "builder", Prompt: "Choose implementation."})
	if err != nil {
		t.Fatal(err)
	}
	waiting := waitForInput(t, st, r.ID)
	if waiting.Status != "running" || waiting.Connection != nil {
		t.Fatalf("resolver wait leaked: %+v", waiting)
	}
	time.Sleep(1100 * time.Millisecond)
	if err := e.AnswerQuestion(context.Background(), r.ID, waiting.Questions[0].ID, map[string]any{"q0": "vanilla"}); err != nil {
		t.Fatal(err)
	}
	got := finish(t, e, st, r)
	if got.Status != "interrupted" || !strings.Contains(got.Error, "deadline") {
		t.Fatalf("budget did not resume: %+v", got)
	}
}

func TestScopedObserverDoesNotClearParentWait(t *testing.T) {
	waits := map[string]bool{"transport": true}
	parent := func(ev opencode.ConnectionEvent) error {
		if ev.Waiting {
			waits[ev.Source] = true
		} else {
			delete(waits, ev.Source)
		}
		return nil
	}
	observe, clear := scopedObserver(parent, "resolver:one")
	if err := observe(opencode.ConnectionEvent{Waiting: true, Source: "transport"}); err != nil {
		t.Fatal(err)
	}
	if err := clear(); err != nil {
		t.Fatal(err)
	}
	if len(waits) != 1 || !waits["transport"] {
		t.Fatalf("root wait cleared: %+v", waits)
	}
}

func TestBudgetNestedWaitsAndCancellation(t *testing.T) {
	b, cancel := newExecutionContext(100 * time.Millisecond)
	defer cancel()
	resumeHuman, resumeNetwork := b.pause(), b.pause()
	resumeHuman()
	time.Sleep(150 * time.Millisecond)
	if b.Err() != nil {
		t.Fatalf("network wait consumed active budget: %v", b.Err())
	}
	resumeNetwork()
	select {
	case <-b.Done():
		if !errors.Is(b.Err(), context.DeadlineExceeded) {
			t.Fatalf("budget: %v", b.Err())
		}
	case <-time.After(time.Second):
		t.Fatal("budget did not resume")
	}
	b2, stop := newExecutionContext(time.Second)
	resume := b2.pause()
	before := b2.left()
	stop()
	resume()
	if b2.left() != before || !errors.Is(b2.Err(), context.Canceled) {
		t.Fatal("cancellation charged paused time")
	}
}

func TestRecoveryReplaysFailedCommandAndResumesMessage(t *testing.T) {
	entered := make(chan struct{})
	count := 0
	rt := &fakeRuntime{send: func(ctx context.Context, _ opencode.SessionOptions, req opencode.Request) (opencode.Reply, error) {
		count++
		if count == 2 {
			close(entered)
			<-ctx.Done()
			return opencode.Reply{}, ctx.Err()
		}
		if count == 3 && !req.Resume {
			t.Error("active message was not resumed")
		}
		return reply(model.Envelope{Status: "success"}), nil
	}}
	counter := filepath.Join(t.TempDir(), "count")
	command := "echo run >> '" + counter + "'; [ $(wc -l < '" + counter + "') -gt 1 ]"
	e, st, _ := fixture(t, rt, model.Config{TestCommand: command})
	r, err := e.Start(model.StartRequest{Workflow: "build_test", Prompt: "build"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("fix stage did not start")
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	saved, err := st.Get(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != "running" || len(saved.Phases) != 3 || saved.Phases[1].Status != "failed" {
		t.Fatalf("checkpoint: %+v", saved)
	}
	if !saved.Checkpoint.Phases[1].Normal {
		t.Fatal("failed test command must retain normal return")
	}
	e2, err := New(context.Background(), e.cfg, st, rt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e2.Close() })
	got := finish(t, e2, st, r)
	if got.Status != "accepted" {
		t.Fatalf("recovered run: %+v", got)
	}
	data, err := os.ReadFile(counter)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "run\nrun\n" {
		t.Fatalf("command rerun: %q", data)
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if len(rt.requests) != 3 || rt.requests[1].MessageID != rt.requests[2].MessageID || rt.requests[1].SessionID != rt.requests[2].SessionID || rt.requests[1].Text != rt.requests[2].Text {
		t.Fatalf("requests: %+v", rt.requests)
	}
}

func TestCancelFollowedByCloseDoesNotSuspend(t *testing.T) {
	entered := make(chan struct{})
	rt := &fakeRuntime{send: func(ctx context.Context, _ opencode.SessionOptions, _ opencode.Request) (opencode.Reply, error) {
		close(entered)
		<-ctx.Done()
		return opencode.Reply{}, ctx.Err()
	}}
	e, st, _ := fixture(t, rt, model.Config{})
	r, err := e.Start(model.StartRequest{Workflow: "build", Prompt: "build"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := e.Cancel(r.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := st.Get(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "cancelled" || len(rt.interrupts) == 0 {
		t.Fatalf("cancel became suspension: %+v", got)
	}
}

func TestRecoveryPreservesPendingQuestion(t *testing.T) {
	e, st, rt := questionFixture(t, questionResolution{Status: "needs_user", Reason: "Need your decision."})
	r, err := e.Start(model.StartRequest{Workflow: "prompt", Agent: "builder", Prompt: "Choose implementation."})
	if err != nil {
		t.Fatal(err)
	}
	first := waitForInput(t, st, r.ID)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	saved, err := st.Get(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Questions[0].Status != "needs_user" {
		t.Fatalf("question lost: %+v", saved.Questions)
	}
	e2, err := New(context.Background(), e.cfg, st, rt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e2.Close() })
	waitForInput(t, st, r.ID)
	// The persisted status can precede registration of the resumed answer endpoint.
	deadline := time.Now().Add(5 * time.Second)
	for {
		err = e2.AnswerQuestion(context.Background(), r.ID, first.Questions[0].ID, map[string]any{"q0": "vanilla"})
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	got := finish(t, e2, st, r)
	if got.Status != "accepted" || len(got.Questions) != 1 {
		t.Fatalf("run: %+v", got)
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	resolvers := 0
	for _, req := range rt.requests {
		if rt.options[req.SessionID].Role == "resolver" {
			resolvers++
		}
	}
	if resolvers != 1 {
		t.Fatalf("resolver reran %d times", resolvers)
	}
}

func TestRecoveryRejectsChangedTemplates(t *testing.T) {
	entered := make(chan struct{})
	rt := &fakeRuntime{send: func(ctx context.Context, _ opencode.SessionOptions, _ opencode.Request) (opencode.Reply, error) {
		close(entered)
		<-ctx.Done()
		return opencode.Reply{}, ctx.Err()
	}}
	template := filepath.Join(t.TempDir(), "builder.txt")
	if err := os.WriteFile(template, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	e, st, _ := fixture(t, rt, model.Config{Agents: map[string]model.AgentConfig{"builder": {System: template}}})
	r, err := e.Start(model.StartRequest{Workflow: "build", Prompt: "build"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(template, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	e2, err := New(context.Background(), e.cfg, st, rt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e2.Close() })
	got, err := st.Get(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "interrupted" || !strings.Contains(got.Error, "template") {
		t.Fatalf("run: %+v", got)
	}
}

func TestRecoveryRefusalRequiresSessionSettlement(t *testing.T) {
	e, st, rt := questionFixture(t, questionResolution{Status: "needs_user", Reason: "Need your decision."})
	r, err := e.Start(model.StartRequest{Workflow: "prompt", Agent: "builder", Prompt: "Choose implementation."})
	if err != nil {
		t.Fatal(err)
	}
	waitForInput(t, st, r.ID)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := e.cfg
	cfg.TestCommand = "changed"
	rt.interruptErr = errors.New("offline")
	if _, err := New(context.Background(), cfg, st, rt); err == nil {
		t.Fatal("unsafe recovery released active session")
	}
	got, err := st.Get(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "running" || got.Questions[0].Status != "needs_user" {
		t.Fatalf("unsettled run finalized: %+v", got)
	}
	rt.interruptErr = nil
	e2, err := New(context.Background(), cfg, st, rt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e2.Close() })
	got, err = st.Get(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "interrupted" || got.Phases[0].Status != "interrupted" || got.Questions[0].Status != "expired" {
		t.Fatalf("refusal was not finalized: %+v", got)
	}
}

func TestRecoveryRefusesUnknownLocalPhase(t *testing.T) {
	entered := make(chan struct{})
	rt := &fakeRuntime{send: func(ctx context.Context, _ opencode.SessionOptions, _ opencode.Request) (opencode.Reply, error) {
		close(entered)
		<-ctx.Done()
		return opencode.Reply{}, ctx.Err()
	}}
	e, st, _ := fixture(t, rt, model.Config{})
	r, err := e.Start(model.StartRequest{Workflow: "build", Prompt: "build"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	saved, err := st.Get(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	saved.Checkpoint.Phases[0].Kind = "code"
	if err := st.Save(saved, model.Event{RunID: r.ID, Type: "test"}); err != nil {
		t.Fatal(err)
	}
	e2, err := New(context.Background(), e.cfg, st, rt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e2.Close() })
	got, err := st.Get(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "interrupted" || !strings.Contains(got.Error, "outcome unknown") || !strings.Contains(got.Error, "not be rerun") {
		t.Fatalf("run: %+v", got)
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if len(rt.requests) != 1 || len(rt.interrupts) == 0 {
		t.Fatalf("unexpected runtime actions: %+v %+v", rt.requests, rt.interrupts)
	}
}

func TestRecoveryRejectsChangedIndex(t *testing.T) {
	entered := make(chan struct{})
	rt := &fakeRuntime{send: func(ctx context.Context, _ opencode.SessionOptions, _ opencode.Request) (opencode.Reply, error) {
		close(entered)
		<-ctx.Done()
		return opencode.Reply{}, ctx.Err()
	}}
	e, st, root := fixture(t, rt, model.Config{})
	r, err := e.Start(model.StartRequest{Workflow: "build", Prompt: "build"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "new"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", "new")
	e2, err := New(context.Background(), e.cfg, st, rt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e2.Close() })
	got, err := st.Get(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "interrupted" || !strings.Contains(got.Error, "index") {
		t.Fatalf("run: %+v", got)
	}
}

func TestRecoveryRepeatedPhaseNamesUseOrder(t *testing.T) {
	key, err := fingerprint("input")
	if err != nil {
		t.Fatal(err)
	}
	r := &model.Run{Checkpoint: &model.Checkpoint{Phases: []model.PhaseCheckpoint{
		{PhaseID: "first", Kind: "agent", Owner: "builder", Input: key, Finished: true, Normal: true, Envelope: model.Envelope{Summary: "first"}},
		{PhaseID: "second", Kind: "agent", Owner: "builder", Input: key, Finished: true, Normal: true, Envelope: model.Envelope{Summary: "second"}},
	}}, Phases: []model.Phase{{ID: "first", Name: "same"}, {ID: "second", Name: "same"}}}
	e := &Engine{}
	for _, want := range []string{"first", "second"} {
		_, cp, done, err := e.enter(r, "same", "agent", "builder", "input")
		if err != nil || !done || cp.Envelope.Summary != want {
			t.Fatalf("ordered replay: %+v %v %v", cp, done, err)
		}
	}
}
