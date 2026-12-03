package factory

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sowerchurch/sower-ai-factory/internal/model"
	"github.com/sowerchurch/sower-ai-factory/internal/opencode"
)

//go:embed prompts/*.txt
var prompts embed.FS

func (e *Engine) end(r *model.Run, p *model.Phase, cause error) error {
	if errors.Is(cause, errPersistence) {
		return cause
	}
	p.FinishedAt = now()
	p.Status = "succeeded"
	if cause != nil {
		p.Status = "failed"
		p.Error = cause.Error()
		if errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) {
			p.Status = "interrupted"
		}
	}
	return e.save(r, p.ID, "phase", p.Status, map[string]string{"error": p.Error})
}

func (e *Engine) agent(ctx context.Context, r *model.Run, name, role string, previous model.Envelope) (out model.Envelope, retErr error) {
	p, cp, done, err := e.enter(r, name, "agent", role, previous)
	if err != nil {
		return out, err
	}
	if done {
		return cp.Envelope, replay(cp)
	}
	resuming := cp.Message != ""
	defer func() {
		if err := e.complete(r, p, cp, out, retErr, retErr); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()
	before := cp.Before
	if resuming {
		e.tree = r.Checkpoint.Current
	} else if _, err := e.checkTree(ctx); err != nil {
		return out, err
	}
	handoff := filepath.Join(r.ArtifactDir, "handoff")
	system, err := e.template(role, "system")
	if err != nil {
		return out, err
	}
	user, err := e.template(role, "user")
	if err != nil {
		return out, err
	}
	prev, err := json.Marshal(previous)
	if err != nil {
		return out, err
	}
	replace := strings.NewReplacer("{{prompt}}", r.Prompt, "{{previous_envelope}}", string(prev), "{{context_handoff_dir}}", handoff)
	restrictions := "\nThis is a factory stage contract for the installed OMO Slim Orchestrator, not a replacement agent identity. Do not modify Git HEAD or index. "
	restrictions += "If you need clarification, use the native question tool and wait for its answer; do not ask in prose or invent product requirements. Specialists must report unresolved questions to you rather than ask the user themselves. The factory routes native questions through a separate read-only Ponytail resolver, then the operator if needed. "
	if role == "builder" {
		restrictions += "Use native specialists for non-trivial work: explorer for discovery, designer for UI, fixer for bounded implementation, and oracle or observer when needed. Relay the stage's scope and Git restrictions to every specialist. Reconcile all specialists and verify the combined changes before returning the final JSON report. "
		if e.cfg.TestCommand != "" {
			restrictions += fmt.Sprintf("Configured test command: %q. ", e.cfg.TestCommand)
		}
	} else {
		restrictions += "This constrained stage forbids shell access and delegation; use permitted tools. "
	}
	text := restrictions + "\n\n" + replace.Replace(system) + "\n\n" + replace.Replace(user)
	var resumeBudget func()
	waits := map[string]opencode.ConnectionEvent{}
	defer func() {
		if resumeBudget != nil {
			resumeBudget()
		}
	}()
	sendCtx := opencode.WithSuspend(ctx, e.suspending)
	observe := func(ev opencode.ConnectionEvent) error {
		source := ev.Source
		if source == "" {
			source = "transport"
		}
		if ev.Waiting {
			waits[source] = ev
			if resumeBudget == nil {
				if budget := budgetFrom(ctx); budget != nil {
					resumeBudget = budget.pause()
				}
			}
		} else {
			delete(waits, source)
		}
		if len(waits) == 0 {
			if resumeBudget != nil {
				resumeBudget()
				resumeBudget = nil
			}
			r.Status, r.Connection = "running", nil
		} else {
			for _, wait := range waits {
				r.Connection = &model.ConnectionState{Attempt: wait.Attempt, NextRetryAt: wait.RetryAt.UTC().Format(time.RFC3339Nano), Error: wait.Error}
				break
			}
			r.Status = "waiting_for_connection"
		}
		return e.save(r, p.ID, "connection", r.Status, r.Connection)
	}
	sendCtx = observerContext(sendCtx, observe)
	session := r.Sessions[role]
	modelName := e.cfg.Model
	if override := e.cfg.Agents[role].Model; override != "" {
		modelName = override
	}
	existingSession := session != ""
	if session == "" {
		session, err = id("ses_sower_")
		if err != nil {
			return out, err
		}
		r.Sessions[role] = session
	}
	r.RuntimeAgent = "orchestrator"
	startAttempt := 1
	if resuming {
		if session != cp.Session {
			return out, errors.New("recovery session identity mismatch")
		}
		startAttempt, text = cp.Attempt, cp.Prompt
	} else {
		message, err := id("msg_")
		if err != nil {
			return out, err
		}
		promptFile := filepath.Join(r.ArtifactDir, fmt.Sprintf("%s-1-prompt.txt", p.ID))
		if err := os.WriteFile(promptFile, []byte(text), 0600); err != nil {
			return out, err
		}
		p.Attempt = 1
		cp.Session, cp.Message, cp.Prompt, cp.Attempt, cp.SessionCreated = session, message, text, 1, existingSession
		if err := e.save(r, p.ID, "message", "prepared", map[string]string{"session": session, "message": message, "prompt": promptFile}); err != nil {
			return out, err
		}
	}
	created, err := e.rt.Create(sendCtx, opencode.SessionOptions{ID: session, RunID: r.ID, Role: role, Model: modelName, Directory: e.cfg.ProjectDir, HandoffDir: handoff, Resume: cp.SessionCreated})
	if err != nil {
		return out, err
	}
	if created != session {
		return out, errors.New("runtime changed intended session ID")
	}
	cp.SessionCreated = true
	if err := e.save(r, p.ID, "session", "verified", map[string]string{"role": role, "session": session}); err != nil {
		return out, err
	}
	if r.Status == "waiting_for_connection" {
		if err := observe(opencode.ConnectionEvent{}); err != nil {
			return out, err
		}
	}
	for attempt := startAttempt; attempt <= e.cfg.MaxAttempts; attempt++ {
		if !resuming && attempt > startAttempt {
			if _, err = e.checkTree(ctx); err != nil {
				return out, err
			}
		}
		p.Attempt = attempt
		message := cp.Message
		if attempt > startAttempt {
			message, err = id("msg_")
			if err != nil {
				return out, err
			}
		}
		promptFile := filepath.Join(r.ArtifactDir, fmt.Sprintf("%s-%d-prompt.txt", p.ID, attempt))
		if attempt > startAttempt {
			if err = os.WriteFile(promptFile, []byte(text), 0600); err != nil {
				return out, err
			}
		}
		if attempt > startAttempt {
			cp.FamilyBaseline = nil
		}
		cp.Session, cp.Message, cp.Prompt, cp.Attempt = session, message, text, attempt
		if err = e.save(r, p.ID, "message", "sending", map[string]string{"session": session, "message": message, "prompt": promptFile}); err != nil {
			return out, err
		}
		var callbackErr error
		reply, err := e.rt.Send(sendCtx, opencode.Request{SessionID: session, MessageID: message, Text: text, Resume: resuming, FamilyBaseline: cp.FamilyBaseline}, func(ev opencode.Event) error {
			if callbackErr == nil {
				if ev.Type == "question" {
					callbackErr = e.handleQuestion(sendCtx, r, p.ID, ev.Payload)
				} else if ev.Type == "checkpoint" && ev.Name == "family_baseline" {
					cp.FamilyBaseline = append(json.RawMessage(nil), ev.Payload...)
					callbackErr = e.save(r, p.ID, "checkpoint", ev.Name, ev.Payload)
				} else {
					callbackErr = e.save(r, p.ID, "runtime", ev.Name, ev.Payload)
				}
			}
			return callbackErr
		})
		resuming = false
		if err != nil || callbackErr != nil {
			return out, errors.Join(err, callbackErr)
		}
		if cp.AccountedMessage != message {
			r.Tokens += reply.Tokens
			r.Cost += reply.Cost
			cp.AccountedMessage = message
			if err := e.save(r, p.ID, "message", "accounted", map[string]string{"message": message}); err != nil {
				return out, err
			}
		}
		if err = os.WriteFile(filepath.Join(r.ArtifactDir, fmt.Sprintf("%s-%d-reply.txt", p.ID, attempt)), []byte(reply.Text), 0600); err != nil {
			return out, err
		}
		if len(reply.Raw) > 0 {
			if err = os.WriteFile(filepath.Join(r.ArtifactDir, fmt.Sprintf("%s-%d-raw.json", p.ID, attempt)), reply.Raw, 0600); err != nil {
				return out, err
			}
		}
		after, err := takeSnapshot(ctx, e.cfg.ProjectDir)
		if err != nil {
			return out, err
		}
		if violations := validateWrites(e.cfg.ProjectDir, role, before, after); len(violations) > 0 {
			return out, fmt.Errorf("%s write policy violated: %s", role, strings.Join(violations, ", "))
		}
		e.tree = after
		out, err = parseEnvelope(reply.Text)
		if err == nil {
			err = e.validateEnvelope(role, r, before, after, out)
		}
		if err == nil {
			data, marshalErr := json.MarshalIndent(out, "", "  ")
			if marshalErr != nil {
				return out, marshalErr
			}
			path := filepath.Join(r.ArtifactDir, p.ID+"-envelope.json")
			if err = os.WriteFile(path, data, 0600); err != nil {
				return out, err
			}
			p.Envelope = &out
			if out.Status == "fail" {
				return out, fmt.Errorf("%s reported failure: %s", role, out.Summary)
			}
			return out, nil
		}
		validationError := err.Error()
		if err = e.save(r, p.ID, "attempt", "invalid", map[string]any{"attempt": attempt, "error": validationError}); err != nil {
			return out, err
		}
		text = "Correct your previous response and any missing permitted artifacts. Return the complete JSON envelope only. Validation error: " + validationError
	}
	return out, fmt.Errorf("%s exhausted correction attempts", role)
}

func (e *Engine) template(role, kind string) (string, error) {
	path := e.cfg.Agents[role].System
	if kind == "user" {
		path = e.cfg.Agents[role].User
	}
	var b []byte
	var err error
	if path != "" {
		b, err = os.ReadFile(path)
	} else {
		b, err = prompts.ReadFile("prompts/" + role + "_" + kind + ".txt")
	}
	return string(b), err
}

func parseEnvelope(text string) (model.Envelope, error) {
	var env model.Envelope
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "```") {
		_, rest, ok := strings.Cut(text, "\n")
		if !ok || !strings.HasSuffix(rest, "```") {
			return env, errors.New("invalid fenced JSON")
		}
		text = strings.TrimSpace(strings.TrimSuffix(rest, "```"))
	}
	if len(text) > 8<<20 {
		return env, errors.New("reply too large")
	}
	if err := json.Unmarshal([]byte(text), &env); err != nil {
		return env, err
	}
	if env.Status != "success" && env.Status != "fail" {
		return env, errors.New("status must be success or fail")
	}
	return env, nil
}

