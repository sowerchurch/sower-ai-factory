package factory

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func testGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func testFile(t *testing.T, root, name string, data []byte) {
	t.Helper()
	file := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0644); err != nil {
		t.Fatal(err)
	}
}

func testRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	testGit(t, root, "init", "-q")
	testGit(t, root, "config", "user.name", "Test")
	testGit(t, root, "config", "user.email", "test@example.com")
	testGit(t, root, "config", "commit.gpgsign", "false")
	testFile(t, root, "tracked", []byte("abcd"))
	testGit(t, root, "add", "--", "tracked")
	testGit(t, root, "commit", "-qm", "initial")
	return root
}

func unbornRepo(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	testGit(t, root, "init", "-q")
	testGit(t, root, "config", "user.name", "Test")
	testGit(t, root, "config", "user.email", "test@example.com")
	testGit(t, root, "config", "commit.gpgsign", "false")
	return root
}

func TestUnbornSnapshotAndCommitSafety(t *testing.T) {
	ctx := context.Background()
	root := unbornRepo(t)
	before := snapshot(t, root)
	if before.Head != "" || before.HeadRef == "" {
		t.Fatalf("unborn snapshot: %+v", before)
	}
	testGit(t, root, "symbolic-ref", "HEAD", "refs/heads/other")
	other := snapshot(t, root)
	if len(validateWrites(root, "builder", before, other)) == 0 {
		t.Fatal("unborn branch switch accepted")
	}
	testFile(t, root, "owned", []byte("owned"))
	expected := snapshot(t, root)
	if _, err := commitOwned(ctx, commitRequest{Root: root, Message: "bad", Before: before, Expected: expected}); err == nil {
		t.Fatal("commit accepted changed branch")
	}
	before = other
	expected = snapshot(t, root)
	testFile(t, root, "operator", []byte("keep"))
	if _, err := commitOwned(ctx, commitRequest{Root: root, Message: "bad", Before: before, Expected: expected}); err == nil {
		t.Fatal("commit accepted unrelated file")
	}
	if data, err := os.ReadFile(filepath.Join(root, "operator")); err != nil || string(data) != "keep" {
		t.Fatalf("operator file changed: %q %v", data, err)
	}
	if err := os.Remove(filepath.Join(root, "operator")); err != nil {
		t.Fatal(err)
	}
	testGit(t, root, "add", "owned")
	if _, err := commitOwned(ctx, commitRequest{Root: root, Message: "bad", Before: before, Expected: snapshot(t, root)}); err == nil {
		t.Fatal("commit accepted changed index")
	}
	testGit(t, root, "commit", "-qm", "external")
	after := snapshot(t, root)
	if len(validateWrites(root, "builder", before, after)) == 0 {
		t.Fatal("external first commit accepted")
	}
	root = unbornRepo(t)
	before = snapshot(t, root)
	testGit(t, root, "commit", "--allow-empty", "-qm", "external")
	after = snapshot(t, root)
	if before.Index != after.Index || len(validateWrites(root, "scout", before, after)) != 1 {
		t.Fatal("external empty root commit not detected")
	}
}

func TestUnbornInvalidHead(t *testing.T) {
	for _, kind := range []string{"detached-missing", "malformed-head", "malformed-ref", "missing-object", "non-commit", "ref-loop", "non-branch"} {
		t.Run(kind, func(t *testing.T) {
			root := unbornRepo(t)
			ref := testGit(t, root, "symbolic-ref", "HEAD")
			gitdir := filepath.Join(root, ".git")
			switch kind {
			case "detached-missing":
				testFile(t, gitdir, "HEAD", []byte(strings.Repeat("1", 40)+"\n"))
			case "malformed-head":
				testFile(t, gitdir, "HEAD", []byte("not a ref\n"))
			case "malformed-ref":
				testFile(t, gitdir, ref, []byte("broken\n"))
			case "missing-object":
				testFile(t, gitdir, ref, []byte(strings.Repeat("1", 40)+"\n"))
			case "non-commit":
				blob := testGit(t, root, "hash-object", "-w", "--stdin")
				testFile(t, gitdir, ref, []byte(blob+"\n"))
			case "ref-loop":
				testFile(t, gitdir, ref, []byte("ref: "+ref+"\n"))
			case "non-branch":
				testFile(t, gitdir, "HEAD", []byte("ref: refs/tags/missing\n"))
			}
			if _, err := takeSnapshot(context.Background(), root); err == nil {
				t.Fatal("invalid HEAD accepted")
			}
		})
	}
}

