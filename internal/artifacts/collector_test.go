package artifacts

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
)

func setupGitFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("line1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "remove.txt"), []byte("bye\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "base")
	return dir, run("rev-parse", "HEAD")
}

func TestCollectChangePackage(t *testing.T) {
	t.Parallel()

	dir, base := setupGitFixture(t)
	// Modify, add untracked text, add untracked binary, delete
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("line1\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "added.txt"), []byte("new file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blob.bin"), []byte{0x00, 0x01, 0x02, 0xff}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "remove.txt")); err != nil {
		t.Fatal(err)
	}

	pkg, err := CollectChangePackage(context.Background(), dir, base)
	if err != nil {
		t.Fatalf("CollectChangePackage failed: %v", err)
	}
	if pkg.BaseCommit != base {
		t.Fatalf("expected base %s, got %s", base, pkg.BaseCommit)
	}
	if !strings.Contains(pkg.Patch, "added.txt") || !strings.Contains(pkg.Patch, "GIT binary patch") {
		t.Fatalf("expected patch to include added.txt and binary patch, got:\n%s", pkg.Patch)
	}

	byPath := map[string]contracts.FileChange{}
	for _, f := range pkg.Files {
		byPath[f.Path] = f
	}
	if byPath["keep.txt"].Action != "modified" || byPath["keep.txt"].SHA256 == "" {
		t.Fatalf("unexpected keep.txt change: %+v", byPath["keep.txt"])
	}
	if byPath["added.txt"].Action != "added" || byPath["added.txt"].Binary {
		t.Fatalf("unexpected added.txt change: %+v", byPath["added.txt"])
	}
	if byPath["blob.bin"].Action != "added" || !byPath["blob.bin"].Binary || byPath["blob.bin"].SizeBytes != 4 {
		t.Fatalf("unexpected blob.bin change: %+v", byPath["blob.bin"])
	}
	if byPath["remove.txt"].Action != "deleted" {
		t.Fatalf("unexpected remove.txt change: %+v", byPath["remove.txt"])
	}
}

func TestRunValidationProfile(t *testing.T) {
	t.Parallel()

	dir, _ := setupGitFixture(t)
	ctx := context.Background()

	// Profile "none" explicitly lists checks not run
	repNone, stNone, err := RunValidationProfile(ctx, dir, "none")
	if err != nil {
		t.Fatalf("RunValidationProfile none failed: %v", err)
	}
	if stNone != contracts.ValidationNotRun || len(repNone.ChecksNotRun) != 2 {
		t.Fatalf("expected ValidationNotRun with 2 checksNotRun, got %s (%v)", stNone, repNone.ChecksNotRun)
	}

	// Profile "git-diff-check" passes on clean diff
	repDiff, stDiff, err := RunValidationProfile(ctx, dir, "git-diff-check")
	if err != nil {
		t.Fatalf("RunValidationProfile git-diff-check failed: %v", err)
	}
	if stDiff != contracts.ValidationPassed || len(repDiff.Checks) != 1 || !repDiff.Checks[0].Passed {
		t.Fatalf("expected git-diff-check to pass, got %s (%+v)", stDiff, repDiff)
	}

	// Introduce whitespace error so git diff --check fails
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("trailing spaces   \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repFail, stFail, err := RunValidationProfile(ctx, dir, "git-diff-check")
	if err != nil {
		t.Fatalf("RunValidationProfile failed check returned err: %v", err)
	}
	if stFail != contracts.ValidationFailed || repFail.Checks[0].Passed {
		t.Fatalf("expected ValidationFailed on trailing spaces, got %s", stFail)
	}

	// Unknown profile returns error
	if _, _, err := RunValidationProfile(ctx, dir, "unknown-profile"); err == nil {
		t.Fatalf("expected error for unknown profile")
	}
}

func TestVerifyPatchAppliesAndApplyPatch(t *testing.T) {
	t.Parallel()

	repo, base := setupGitFixture(t)
	ctx := context.Background()

	// Create a patch in a temporary clone/worktree
	wt := filepath.Join(t.TempDir(), "wt")
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "--detach", wt, base).CombinedOutput(); err != nil {
		t.Fatalf("worktree add failed: %v (%s)", err, string(out))
	}
	defer func() {
		_ = exec.Command("git", "-C", repo, "worktree", "remove", "--force", wt).Run()
	}()

	if err := os.WriteFile(filepath.Join(wt, "new_feature.txt"), []byte("hello patch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "keep.txt"), []byte("line1\npatched\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	pkg, err := CollectChangePackage(ctx, wt, base)
	if err != nil {
		t.Fatalf("CollectChangePackage failed: %v", err)
	}

	// Verify patch applies cleanly to base commit
	if err := VerifyPatchApplies(ctx, repo, base, pkg.Patch); err != nil {
		t.Fatalf("VerifyPatchApplies failed: %v", err)
	}

	// Corrupt patch must fail verification
	if err := VerifyPatchApplies(ctx, repo, base, "diff --git a/nonexistent.txt b/nonexistent.txt\n--- a/nonexistent.txt\n+++ b/nonexistent.txt\n@@ -1 +1 @@\n-old\n+new\n"); err == nil {
		t.Fatalf("expected corrupt patch verification to fail")
	}

	// ApplyPatch onto clean base repo applies changes
	if err := ApplyPatch(ctx, repo, pkg.Patch); err != nil {
		t.Fatalf("ApplyPatch failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(repo, "new_feature.txt"))
	if err != nil || strings.ReplaceAll(string(data), "\r\n", "\n") != "hello patch\n" {
		t.Fatalf("expected new_feature.txt applied, got %q (err=%v)", string(data), err)
	}

	// Empty patch is no-op
	if err := VerifyPatchApplies(ctx, repo, base, ""); err != nil {
		t.Fatalf("expected empty patch check to succeed, got %v", err)
	}
}
