package factory

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/sowerchurch/sower-ai-factory/internal/model"
	"github.com/sowerchurch/sower-ai-factory/internal/store"
)

var ErrBusy = errors.New("factory already has an active run")
var ErrInvalid = errors.New("invalid factory request")
var errPersistence = errors.New("factory persistence failed")
var ErrQuestionStale = errors.New("question is no longer waiting for an answer")

type Engine struct {
	cfg        model.Config
	st         *store.Store
	rt         Runtime
	mu         sync.Mutex
	active     string
	cancel     context.CancelFunc
	done       chan struct{}
	closed     bool
	tree       treeState
	closeErr   error
	questions  map[string]*questionWait
	budget     *executionContext
	position   int
	suspend    bool
	cancelling bool
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }
func id(prefix string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b[:]), nil
}
func (e *Engine) runtimeID() string {
	if e.cfg.OpenCodeURL != "" {
		return e.cfg.OpenCodeURL
	}
	return "local-service"
}
func (e *Engine) save(r *model.Run, phase, typ, name string, payload any) error {
	if r.Checkpoint != nil && e.budget != nil {
		r.Checkpoint.Remaining = int64(e.budget.left())
		r.Checkpoint.Current = e.tree
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	r.UpdatedAt = now()
	if err = e.st.Save(*r, model.Event{RunID: r.ID, PhaseID: phase, Time: r.UpdatedAt, Type: typ, Name: name, Payload: b}); err != nil {
		return fmt.Errorf("%w: %v", errPersistence, err)
	}
	return nil
}

func New(ctx context.Context, cfg model.Config, st *store.Store, rt Runtime) (*Engine, error) {
	if st == nil || rt == nil || cfg.ProjectDir == "" {
		return nil, fmt.Errorf("%w: project, store and runtime required", ErrInvalid)
	}
	root, err := filepath.Abs(cfg.ProjectDir)
	if err != nil {
		return nil, err
	}
	cfg.ProjectDir = root
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 3
	}
	if cfg.TimeoutSeconds <= 0 {
		cfg.TimeoutSeconds = 3600
	}
	e := &Engine{cfg: cfg, st: st, rt: rt}
	runs, err := st.List()
	if err != nil {
		return nil, err
	}
	var recovering *model.Run
	for i := range runs {
		r := &runs[i]
		if r.Status != "running" && r.Status != "waiting_for_connection" {
			continue
		}
		if recovering != nil {
			return nil, errors.New("cannot recover multiple active runs")
		}
		recovering = r
	}
	if recovering != nil {
		r := recovering
		if r.Runtime != e.runtimeID() {
			return nil, fmt.Errorf("cannot recover run %s: runtime identity mismatch", r.ID)
		}
		if r.Checkpoint != nil {
			cp := r.Checkpoint
			key, keyErr := e.configFingerprint()
			actual, treeErr := takeSnapshot(ctx, e.cfg.ProjectDir)
			reason := ""
			if keyErr != nil || treeErr != nil || cp.Version != 2 || key != cp.Fingerprint || r.ProjectDir != e.cfg.ProjectDir {
				reason = "recovery configuration, template or project mismatch"
			}
			active := 0
			for i := range cp.Phases {
				phase := &cp.Phases[i]
				if !phase.Finished {
					active++
					if i != len(cp.Phases)-1 || phase.Kind != "agent" || phase.Message == "" || phase.Session == "" || phase.Attempt < 1 {
						reason = "active phase outcome unknown; side effects will not be rerun"
					}
				}
			}
			if active > 1 {
				reason = "multiple active phase checkpoints"
			}
			if reason == "" && active == 0 && !reflect.DeepEqual(actual, cp.Current) {
				reason = "recovery checkout mismatch"
			}
			if reason == "" && active == 1 && (actual.Head != cp.Current.Head || actual.HeadRef != cp.Current.HeadRef || actual.Index != cp.Current.Index) {
				reason = "recovery HEAD or index mismatch"
			}
			if cp.Remaining <= 0 {
				reason = "recovery active-work budget exhausted"
			}
			if reason == "" {
				budget, cancel := newExecutionContext(time.Duration(cp.Remaining))
				e.budget, e.active, e.cancel, e.done = budget, r.ID, cancel, make(chan struct{})
				go e.run(budget, *r, cp.Initial)
				return e, nil
			}
			if err := errors.Join(e.settleCommands(r), e.settle(r)); err != nil {
				return nil, fmt.Errorf("cannot settle run %s: %w", r.ID, err)
			}
			r.Status, r.Error, r.FinishedAt = "interrupted", reason, now()
			for i := range r.Questions {
				if r.Questions[i].Status == "resolving" || r.Questions[i].Status == "needs_user" {
					r.Questions[i].Status = "expired"
					r.Questions[i].Reason = "Recovery was refused and the native session was stopped."
					r.Questions[i].UpdatedAt = r.FinishedAt
				}
			}
			for i := range r.Phases {
				if r.Phases[i].Status == "running" {
					r.Phases[i].Status, r.Phases[i].Error, r.Phases[i].FinishedAt = "interrupted", reason, r.FinishedAt
				}
			}
			if err := e.save(r, "", "run", "interrupted", map[string]string{"error": reason}); err != nil {
				return nil, err
			}
			return e, nil
		}
		if err := errors.Join(e.settleCommands(r), e.settle(r)); err != nil {
			return nil, fmt.Errorf("cannot recover run %s: %w", r.ID, err)
		}
		r.Status, r.Error, r.FinishedAt = "interrupted", "interrupted by factory restart", now()
		for j := range r.Questions {
			if r.Questions[j].Status == "resolving" || r.Questions[j].Status == "needs_user" {
				r.Questions[j].Status = "expired"
				r.Questions[j].Reason = "Factory restarted; the original run was interrupted. Start a new run to continue."
				r.Questions[j].UpdatedAt = r.FinishedAt
			}
		}
		for j := range r.Phases {
			if r.Phases[j].Status == "running" {
				r.Phases[j].Status = "interrupted"
				r.Phases[j].Error = r.Error
				r.Phases[j].FinishedAt = r.FinishedAt
			}
		}
		if err := e.save(r, "", "run", "interrupted", map[string]string{"error": r.Error}); err != nil {
			return nil, err
		}
	}
	return e, nil
}

