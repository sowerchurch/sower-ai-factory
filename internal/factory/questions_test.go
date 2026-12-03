package factory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sowerchurch/sower-ai-factory/internal/model"
	"github.com/sowerchurch/sower-ai-factory/internal/opencode"
	"github.com/sowerchurch/sower-ai-factory/internal/store"
)

type questionTestRuntime struct {
	*fakeRuntime
	resolution questionResolution
	skipSkill  bool
	pending    map[string]opencode.Form
	answers    int
	prompt     string
	review     *questionResolution
}

func nativeQuestion(session string) opencode.Form {
	return opencode.Form{ID: "frm_test", SessionID: session, Title: "Implementation choice", Metadata: map[string]any{"kind": "question"}, Fields: []opencode.FormField{{Key: "q0", Type: "string", Title: "Which approach?", Required: true, Options: []opencode.FormOption{{Value: "vanilla", Label: "Vanilla JavaScript"}, {Value: "framework", Label: "Framework"}}}}}
}

func (rt *questionTestRuntime) Send(ctx context.Context, req opencode.Request, cb func(opencode.Event) error) (opencode.Reply, error) {
	rt.mu.Lock()
	o := rt.options[req.SessionID]
	rt.requests = append(rt.requests, req)
	rt.mu.Unlock()
	if o.Role == "resolver" {
		rt.mu.Lock()
		rt.prompt = req.Text
		rt.mu.Unlock()
		if !rt.skipSkill {
			if err := cb(opencode.Event{Type: "tool_call", Name: "skill", Payload: json.RawMessage(`{"tool":"skill","ok":true,"args":{"id":"ponytail"}}`)}); err != nil {
				return opencode.Reply{}, err
			}
		}
		if strings.Contains(req.Text, "SAFETY REVIEW MODE") && rt.review != nil {
			return reply(*rt.review), nil
		}
		return reply(rt.resolution), nil
	}
	form := nativeQuestion(req.SessionID)
	rt.mu.Lock()
	if rt.pending == nil {
		rt.pending = map[string]opencode.Form{}
	}
	rt.pending[form.ID] = form
	rt.mu.Unlock()
	raw, _ := json.Marshal(form)
	if err := cb(opencode.Event{Type: "question", Name: "question", Payload: raw}); err != nil {
		return opencode.Reply{}, err
	}
	return reply(model.Envelope{Status: "success", Summary: "continued original session"}), nil
}

func (rt *questionTestRuntime) Forms(_ context.Context, session string) ([]opencode.Form, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	forms := []opencode.Form{}
	for _, form := range rt.pending {
		if form.SessionID == session {
			forms = append(forms, form)
		}
	}
	return forms, nil
}

func (rt *questionTestRuntime) AnswerForm(_ context.Context, session, id string, answer map[string]any) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	form, ok := rt.pending[id]
	if !ok || form.SessionID != session {
		return opencode.ErrFormStale
	}
	if err := opencode.ValidateFormAnswer(form, answer); err != nil {
		return err
	}
	delete(rt.pending, id)
	rt.answers++
	return nil
}

func questionFixture(t *testing.T, resolution questionResolution) (*Engine, *store.Store, *questionTestRuntime) {
	t.Helper()
	base := &fakeRuntime{}
	e, st, _ := fixture(t, base, model.Config{})
	rt := &questionTestRuntime{fakeRuntime: base, resolution: resolution}
	e.rt = rt
	return e, st, rt
}

func technicalResolution() questionResolution {
	return questionResolution{Status: "resolved", Category: "implementation", Plan: []string{"Check the explicit request before adding a framework"}, Evidence: []model.QuestionEvidence{{Source: "request", Quote: "Use existing vanilla JavaScript"}}, Answer: map[string]any{"q0": "vanilla"}, Reason: "The request explicitly rules out adding a framework; tests were not run."}
}

func waitForInput(t *testing.T, st *store.Store, id string) model.Run {
	t.Helper()
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		r, err := st.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Questions) > 0 && r.Questions[0].Status == "needs_user" {
			return r
		}
		if r.Status != "running" {
			t.Fatalf("run stopped before asking user: %+v", r)
		}
		select {
		case <-deadline:
			t.Fatal("question never reached the UI state")
		case <-tick.C:
		}
	}
}