func containsPath(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
func artifact(root, handoff, name string) (string, error) {
	if name == "" {
		return "", errors.New("empty artifact path")
	}
	path := name
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if !containsPath(root, path) && !containsPath(handoff, path) {
		return "", fmt.Errorf("artifact escapes permitted directories: %s", name)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return "", fmt.Errorf("artifact is not a nonempty regular file: %s", name)
	}
	return path, nil
}

func (e *Engine) validateEnvelope(role string, r *model.Run, before, after treeState, env model.Envelope) error {
	if env.Status == "fail" {
		return nil
	}
	root, err := filepath.EvalSymlinks(e.cfg.ProjectDir)
	if err != nil {
		return err
	}
	handoff, err := filepath.EvalSymlinks(filepath.Join(r.ArtifactDir, "handoff"))
	if err != nil {
		return err
	}
	paths := map[string]bool{}
	for _, a := range env.Artifacts {
		p, err := artifact(root, handoff, a)
		if err != nil {
			return err
		}
		paths[p] = true
	}
	require := func(name string) error {
		if !paths[filepath.Join(handoff, name)] {
			return fmt.Errorf("missing required artifact %s", name)
		}
		return nil
	}
	changed := changedPaths(before, after)
	switch role {
	case "scout":
		return require("scout_findings.md")
	case "planner":
		if err = require("plan.md"); err != nil {
			return err
		}
		for _, p := range changed {
			if strings.HasPrefix(p, "specs/") && before.Files[p] == "" && paths[filepath.Join(root, filepath.FromSlash(p))] {
				return nil
			}
		}
		return errors.New("missing newly created specs artifact")
	case "builder":
		claims := append([]string(nil), env.ChangedFiles...)
		for i, p := range claims {
			claims[i] = filepath.ToSlash(filepath.Clean(p))
			if filepath.IsAbs(p) || claims[i] == ".." || strings.HasPrefix(claims[i], "../") {
				return fmt.Errorf("invalid changed file %s", p)
			}
		}
		sort.Strings(claims)
		sort.Strings(changed)
		if strings.Join(claims, "\x00") != strings.Join(changed, "\x00") {
			return fmt.Errorf("changed_files must match actual changes: %v", changed)
		}
	case "reviewer":
		if err = require("review.md"); err != nil {
			return err
		}
		if env.Approved == nil {
			return errors.New("review approved is required")
		}
		if *env.Approved {
			if len(env.Blocking) > 0 {
				return errors.New("approved review has blockers")
			}
			for _, finding := range env.Findings {
				if finding.Met == nil || !*finding.Met {
					return errors.New("approved review has unmet findings")
				}
			}
		}
	case "documenter":
		if err = require("document.md"); err != nil {
			return err
		}
		doc, err := artifact(root, handoff, env.DocumentPath)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, doc)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !strings.HasPrefix(rel, "app_docs/") || !paths[doc] {
			return errors.New("document_path must be an app_docs artifact")
		}
		found := false
		for _, p := range changed {
			if p == rel {
				found = true
			}
		}
		if !found {
			return errors.New("document_path was not changed")
		}
	}
	return nil
}
