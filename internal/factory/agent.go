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

	"github.com/sowerchurch/sower-ai-factory/internal/model"
	"github.com/sowerchurch/sower-ai-factory/internal/opencode"
)

//go:embed prompts/*.txt
var prompts embed.FS

func (e *Engine) begin(r *model.Run, name, kind, owner string) (*model.Phase, error) {
	phaseID, err := id("phase_")
	if err != nil {
		return nil, err
	}
	r.Phases = append(r.Phases, model.Phase{ID: phaseID, Name: name, Kind: kind, Owner: owner, Status: "running", StartedAt: now()})
	p := &r.Phases[len(r.Phases)-1]
	if err = e.save(r, p.ID, "phase", "started", map[string]string{"name": name}); err != nil {
		return nil, err
	}
	return p, nil
}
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
	p, err := e.begin(r, name, "agent", role)
	if err != nil {
		return out, err
	}
	defer func() {
		if err := e.end(r, p, retErr); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()
	before, err := e.checkTree(ctx)
	if err != nil {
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
	restrictions := "\nDelegation and subagents are unavailable. Do not modify Git HEAD or index. "
	if role != "builder" {
		restrictions += "Shell access is unavailable; use permitted tools. "
	}
	text := replace.Replace(system) + restrictions + "\n\n" + replace.Replace(user)
	session := r.Sessions[role]
	if session == "" {
		session, err = id("ses_sower_")
		if err != nil {
			return out, err
		}
		r.Sessions[role] = session
		if err = e.save(r, p.ID, "session", "intended", map[string]string{"role": role, "session": session}); err != nil {
			return out, err
		}
		modelName := e.cfg.Model
		if override := e.cfg.Agents[role].Model; override != "" {
			modelName = override
		}
		created, err := e.rt.Create(ctx, opencode.SessionOptions{ID: session, RunID: r.ID, Role: role, Model: modelName, Directory: e.cfg.ProjectDir, HandoffDir: handoff})
		if err != nil {
			return out, err
		}
		if created != session {
			return out, errors.New("runtime changed intended session ID")
		}
	}
	for attempt := 1; attempt <= e.cfg.MaxAttempts; attempt++ {
		if _, err = e.checkTree(ctx); err != nil {
			return out, err
		}
		p.Attempt = attempt
		message, err := id("msg_")
		if err != nil {
			return out, err
		}
		promptFile := filepath.Join(r.ArtifactDir, fmt.Sprintf("%s-%d-prompt.txt", p.ID, attempt))
		if err = os.WriteFile(promptFile, []byte(text), 0600); err != nil {
			return out, err
		}
		if err = e.save(r, p.ID, "message", "sending", map[string]string{"session": session, "message": message, "prompt": promptFile}); err != nil {
			return out, err
		}
		var callbackErr error
		reply, err := e.rt.Send(ctx, opencode.Request{SessionID: session, MessageID: message, Text: text}, func(ev opencode.Event) error {
			if callbackErr == nil {
				callbackErr = e.save(r, p.ID, "runtime", ev.Name, ev.Payload)
			}
			return callbackErr
		})
		if err != nil || callbackErr != nil {
			return out, errors.Join(err, callbackErr)
		}
		r.Tokens += reply.Tokens
		r.Cost += reply.Cost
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