func TestQuestionTechnicalResolutionUsesSeparatePonytailSession(t *testing.T) {
	e, st, rt := questionFixture(t, technicalResolution())
	r, err := e.Start(model.StartRequest{Workflow: "prompt", Agent: "builder", Prompt: "Use existing vanilla JavaScript; change nothing."})
	if err != nil {
		t.Fatal(err)
	}
	got := finish(t, e, st, r)
	if got.Status != "accepted" || len(got.Questions) != 1 {
		t.Fatalf("run: %+v", got)
	}
	q := got.Questions[0]
	if q.Status != "answered" || q.AnsweredBy != "resolver" || q.SessionID == q.ResolverSession || rt.answers != 1 {
		t.Fatalf("question: %+v, native answers=%d", q, rt.answers)
	}
	if rt.options[q.ResolverSession].Role != "resolver" || rt.options[q.ResolverSession].HandoffDir != "" || !strings.Contains(rt.prompt, "First call the native skill tool") || !strings.Contains(rt.prompt, "Never create features") {
		t.Fatalf("missing resolver guardrails: %s", rt.prompt)
	}
	if len(rt.requests) != 3 || rt.requests[0].SessionID != q.SessionID || rt.requests[1].SessionID != q.ResolverSession || rt.requests[2].SessionID != q.ReviewSession {
		t.Fatalf("answer must not create another original-session prompt: %+v", rt.requests)
	}
	page, err := st.Events(r.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, event := range page.Events {
		if event.Type == "question" {
			names = append(names, event.Name)
		}
	}
	if strings.Join(names, ",") != "detected,resolver_started,checked,review_started,reviewed,answered" {
		t.Fatalf("missing visible routing history: %v", names)
	}
}

func TestQuestionGuardrailsEscalateToUserAndResume(t *testing.T) {
	for _, mode := range []string{"product", "unverified", "no_ponytail", "unknown", "review_rejects", "review_changes_answer"} {
		t.Run(mode, func(t *testing.T) {
			decision := technicalResolution()
			switch mode {
			case "product":
				decision.Category = "product"
			case "unverified":
				decision.Evidence[0].Quote = "invented requirements"
			case "unknown":
				decision.Unknowns = []string{"user preference is not specified"}
			}
			e, st, rt := questionFixture(t, decision)
			if mode == "review_rejects" {
				rt.review = &questionResolution{Status: "needs_user", Category: "product", Reason: "This is a product choice despite the proposal's category.", Unknowns: []string{"user preference"}}
			}
			if mode == "review_changes_answer" {
				review := technicalResolution()
				review.Answer = map[string]any{"q0": "framework"}
				rt.review = &review
			}
			rt.skipSkill = mode == "no_ponytail"
			r, err := e.Start(model.StartRequest{Workflow: "prompt", Agent: "builder", Prompt: "Use existing vanilla JavaScript; change nothing."})
			if err != nil {
				t.Fatal(err)
			}
			waiting := waitForInput(t, st, r.ID)
			if waiting.Status != "running" || waiting.Questions[0].Reason == "" {
				t.Fatalf("missing honest waiting state: %+v", waiting)
			}
			if _, err := e.Start(model.StartRequest{Workflow: "build", Prompt: "conflicting work"}); !errors.Is(err, ErrBusy) {
				t.Fatalf("waiting run released project lock: %v", err)
			}
			if err := e.AnswerQuestion(context.Background(), "other_run", "frm_test", map[string]any{"q0": "vanilla"}); !errors.Is(err, ErrQuestionStale) {
				t.Fatal(err)
			}
			if err := e.AnswerQuestion(context.Background(), r.ID, "frm_test", map[string]any{"q0": "invented_option"}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("accepted invalid option: %v", err)
			}
			if err := e.AnswerQuestion(context.Background(), r.ID, "frm_test", map[string]any{"q0": "vanilla"}); err != nil {
				t.Fatal(err)
			}
			got := finish(t, e, st, r)
			if got.Status != "accepted" || got.Questions[0].AnsweredBy != "user" || rt.answers != 1 {
				t.Fatalf("run did not resume: %+v", got)
			}
			if err := e.AnswerQuestion(context.Background(), r.ID, "frm_test", map[string]any{"q0": "vanilla"}); !errors.Is(err, ErrQuestionStale) {
				t.Fatalf("stale submission accepted: %v", err)
			}
		})
	}
}

func TestQuestionConcurrentAnswerAndCancellation(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		t.Run(map[bool]string{false: "duplicate", true: "cancel"}[cancel], func(t *testing.T) {
			decision := questionResolution{Status: "needs_user", Category: "product", Reason: "This is the user's requirement, not a technical decision."}
			e, st, rt := questionFixture(t, decision)
			r, err := e.Start(model.StartRequest{Workflow: "prompt", Agent: "builder", Prompt: "Ask before choosing a product requirement."})
			if err != nil {
				t.Fatal(err)
			}
			waitForInput(t, st, r.ID)
			if cancel {
				if err := e.Cancel(r.ID); err != nil {
					t.Fatal(err)
				}
				got := finish(t, e, st, r)
				if got.Status != "cancelled" || got.Questions[0].Status != "cancelled" || len(rt.interrupts) != 2 {
					t.Fatalf("cancellation did not settle both sessions: %+v interrupts=%v", got, rt.interrupts)
				}
				return
			}
			var wg sync.WaitGroup
			results := make(chan error, 2)
			for range 2 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					results <- e.AnswerQuestion(context.Background(), r.ID, "frm_test", map[string]any{"q0": "vanilla"})
				}()
			}
			wg.Wait()
			close(results)
			accepted := 0
			for err := range results {
				if err == nil {
					accepted++
				} else if !errors.Is(err, ErrQuestionStale) {
					t.Fatal(err)
				}
			}
			got := finish(t, e, st, r)
			if accepted != 1 || rt.answers != 1 || got.Status != "accepted" {
				t.Fatalf("duplicate answer: accepted=%d native=%d run=%+v", accepted, rt.answers, got)
			}
		})
	}
}