func (e *Engine) settle(r *model.Run) error {
	var result error
	for _, session := range r.Sessions {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := e.rt.Interrupt(ctx, session)
		cancel()
		if err != nil {
			result = errors.Join(result, fmt.Errorf("interrupt session %s: %w", session, err))
		}
	}
	return result
}

func (e *Engine) Start(req model.StartRequest) (model.Run, error) {
	var wf *model.Workflow
	for _, w := range Workflows() {
		if w.Name == req.Workflow {
			w := w
			wf = &w
			break
		}
	}
	if wf == nil || len(req.Prompt) > 32000 || (req.Workflow != "quality" && strings.TrimSpace(req.Prompt) == "") {
		return model.Run{}, fmt.Errorf("%w: invalid workflow or prompt", ErrInvalid)
	}
	if req.Workflow == "prompt" {
		found := false
		for _, a := range Agents() {
			if a.Name == req.Agent {
				found = true
			}
		}
		if !found {
			return model.Run{}, fmt.Errorf("%w: prompt needs a valid agent", ErrInvalid)
		}
	}
	if wf.NeedsTests && strings.TrimSpace(e.cfg.TestCommand) == "" {
		return model.Run{}, fmt.Errorf("%w: test command required", ErrInvalid)
	}
	if wf.NeedsQuality && strings.TrimSpace(e.cfg.QualityCommand) == "" {
		return model.Run{}, fmt.Errorf("%w: quality command required", ErrInvalid)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return model.Run{}, errors.New("factory is closed")
	}
	if e.active != "" {
		return model.Run{}, ErrBusy
	}
	ctx, cancel := newExecutionContext(time.Duration(e.cfg.TimeoutSeconds) * time.Second)
	if wf.Commits {
		if err := requireClean(ctx, e.cfg.ProjectDir); err != nil {
			cancel()
			return model.Run{}, fmt.Errorf("%w: clean checkout required: %v", ErrInvalid, err)
		}
	}
	snapshot, err := takeSnapshot(ctx, e.cfg.ProjectDir)
	if err != nil {
		cancel()
		return model.Run{}, fmt.Errorf("%w: repository: %v", ErrInvalid, err)
	}
	runID, err := id("run_")
	if err != nil {
		cancel()
		return model.Run{}, err
	}
	dir := filepath.Join(e.st.Dir(), "runs", runID)
	if err = os.MkdirAll(filepath.Join(dir, "handoff"), 0700); err != nil {
		cancel()
		return model.Run{}, err
	}
	key, err := e.configFingerprint()
	if err != nil {
		cancel()
		return model.Run{}, err
	}
	r := model.Run{ID: runID, Workflow: req.Workflow, Prompt: req.Prompt, Agent: req.Agent, ProjectDir: e.cfg.ProjectDir, ArtifactDir: dir, Status: "running", CreatedAt: now(), Runtime: e.runtimeID(), Baseline: snapshot.Head, Sessions: map[string]string{}, Phases: []model.Phase{}, Checkpoint: &model.Checkpoint{Version: 2, Fingerprint: key, Initial: snapshot, Current: snapshot, Remaining: int64(ctx.left())}}
	e.budget, e.tree, e.position, e.suspend, e.cancelling = ctx, snapshot, 0, false, false
	if err = e.save(&r, "", "run", "started", map[string]string{"workflow": req.Workflow}); err != nil {
		cancel()
		e.active, e.closeErr = r.ID, err
		return model.Run{}, err
	}
	e.active, e.cancel, e.done = r.ID, cancel, make(chan struct{})
	worker := r
	worker.Sessions = make(map[string]string)
	checkpoint := *r.Checkpoint
	worker.Checkpoint = &checkpoint
	go e.run(ctx, worker, snapshot)
	return r, nil
}

