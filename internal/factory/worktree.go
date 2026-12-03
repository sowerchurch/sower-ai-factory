package factory

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/sowerchurch/sower-ai-factory/internal/model"
)

type treeState = model.TreeState

type commitRequest struct {
	Root, Message    string
	Before, Expected treeState
}

func gitOutput(ctx context.Context, root string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GIT_LITERAL_PATHSPECS=1")
	out, err := cmd.Output()
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(e.Stderr)))
		}
		return "", fmt.Errorf("git: %w", err)
	}
	return string(out), nil
}

func nulPaths(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\x00"), "\x00")
}

// fileEvidence never follows a symlink in a parent component of a Git path.
func fileEvidence(root, name string) (string, error) {
	if name == "" || path.IsAbs(name) || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
		return "", fmt.Errorf("unsafe repository path %q", name)
	}
	parts := strings.Split(name, "/")
	current := root
	for i, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if i < len(parts)-1 {
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("unsafe ancestor of %q", name)
			}
			continue
		}
		var data []byte
		kind := "f"
		switch {
		case info.Mode().IsRegular():
			data, err = os.ReadFile(current)
		case info.Mode()&os.ModeSymlink != 0:
			kind = "l"
			var target string
			target, err = os.Readlink(current)
			data = []byte(target)
		default:
			return "", fmt.Errorf("unsupported file type at %q", name)
		}
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s:%o:%x", kind, info.Mode().Perm(), sha256.Sum256(data)), nil
	}
	return "", nil
}

func takeSnapshot(ctx context.Context, root string) (treeState, error) {
	var state treeState
	head, headErr := gitOutput(ctx, root, "rev-parse", "--verify", "HEAD^{commit}")
	ref, refErr := gitOutput(ctx, root, "symbolic-ref", "-q", "HEAD")
	if refErr == nil {
		state.HeadRef = strings.TrimSpace(ref)
		if !strings.HasPrefix(state.HeadRef, "refs/heads/") {
			return state, fmt.Errorf("HEAD does not reference a branch")
		}
		if _, err := gitOutput(ctx, root, "check-ref-format", state.HeadRef); err != nil {
			return state, err
		}
	} else {
		var exit *exec.ExitError
		if !errors.As(refErr, &exit) || exit.ExitCode() != 1 || headErr != nil || ctx.Err() != nil {
			return state, refErr
		}
	}
	if headErr != nil {
		_, err := gitOutput(ctx, root, "show-ref", "--verify", "--quiet", state.HeadRef)
		var exit *exec.ExitError
		if state.HeadRef == "" || !errors.As(err, &exit) || exit.ExitCode() != 1 || ctx.Err() != nil {
			return state, headErr
		}
	}
	index, err := gitOutput(ctx, root, "ls-files", "--stage", "-z")
	if err != nil {
		return state, err
	}
	files, err := gitOutput(ctx, root, "ls-files", "-co", "--exclude-standard", "-z")
	if err != nil {
		return state, err
	}
	state.Head = strings.TrimSpace(head)
	state.Index = fmt.Sprintf("%x", sha256.Sum256([]byte(index)))
	state.Files = make(map[string]string)
	for _, name := range nulPaths(files) {
		evidence, err := fileEvidence(root, name)
		if err != nil {
			return treeState{}, fmt.Errorf("snapshot %q: %w", name, err)
		}
		if evidence != "" {
			state.Files[name] = evidence
		}
	}
	return state, nil
}

func changedPaths(before, after treeState) []string {
	changed := make(map[string]bool)
	for name, value := range before.Files {
		if after.Files[name] != value {
			changed[name] = true
		}
	}
	for name, value := range after.Files {
		if before.Files[name] != value {
			changed[name] = true
		}
	}
	paths := make([]string, 0, len(changed))
	for name := range changed {
		paths = append(paths, name)
	}
	sort.Strings(paths)
	return paths
}

func protectedPath(name string) bool {
	for _, prefix := range []string{".git", ".opencode", ".sower-factory", ".grader", "grader", "adws/adw_modules", "adws/adw_sssf_config", "internal/factory", "internal/opencode", "internal/store", "internal/config", "cmd/sower-factory", "guardrails"} {
		if name == prefix || strings.HasPrefix(name, prefix+"/") {
			return true
		}
	}
	if name == "sower-factory.json" || name == ".sower-factory.json" || name == "adws/go.mod" || name == "adws/go.sum" {
		return true
	}
	return path.Dir(name) == "adws" && strings.HasPrefix(path.Base(name), "adw_") && (strings.HasSuffix(name, ".py") || strings.HasSuffix(name, ".go"))
}

func validateWrites(root, role string, before, after treeState) []string {
	var violations []string
	if before.Head != after.Head || before.HeadRef != after.HeadRef {
		violations = append(violations, "HEAD changed")
	}
	if before.Index != after.Index {
		violations = append(violations, "Git index changed")
	}
	for _, name := range changedPaths(before, after) {
		allowed := false
		if !protectedPath(name) {
			switch role {
			case "builder":
				allowed = true
			case "planner":
				allowed = strings.HasPrefix(name, "specs/")
			case "documenter":
				allowed = strings.HasPrefix(name, "docs/") || strings.HasPrefix(name, "app_docs/") || strings.HasSuffix(name, ".md")
			}
		}
		if !allowed {
			violations = append(violations, fmt.Sprintf("%s cannot write %q", role, name))
		}
	}
	return violations
}

