package factory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/sowerchurch/sower-ai-factory/internal/model"
)

func (e *Engine) execute(ctx context.Context, r *model.Run, baseline treeState) error {
	var previous model.Envelope
	w := r.Workflow
	if w == "prompt" {
		_, err := e.agent(ctx, r, "prompt", r.Agent, previous)
		return err
	}
	if w == "scout" {
		_, err := e.agent(ctx, r, "scout", "scout", previous)
		return err
	}
	if w == "plan" {
		_, err := e.agent(ctx, r, "plan", "planner", previous)
		return err
	}
	if w == "build" {
		_, err := e.agent(ctx, r, "build", "builder", previous)
		return err
	}
	if w == "document" {
		changes, err := e.captureChanges(ctx, r)
		if err != nil {
			return err
		}
		_, err = e.agent(ctx, r, "document", "documenter", changes)
		return err
	}
	if w == "quality" {
		test, err := e.command(ctx, r, "test", e.cfg.TestCommand)
		if err != nil {
			return err
		}
		if test.Passed == nil || !*test.Passed {
			return errors.New("test command failed")
		}
		quality, err := e.command(ctx, r, "quality", e.cfg.QualityCommand)
		if err != nil {
			return err
		}
		if quality.Passed == nil || !*quality.Passed {
			return errors.New("quality command failed")
		}
		return nil
	}
	planned := strings.HasPrefix(w, "plan_build") || w == "simple_sdlc"
	if planned {
		plan, err := e.agent(ctx, r, "plan", "planner", previous)
		if err != nil {
			return err
		}
		previous = plan
		if w == "simple_sdlc" {
			if baseline, err = e.commit(ctx, r, "commit_plan", baseline, plan); err != nil {
				return err
			}
		}
	}
	build, err := e.agent(ctx, r, "build", "builder", previous)
	if err != nil {
		return err
	}
	tests := w == "build_test" || w == "plan_build_test" || w == "plan_build_test_quality" || w == "simple_sdlc"
	quality := w == "plan_build_test_quality"
	if tests {
		if build, err = e.verify(ctx, r, build, quality); err != nil {
			return err
		}
	}
	if w == "build_review" || w == "simple_sdlc" {
		approved := false
		for i := 1; i <= e.cfg.MaxAttempts; i++ {
			review, err := e.agent(ctx, r, fmt.Sprintf("review_%d", i), "reviewer", build)
			if err != nil {
				return err
			}
			if review.Approved != nil && *review.Approved {
				approved = true
				break
			}
			if i == e.cfg.MaxAttempts {
				break
			}
			build, err = e.agent(ctx, r, fmt.Sprintf("revise_%d", i), "builder", review)
			if err != nil {
				return err
			}
			if tests {
				if build, err = e.verify(ctx, r, build, quality); err != nil {
					return err
				}
			}
		}
		if !approved {
			return errors.New("review was not approved")
		}
	}
	if planned {
		if baseline, err = e.commit(ctx, r, "commit_build", baseline, build); err != nil {
			return err
		}
	}
	if w == "simple_sdlc" {
		changes, err := e.captureChanges(ctx, r)
		if err != nil {
			return err
		}
		doc, err := e.agent(ctx, r, "document", "documenter", changes)
		if err != nil {
			return err
		}
		_, err = e.commit(ctx, r, "commit_docs", baseline, doc)
		if err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) verify(ctx context.Context, r *model.Run, build model.Envelope, quality bool) (model.Envelope, error) {
	for i := 1; i <= e.cfg.MaxAttempts; i++ {
		test, err := e.command(ctx, r, fmt.Sprintf("test_%d", i), e.cfg.TestCommand)
		if err != nil {
			return build, err
		}
		failure := test
		if test.Passed != nil && *test.Passed && quality {
			failure, err = e.command(ctx, r, fmt.Sprintf("quality_%d", i), e.cfg.QualityCommand)
			if err != nil {
				return build, err
			}
		}
		if failure.Passed != nil && *failure.Passed {
			return build, nil
		}
		if i == e.cfg.MaxAttempts {
			break
		}
		build, err = e.agent(ctx, r, fmt.Sprintf("fix_%d", i), "builder", failure)
		if err != nil {
			return build, err
		}
	}
	return build, errors.New("verification attempts exhausted")
}

func (e *Engine) commit(ctx context.Context, r *model.Run, name string, before treeState, env model.Envelope) (out treeState, retErr error) {
	p, cp, done, err := e.enter(r, name, "code", "git", struct {
		Name     string
		Before   treeState
		Envelope model.Envelope
	}{name, before, env})
	if err != nil {
		return out, err
	}
	if done {
		return cp.After, replay(cp)
	}
	defer func() {
		if err := e.complete(r, p, cp, model.Envelope{}, retErr, retErr); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()
	expected, err := e.checkTree(ctx)
	if err != nil {
		return out, err
	}
	message := strings.TrimSpace(env.CommitMessage)
	if message == "" {
		message = strings.TrimSpace(env.Summary)
	}
	if message == "" {
		message = "sower-factory: " + name
	}
	sha, err := commitOwned(ctx, commitRequest{Root: e.cfg.ProjectDir, Message: message, Before: before, Expected: expected})
	if err != nil {
		return out, err
	}
	if err = e.save(r, p.ID, "git", "committed", map[string]string{"sha": sha}); err != nil {
		return out, err
	}
	out, err = takeSnapshot(ctx, e.cfg.ProjectDir)
	if err == nil {
		e.tree = out
	}
	return out, err
}

func (e *Engine) checkTree(ctx context.Context) (treeState, error) {
	current, err := takeSnapshot(ctx, e.cfg.ProjectDir)
	if err != nil {
		return current, err
	}
	if !reflect.DeepEqual(current, e.tree) {
		return current, errors.New("repository changed outside an authorized agent phase")
	}
	return current, nil
}

func (e *Engine) captureChanges(ctx context.Context, r *model.Run) (out model.Envelope, retErr error) {
	p, cp, done, err := e.enter(r, "changes", "code", "git", r.Baseline)
	if err != nil {
		return out, err
	}
	if done {
		return cp.Envelope, replay(cp)
	}
	defer func() {
		if err := e.complete(r, p, cp, out, retErr, retErr); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()
	if _, err = e.checkTree(ctx); err != nil {
		return out, err
	}
	path := filepath.Join(r.ArtifactDir, "handoff", "changes.diff")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return out, err
	}
	baseline := r.Baseline
	if baseline == "" {
		baseline, err = gitOutput(ctx, e.cfg.ProjectDir, "hash-object", "-w", "-t", "tree", "--stdin")
		if err != nil {
			f.Close()
			return out, err
		}
		baseline = strings.TrimSpace(baseline)
	}
	cmd := exec.CommandContext(ctx, "git", "diff", "--binary", baseline, "--")
	cmd.Dir = e.cfg.ProjectDir
	cmd.Stdout = f
	err = cmd.Run()
	if err != nil {
		f.Close()
		return out, fmt.Errorf("capture git diff: %w", err)
	}
	cmd = exec.CommandContext(ctx, "git", "ls-files", "--others", "--exclude-standard", "-z")
	cmd.Dir = e.cfg.ProjectDir
	untracked, err := cmd.Output()
	if err != nil {
		f.Close()
		return out, fmt.Errorf("capture untracked paths: %w", err)
	}
	for _, name := range strings.Split(string(untracked), "\x00") {
		if name != "" {
			if _, err = fmt.Fprintf(f, "\nUntracked: %q\n", name); err != nil {
				f.Close()
				return out, err
			}
		}
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return out, err
	}
	if err = f.Close(); err != nil {
		return out, err
	}
	if info.Size() == 0 {
		return out, errors.New("nothing changed since the pinned baseline")
	}
	out = model.Envelope{Status: "success", Summary: "Changes from pinned baseline", Base: r.Baseline, DiffPath: path, Artifacts: []string{path}, NotesForNextAgent: "Read the diff in full and document only the changes shown."}
	p.Envelope = &out
	return out, nil
}