func (e *Engine) Cancel(id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.active != id || e.cancel == nil {
		return store.ErrNotFound
	}
	e.suspend = false
	e.cancelling = true
	e.cancel()
	return nil
}
func (e *Engine) Close() error {
	e.mu.Lock()
	e.closed = true
	if e.cancel != nil && !e.cancelling && (e.budget == nil || e.budget.Err() == nil) {
		e.suspend = true
	}
	cancel, done := e.cancel, e.done
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.closeErr
}

func (e *Engine) run(ctx context.Context, r model.Run, baseline treeState) {
	e.tree = baseline
	e.position = 0
	ctx = withBudget(ctx, e.budget)
	err := e.execute(ctx, &r, baseline)
	if e.suspending() && errors.Is(ctx.Err(), context.Canceled) && (err == nil || errors.Is(err, context.Canceled)) && r.Checkpoint != nil {
		phases := r.Checkpoint.Phases
		if len(phases) == 0 || phases[len(phases)-1].Finished || phases[len(phases)-1].Kind == "agent" && phases[len(phases)-1].Message != "" {
			if se := e.save(&r, "", "run", "suspended", nil); se != nil {
				e.mu.Lock()
				e.closeErr = se
				e.mu.Unlock()
			}
			e.mu.Lock()
			e.active, e.cancel = "", nil
			close(e.done)
			e.mu.Unlock()
			return
		}
		err = errors.Join(err, errors.New("active local phase outcome unknown; not rerun"))
	}
	settled := true
	if err != nil || ctx.Err() != nil {
		if se := errors.Join(e.settleCommands(&r), e.settle(&r)); se != nil {
			settled = false
			err = errors.Join(err, se)
		}
	}
	if settled && !errors.Is(err, errPersistence) {
		status := "accepted"
		if err != nil {
			status = "failed"
		}
		if ctx.Err() != nil {
			status = "interrupted"
			if errors.Is(ctx.Err(), context.Canceled) {
				status = "cancelled"
			}
			err = errors.Join(err, ctx.Err())
		}
		r.Status, r.FinishedAt = status, now()
		if err != nil {
			r.Error = err.Error()
		}
		for i := range r.Phases {
			if r.Phases[i].Status == "running" {
				r.Phases[i].Status = status
				r.Phases[i].Error = r.Error
				r.Phases[i].FinishedAt = r.FinishedAt
			}
		}
		if se := e.save(&r, "", "run", status, map[string]string{"error": r.Error}); se != nil {
			settled = false
		}
	} else if errors.Is(err, errPersistence) {
		settled = false
	}
	e.mu.Lock()
	cancel := e.cancel
	if settled {
		e.active = ""
		e.cancel = nil
	} else {
		e.closeErr = err
		if e.closeErr == nil {
			e.closeErr = errors.New("factory state could not be finalized")
		}
	}
	close(e.done)
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}