func requireClean(ctx context.Context, root string) error {
	status, err := gitOutput(ctx, root, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return err
	}
	if status != "" {
		return fmt.Errorf("repository has uncommitted changes")
	}
	return nil
}

// Verify the staged blob and Git mode for each owned path, not just its name.
func verifyStaged(ctx context.Context, root string, expected treeState, paths []string) error {
	raw, err := gitOutput(ctx, root, "ls-files", "--stage", "-z")
	if err != nil {
		return err
	}
	entries := make(map[string][]string)
	for _, record := range nulPaths(raw) {
		parts := strings.SplitN(record, "\t", 2)
		if len(parts) != 2 {
			return fmt.Errorf("invalid Git index entry")
		}
		fields := strings.Fields(parts[0])
		if len(fields) != 3 || fields[2] != "0" {
			return fmt.Errorf("unmerged Git index entry %q", parts[1])
		}
		entries[parts[1]] = fields
	}
	for _, name := range paths {
		evidence, exists := expected.Files[name]
		entry, staged := entries[name]
		if !exists && !staged {
			continue
		}
		if !exists || !staged {
			return fmt.Errorf("staged state differs for %q", name)
		}
		parts := strings.Split(evidence, ":")
		if len(parts) != 3 {
			return fmt.Errorf("invalid evidence for %q", name)
		}
		mode, err := strconv.ParseUint(parts[1], 8, 32)
		if err != nil {
			return err
		}
		gitMode := "100644"
		if parts[0] == "l" {
			gitMode = "120000"
		} else if mode&0111 != 0 {
			gitMode = "100755"
		}
		blob, err := gitOutput(ctx, root, "cat-file", "blob", entry[1])
		if err != nil {
			return err
		}
		if entry[0] != gitMode || fmt.Sprintf("%x", sha256.Sum256([]byte(blob))) != parts[2] {
			return fmt.Errorf("staged content differs for %q", name)
		}
	}
	return nil
}

func commitOwned(ctx context.Context, req commitRequest) (string, error) {
	current, err := takeSnapshot(ctx, req.Root)
	if err != nil {
		return "", err
	}
	if !reflect.DeepEqual(current, req.Expected) {
		return "", fmt.Errorf("worktree changed after verification")
	}
	if req.Before.Head != req.Expected.Head || req.Before.HeadRef != req.Expected.HeadRef || req.Before.Index != req.Expected.Index {
		return "", fmt.Errorf("HEAD or index changed since baseline")
	}
	paths := changedPaths(req.Before, req.Expected)
	if len(paths) == 0 {
		return "", fmt.Errorf("no owned changes to commit")
	}
	args := append([]string{"add", "--all", "--"}, paths...)
	if _, err := gitOutput(ctx, req.Root, args...); err != nil {
		return "", err
	}
	staged, err := takeSnapshot(ctx, req.Root)
	if err != nil {
		return "", err
	}
	if staged.Head != req.Expected.Head || staged.HeadRef != req.Expected.HeadRef || !reflect.DeepEqual(staged.Files, req.Expected.Files) {
		return "", fmt.Errorf("worktree or HEAD changed while staging")
	}
	names, err := gitOutput(ctx, req.Root, "diff", "--cached", "--name-only", "--no-renames", "-z")
	if err != nil {
		return "", err
	}
	stagedNames := nulPaths(names)
	sort.Strings(stagedNames)
	if !reflect.DeepEqual(paths, stagedNames) {
		return "", fmt.Errorf("staged paths differ from verified changes")
	}
	if err := verifyStaged(ctx, req.Root, req.Expected, paths); err != nil {
		return "", err
	}
	if _, err := gitOutput(ctx, req.Root, "commit", "-m", req.Message); err != nil {
		return "", err
	}
	committed, err := takeSnapshot(ctx, req.Root)
	if err != nil {
		return "", err
	}
	parents, err := gitOutput(ctx, req.Root, "rev-list", "--parents", "-n", "1", committed.Head)
	if err != nil {
		return "", err
	}
	wantParents := []string{committed.Head}
	if req.Expected.Head != "" {
		wantParents = append(wantParents, req.Expected.Head)
	}
	if !reflect.DeepEqual(strings.Fields(parents), wantParents) || committed.HeadRef != req.Expected.HeadRef || committed.Index != staged.Index || !reflect.DeepEqual(committed.Files, req.Expected.Files) {
		return "", fmt.Errorf("commit or worktree changed during commit")
	}
	if _, err := gitOutput(ctx, req.Root, "diff", "--cached", "--quiet"); err != nil {
		return "", fmt.Errorf("commit index does not match HEAD: %w", err)
	}
	return committed.Head, nil
}
