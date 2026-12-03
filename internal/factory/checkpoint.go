package factory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sowerchurch/sower-ai-factory/internal/model"
	"github.com/sowerchurch/sower-ai-factory/internal/opencode"
)

func fingerprint(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}

func (e *Engine) configFingerprint() (string, error) {
	templates := map[string]string{}
	for _, agent := range Agents() {
		for _, kind := range []string{"system", "user"} {
			text, err := e.template(agent.Name, kind)
			if err != nil {
				return "", err
			}
			templates[agent.Name+":"+kind] = text
		}
	}
	resolver, err := prompts.ReadFile("prompts/resolver_system.txt")
	if err != nil {
		return "", err
	}
	templates["resolver"] = string(resolver)
	return fingerprint(struct {
		Project, Runtime, Binary, Model, Test, Quality string
		Timeout, Attempts                              int
		Agents                                         map[string]model.AgentConfig
		Templates                                      map[string]string
	}{e.cfg.ProjectDir, e.runtimeID(), e.cfg.OpenCodeBin, e.cfg.Model, e.cfg.TestCommand, e.cfg.QualityCommand, e.cfg.TimeoutSeconds, e.cfg.MaxAttempts, e.cfg.Agents, templates})
}

// Each boundary is keyed by its position and input, not its display name.
func (e *Engine) enter(r *model.Run, name, kind, owner string, input any) (*model.Phase, *model.PhaseCheckpoint, bool, error) {
	if e.budget != nil && e.budget.Err() != nil {
		return nil, nil, false, e.budget.Err()
	}
	key, err := fingerprint(input)
	if err != nil {
		return nil, nil, false, err
	}
	index := e.position
	e.position++
	if index < len(r.Checkpoint.Phases) {
		cp := &r.Checkpoint.Phases[index]
		if cp.Kind != kind || cp.Owner != owner || cp.Input != key {
			return nil, nil, false, errors.New("recovery phase identity mismatch")
		}
		for i := range r.Phases {
			if r.Phases[i].ID == cp.PhaseID {
				if cp.Finished {
					e.tree = cp.After
				}
				return &r.Phases[i], cp, cp.Finished, nil
			}
		}
		return nil, nil, false, errors.New("recovery phase missing")
	}
	if index != len(r.Checkpoint.Phases) {
		return nil, nil, false, errors.New("recovery phase gap")
	}
	phaseID, err := id("phase_")
	if err != nil {
		return nil, nil, false, err
	}
	r.Phases = append(r.Phases, model.Phase{ID: phaseID, Name: name, Kind: kind, Owner: owner, Status: "running", StartedAt: now()})
	r.Checkpoint.Phases = append(r.Checkpoint.Phases, model.PhaseCheckpoint{PhaseID: phaseID, Kind: kind, Owner: owner, Input: key, Before: e.tree})
	p := &r.Phases[len(r.Phases)-1]
	cp := &r.Checkpoint.Phases[len(r.Checkpoint.Phases)-1]
	if err := e.save(r, p.ID, "phase", "started", map[string]string{"name": name}); err != nil {
		return nil, nil, false, err
	}
	return p, cp, false, nil
}

func (e *Engine) complete(r *model.Run, p *model.Phase, cp *model.PhaseCheckpoint, out model.Envelope, cause error, phaseCause error) error {
	if errors.Is(cause, errPersistence) || e.suspending() {
		return cause
	}
	cp.After, cp.Envelope, cp.Finished, cp.Normal = e.tree, out, true, cause == nil
	if cause != nil {
		cp.Error = cause.Error()
	}
	return e.end(r, p, phaseCause)
}

func replay(cp *model.PhaseCheckpoint) error {
	if cp.Normal {
		return nil
	}
	if cp.Error == "" {
		return errors.New("recovered phase did not return normally")
	}
	return errors.New(cp.Error)
}

func (e *Engine) suspending() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.suspend && (e.budget == nil || !errors.Is(e.budget.Err(), context.DeadlineExceeded))
}

func withBudget(ctx context.Context, b *executionContext) context.Context {
	return context.WithValue(ctx, budgetKey{}, b)
}

type observerKey struct{}

func observerContext(ctx context.Context, observe func(opencode.ConnectionEvent) error) context.Context {
	return opencode.WithConnectionObserver(context.WithValue(ctx, observerKey{}, observe), observe)
}

func scopedObserver(parent func(opencode.ConnectionEvent) error, scope string) (func(opencode.ConnectionEvent) error, func() error) {
	waits := map[string]bool{}
	observe := func(ev opencode.ConnectionEvent) error {
		if ev.Source == "" {
			ev.Source = "transport"
		}
		ev.Source = scope + ":" + ev.Source
		if ev.Waiting {
			waits[ev.Source] = true
		} else {
			delete(waits, ev.Source)
		}
		return parent(ev)
	}
	return observe, func() error {
		var result error
		for source := range waits {
			result = errors.Join(result, parent(opencode.ConnectionEvent{Source: source}))
		}
		return result
	}
}