func TestQuestionEvidenceStaysInsideProject(t *testing.T) {
	e, _, repo := fixture(t, &fakeRuntime{}, model.Config{})
	if err := os.WriteFile(filepath.Join(repo, ".env"), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".env", filepath.Join(repo, "visible.txt")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		source, quote string
		valid         bool
	}{{"README", "initial", true}, {"../outside", "secret", false}, {".env", "secret", false}, {"visible.txt", "secret", false}, {"README", "invented", false}} {
		resolution := technicalResolution()
		resolution.Evidence = []model.QuestionEvidence{{Source: tc.source, Quote: tc.quote}}
		err := e.validateResolution(&model.Run{}, nativeQuestion("ses_test"), resolution)
		if (err == nil) != tc.valid {
			t.Fatalf("evidence %s %q: %v", tc.source, tc.quote, err)
		}
	}
}

func TestQuestionRestartExpiresInputAndSettlesBothSessions(t *testing.T) {
	e, st, rt := questionFixture(t, questionResolution{})
	r := model.Run{ID: "run_restart_question", Status: "running", Runtime: e.runtimeID(), Sessions: map[string]string{"scout": "ses_origin", "resolver:frm_test": "ses_resolver"}, Questions: []model.Question{{ID: "frm_test", SessionID: "ses_origin", ResolverSession: "ses_resolver", Status: "needs_user"}}}
	if err := st.Save(r, model.Event{Type: "question", Name: "needs_user"}); err != nil {
		t.Fatal(err)
	}
	recovered, err := New(context.Background(), e.cfg, st, rt)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	got, err := st.Get(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "interrupted" || got.Questions[0].Status != "expired" || len(rt.interrupts) != 2 || !strings.Contains(got.Questions[0].Reason, "restarted") {
		t.Fatalf("unsafe restart state: %+v interrupts=%v", got, rt.interrupts)
	}
	if err := recovered.AnswerQuestion(context.Background(), r.ID, "frm_test", map[string]any{"q0": "vanilla"}); !errors.Is(err, ErrQuestionStale) {
		t.Fatalf("accepted expired native question: %v", err)
	}
}

func TestExecutionBudgetExcludesHumanWaitAndRemainsCancellable(t *testing.T) {
	ctx, cancel := newExecutionContext(80 * time.Millisecond)
	defer cancel()
	resume := ctx.pause()
	select {
	case <-ctx.Done():
		t.Fatal("budget expired during human wait")
	case <-time.After(120 * time.Millisecond):
	}
	resume()
	select {
	case <-ctx.Done():
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatal(ctx.Err())
		}
	case <-time.After(time.Second):
		t.Fatal("active-work budget did not resume")
	}
	ctx, cancel = newExecutionContext(time.Hour)
	resume = ctx.pause()
	cancel()
	resume()
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal(ctx.Err())
	}
}
