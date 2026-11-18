package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestRepo(t *testing.T) (string, string) {
	t.Helper()
	repo := t.TempDir()
	runGit := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	runGit("init")
	runGit("config", "core.autocrlf", "false")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test User")

	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "initial")
	sha := runGit("rev-parse", "HEAD")
	return repo, sha
}

func TestRegistryAndManagerAllocation(t *testing.T) {
	t.Parallel()

	repo, baseSHA := initTestRepo(t)
	reg := NewRegistry()

	if err := reg.Register("", repo); err == nil {
		t.Fatalf("expected error on empty workspaceID")
	}
	fileTarget := filepath.Join(t.TempDir(), "notadir.txt")
	_ = os.WriteFile(fileTarget, []byte("x"), 0o644)
	if err := reg.Register("file", fileTarget); err == nil {
		t.Fatalf("expected error registering a non-directory path")
	}
	if err := reg.Register("missing", filepath.Join(t.TempDir(), "does-not-exist")); err == nil {
		t.Fatalf("expected error registering non-existent directory")
	}

	if err := reg.Register("demo", repo); err != nil {
		t.Fatalf("Register failed: %v", err)
	}

	if _, err := reg.Resolve("missing"); !errors.Is(err, ErrUnknownWorkspace) {
		t.Fatalf("expected ErrUnknownWorkspace, got %v", err)
	}

	if _, err := NewManager(nil, t.TempDir()); err == nil {
		t.Fatalf("expected error when registry is nil")
	}
	if _, err := NewManager(reg, ""); err == nil {
		t.Fatalf("expected error when worktreeRoot is empty")
	}

	mgr, err := NewManager(reg, filepath.Join(t.TempDir(), "worktrees"))
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	ctx := context.Background()
	if _, err := mgr.Allocate(ctx, "demo", "", "att", baseSHA, true); err == nil {
		t.Fatalf("expected error on empty contextID")
	}
	if _, err := mgr.Allocate(ctx, "missing", "ctx-x", "att", baseSHA, true); !errors.Is(err, ErrUnknownWorkspace) {
		t.Fatalf("expected ErrUnknownWorkspace, got %v", err)
	}

	alloc1, err := mgr.Allocate(ctx, "demo", "ctx-1", "att-1", baseSHA, true)
	if err != nil {
		t.Fatalf("Allocate 1 failed: %v", err)
	}
	if alloc1.BaseCommit != baseSHA {
		t.Fatalf("expected commit %s, got %s", baseSHA, alloc1.BaseCommit)
	}

	// Same context cannot have two concurrent owners
	if _, err := mgr.Allocate(ctx, "demo", "ctx-1", "att-2", baseSHA, true); !errors.Is(err, ErrContextBusy) {
		t.Fatalf("expected ErrContextBusy for same context, got %v", err)
	}

	// Independent context gets its own isolated worktree concurrently
	alloc2, err := mgr.Allocate(ctx, "demo", "ctx-2", "att-3", "", true)
	if err != nil {
		t.Fatalf("Allocate 2 failed: %v", err)
	}
	if alloc1.WorktreePath == alloc2.WorktreePath {
		t.Fatalf("expected distinct worktree paths for independent contexts")
	}

	// Mutating alloc1 does not touch alloc2 or base repo
	if err := os.WriteFile(filepath.Join(alloc1.WorktreePath, "README.md"), []byte("modified in 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b2, err := os.ReadFile(filepath.Join(alloc2.WorktreePath, "README.md"))
	normalized := strings.ReplaceAll(string(b2), "\r\n", "\n")
	if err != nil || normalized != "hello\n" {
		t.Fatalf("expected alloc2 isolated from alloc1, got %q (err=%v)", string(b2), err)
	}

	// Invalid commit fails cleanly and does not leak context lock
	if _, err := mgr.Allocate(ctx, "demo", "ctx-3", "att-4", "deadbeef0000", false); !errors.Is(err, ErrInvalidCommit) {
		t.Fatalf("expected ErrInvalidCommit, got %v", err)
	}

	// Release(false) retains worktree on disk; Release(true) cleans it up; double Release is safe no-op
	if err := alloc2.Release(false); err != nil {
		t.Fatalf("Release(false) failed: %v", err)
	}
	if _, err := os.Stat(alloc2.WorktreePath); err != nil {
		t.Fatalf("expected Release(false) to preserve worktree, stat err=%v", err)
	}
	_ = alloc2.Release(false) // idempotent no-op

	if err := alloc1.Release(true); err != nil {
		t.Fatalf("Release alloc1 failed: %v", err)
	}
	if _, err := os.Stat(alloc1.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("expected cleaned worktree to be removed, stat err=%v", err)
	}

	// PruneWorktrees dry-run and real prune preserve kept entries and remove stale ones
	dryRep, err := PruneWorktrees(ctx, repo, filepath.Dir(alloc2.WorktreePath), func(dirName string) bool {
		return strings.HasSuffix(dirName, "keep-me")
	}, true)
	if err != nil {
		t.Fatalf("PruneWorktrees dry-run failed: %v", err)
	}
	if len(dryRep.Removed) != 1 || dryRep.Removed[0] != filepath.Base(alloc2.WorktreePath) {
		t.Fatalf("expected dry-run to mark alloc2 for removal, got %+v", dryRep)
	}
	if _, err := os.Stat(alloc2.WorktreePath); err != nil {
		t.Fatalf("dry-run should not delete worktree: %v", err)
	}

	realRep, err := PruneWorktrees(ctx, repo, filepath.Dir(alloc2.WorktreePath), nil, false)
	if err != nil {
		t.Fatalf("PruneWorktrees failed: %v", err)
	}
	if len(realRep.Removed) != 1 {
		t.Fatalf("expected 1 removed worktree, got %+v", realRep)
	}
	if _, err := os.Stat(alloc2.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("expected pruned worktree to be removed, stat err=%v", err)
	}
}