func snapshot(t *testing.T, root string) treeState {
	t.Helper()
	s, err := takeSnapshot(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSnapshotFileChanges(t *testing.T) {
	root := testRepo(t)
	testFile(t, root, "existing untracked", []byte("first"))
	before := snapshot(t, root)
	testFile(t, root, "tracked", []byte("wxyz"))
	testFile(t, root, "existing untracked", []byte("other"))
	testFile(t, root, "binary \nname", []byte{0, 1, 0xff})
	if got, want := changedPaths(before, snapshot(t, root)), []string{"binary \nname", "existing untracked", "tracked"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("changed paths: got %q want %q", got, want)
	}
	before = snapshot(t, root)
	if err := os.Remove(filepath.Join(root, "tracked")); err != nil {
		t.Fatal(err)
	}
	if got := changedPaths(before, snapshot(t, root)); !reflect.DeepEqual(got, []string{"tracked"}) {
		t.Fatalf("deleted paths: %q", got)
	}
}

func TestSnapshotSymlinkAndMode(t *testing.T) {
	root := testRepo(t)
	if err := os.Symlink("one", filepath.Join(root, "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	before := snapshot(t, root)
	if err := os.Remove(filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("two", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "tracked"), 0755); err != nil {
		t.Fatal(err)
	}
	if got := changedPaths(before, snapshot(t, root)); !reflect.DeepEqual(got, []string{"link", "tracked"}) {
		t.Fatalf("symlink/mode changes: %q", got)
	}

	testFile(t, root, "nested/file", []byte("safe"))
	testGit(t, root, "add", "nested/file")
	if err := os.Remove(filepath.Join(root, "nested/file")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "nested")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "nested")); err != nil {
		t.Fatal(err)
	}
	if _, err := takeSnapshot(context.Background(), root); err == nil {
		t.Fatal("snapshot followed a symlink ancestor")
	}
}

func TestSnapshotGitChanges(t *testing.T) {
	root := testRepo(t)
	before := snapshot(t, root)
	testGit(t, root, "status", "--porcelain")
	if after := snapshot(t, root); before.Index != after.Index {
		t.Fatal("status changed semantic index fingerprint")
	}
	testFile(t, root, "tracked", []byte("edit"))
	testGit(t, root, "add", "tracked")
	staged := snapshot(t, root)
	if staged.Index == before.Index || len(validateWrites(root, "builder", before, staged)) == 0 {
		t.Fatal("index mutation not detected")
	}
	testGit(t, root, "commit", "-qm", "agent commit")
	after := snapshot(t, root)
	if after.Head == before.Head || len(validateWrites(root, "builder", before, after)) == 0 {
		t.Fatal("HEAD mutation not detected")
	}
}

func TestWritePolicy(t *testing.T) {
	tests := []struct {
		role, name string
		allowed    bool
	}{
		{"builder", "internal/app/server.go", true}, {"builder", "go.mod", true},
		{"builder", "internal/factory/runtime.go", false}, {"builder", ".opencode/config.json", false},
		{"builder", ".git/config", false}, {"builder", ".sower-factory/state", false},
		{"builder", "grader/check.go", false}, {"builder", ".grader/config.json", false},
		{"builder", "config/app.json", true},
		{"builder", "adws/adw_build.py", false}, {"builder", "adws/adw_build.go", false},
		{"builder", "adws/adw_modules/x", false}, {"builder", "adws/adw_sssf_config/x", false},
		{"builder", "adws/go.mod", false}, {"builder", "adws/go.sum", false},
		{"builder", "internal/opencode/x", false}, {"builder", "internal/store/x", false},
		{"builder", "internal/config/x", false}, {"builder", "cmd/sower-factory/x", false},
		{"builder", "sower-factory.json", false}, {"builder", ".sower-factory.json", false},
		{"planner", "specs/plan.md", true}, {"planner", "src/app.go", false},
		{"scout", "specs/plan.md", false}, {"reviewer", "README.md", false},
		{"documenter", "docs/guide.txt", true}, {"documenter", "app_docs/readme.txt", true},
		{"documenter", "src/notes.md", true}, {"documenter", "src/main.go", false},
		{"documenter", "internal/factory/README.md", false}, {"documenter", "guardrails/grader.md", false},
		{"unknown", "README.md", false},
	}
	for _, tt := range tests {
		t.Run(tt.role+"/"+tt.name, func(t *testing.T) {
			before := treeState{Head: "h", Index: "i", Files: map[string]string{}}
			after := treeState{Head: "h", Index: "i", Files: map[string]string{tt.name: "content"}}
			if got := len(validateWrites("", tt.role, before, after)) == 0; got != tt.allowed {
				t.Fatalf("allowed = %v, want %v", got, tt.allowed)
			}
		})
	}
	for _, role := range []string{"builder", "planner", "scout", "reviewer", "documenter"} {
		before := treeState{Head: "a", Index: "b"}
		after := treeState{Head: "c", Index: "d"}
		if got := validateWrites("", role, before, after); len(got) != 2 {
			t.Fatalf("%s: expected HEAD and index violations: %v", role, got)
		}
	}
}

func TestRequireClean(t *testing.T) {
	root := testRepo(t)
	ctx := context.Background()
	if err := requireClean(ctx, root); err != nil {
		t.Fatal(err)
	}
	testFile(t, root, "untracked", []byte("x"))
	if err := requireClean(ctx, root); err == nil {
		t.Fatal("dirty untracked file accepted")
	}
	if err := os.Remove(filepath.Join(root, "untracked")); err != nil {
		t.Fatal(err)
	}
	testFile(t, root, "tracked", []byte("edit"))
	testGit(t, root, "add", "tracked")
	if err := requireClean(ctx, root); err == nil {
		t.Fatal("staged file accepted")
	}
	if err := requireClean(ctx, t.TempDir()); err == nil {
		t.Fatal("non-repository accepted")
	}
}

func TestCommitOwned(t *testing.T) {
	root := testRepo(t)
	ctx := context.Background()
	before := snapshot(t, root)
	if err := os.Remove(filepath.Join(root, "tracked")); err != nil {
		t.Fatal(err)
	}
	name := ":new \nfile"
	testFile(t, root, name, []byte{0, 1, 255})
	expected := snapshot(t, root)
	sha, err := commitOwned(ctx, commitRequest{Root: root, Message: "owned", Before: before, Expected: expected})
	if err != nil {
		t.Fatal(err)
	}
	if sha != testGit(t, root, "rev-parse", "HEAD") {
		t.Fatal("wrong commit SHA")
	}
	if err := requireClean(ctx, root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "tracked")); !os.IsNotExist(err) {
		t.Fatalf("deleted file exists: %v", err)
	}
}

func TestCommitRejectsConcurrentEdit(t *testing.T) {
	root := testRepo(t)
	before := snapshot(t, root)
	testFile(t, root, "tracked", []byte("edit"))
	expected := snapshot(t, root)
	testFile(t, root, "operator", []byte("do not delete"))
	_, err := commitOwned(context.Background(), commitRequest{Root: root, Message: "owned", Before: before, Expected: expected})
	if err == nil {
		t.Fatal("concurrent edit accepted")
	}
	if got, err := os.ReadFile(filepath.Join(root, "operator")); err != nil || string(got) != "do not delete" {
		t.Fatalf("operator file altered: %q %v", got, err)
	}
	if head := testGit(t, root, "rev-parse", "HEAD"); head != before.Head {
		t.Fatal("commit made despite concurrent edit")
	}
}

func TestCommitRejectsHookChanges(t *testing.T) {
	root := testRepo(t)
	before := snapshot(t, root)
	testFile(t, root, "tracked", []byte("edit"))
	expected := snapshot(t, root)
	hook := filepath.Join(root, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nprintf hook > tracked\ngit add -- tracked\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := commitOwned(context.Background(), commitRequest{Root: root, Message: "owned", Before: before, Expected: expected}); err == nil {
		t.Fatal("commit accepted hook-altered content")
	}
}
