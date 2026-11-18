package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/store"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/workspace"
)

func initFixtureRepo(t *testing.T) (string, string) {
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
	runGit("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "initial")
	return repo, runGit("rev-parse", "HEAD")
}

func seedGovernanceState(t *testing.T, stateFile, baseSHA string) (string, string, string) {
	t.Helper()
	st, err := store.New(stateFile)
	if err != nil {
		t.Fatal(err)
	}

	// Task 1: completed implement task with valid unified diff patch
	req1 := contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-impl-1",
		WorkerID:          "agy",
		Operation:         contracts.OpImplement,
		Workspace:         contracts.WorkspaceSpec{ID: "my-app", BaseCommit: baseSHA},
		Instructions:      "Update README",
		PolicyProfile:     "workspace-patch",
		ValidationProfile: "git-diff-check",
		RetentionPolicy:   contracts.RetentionKeepUntilAccepted,
	}
	t1, _, err := st.AdmitRequest("alice", req1, contracts.RouteACP)
	if err != nil {
		t.Fatal(err)
	}
	patch := "diff --git a/README.md b/README.md\nindex ce01362..94954ab 100644\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-hello\n+hello world\n"
	if err := st.CompleteAttempt(t1.TaskID, t1.CurrentAttemptID, contracts.ResultManifest{
		Identity: contracts.IdentityRecord{
			PrincipalID:  "alice",
			RequestID:    req1.RequestID,
			AttemptID:    t1.CurrentAttemptID,
			Route:        contracts.RouteACP,
			WorkerID:     "agy",
			WorkspaceID:  "my-app",
			BaseCommit:   baseSHA,
			AGYSessionID: "sess-1",
			A2ATaskID:    t1.TaskID,
		},
		ExecutionStatus:  contracts.StatusCompleted,
		ValidationStatus: contracts.ValidationPassed,
		AcceptanceStatus: contracts.AcceptancePending,
		DurationMs:       125,
		Summary:          "updated README",
		ChangePackage: &contracts.ChangePackage{
			BaseCommit: baseSHA,
			Patch:      patch,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Task 2: unknown task needing reconciliation
	req2 := contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-unk-2",
		WorkerID:          "opencode",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "other-app", BaseCommit: baseSHA},
		Instructions:      "Review repo",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}
	t2, _, err := st.AdmitRequest("alice", req2, contracts.RouteA2A)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteAttempt(t2.TaskID, t2.CurrentAttemptID, contracts.ResultManifest{
		Identity: contracts.IdentityRecord{
			PrincipalID: "alice",
			RequestID:   req2.RequestID,
			AttemptID:   t2.CurrentAttemptID,
			Route:       contracts.RouteA2A,
			WorkerID:    "opencode",
			WorkspaceID: "other-app",
			A2ATaskID:   t2.TaskID,
		},
		ExecutionStatus:  contracts.StatusUnknown,
		ValidationStatus: contracts.ValidationNotRun,
		AcceptanceStatus: contracts.AcceptancePending,
		Summary:          "transport lost",
	}); err != nil {
		t.Fatal(err)
	}

	// Task 3: completed review task with approval question
	req3 := contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-rev-3",
		WorkerID:          "agy",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "my-app", BaseCommit: baseSHA},
		Instructions:      "Audit code",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}
	t3, _, err := st.AdmitRequest("alice", req3, contracts.RouteACP)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordQuestion(t3.TaskID, t3.CurrentAttemptID, "Allow read?", "read", []string{"allow_once"}); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteAttempt(t3.TaskID, t3.CurrentAttemptID, contracts.ResultManifest{
		Identity: contracts.IdentityRecord{
			PrincipalID: "alice",
			RequestID:   req3.RequestID,
			AttemptID:   t3.CurrentAttemptID,
			Route:       contracts.RouteACP,
			WorkerID:    "agy",
			WorkspaceID: "my-app",
			A2ATaskID:   t3.TaskID,
		},
		ExecutionStatus:  contracts.StatusCompleted,
		ValidationStatus: contracts.ValidationNotRun,
		AcceptanceStatus: contracts.AcceptancePending,
		Summary:          "review ok",
	}); err != nil {
		t.Fatal(err)
	}

	return t1.TaskID, t2.TaskID, t3.TaskID
}

func TestTasksInspectDecideReconcileApplyAndSnapshot(t *testing.T) {
	t.Parallel()

	repo, baseSHA := initFixtureRepo(t)
	stateFile := filepath.Join(t.TempDir(), "state.json")
	t1ID, t2ID, t3ID := seedGovernanceState(t, stateFile, baseSHA)

	// 1. tasks table + filtered json
	var out bytes.Buffer
	if err := runTasks([]string{"--state-file", stateFile, "--format", "table"}, &out); err != nil {
		t.Fatalf("runTasks table failed: %v", err)
	}
	if !strings.Contains(out.String(), t1ID) || !strings.Contains(out.String(), t2ID) {
		t.Fatalf("expected task IDs in table output, got:\n%s", out.String())
	}

	out.Reset()
	if err := runTasks([]string{"--state-file", stateFile, "--status", "unknown", "--worker", "opencode", "--format", "json"}, &out); err != nil {
		t.Fatalf("runTasks json failed: %v", err)
	}
	var listed []taskSummary
	if err := json.Unmarshal(out.Bytes(), &listed); err != nil {
		t.Fatalf("decode tasks json: %v", err)
	}
	if len(listed) != 1 || listed[0].TaskID != t2ID {
		t.Fatalf("expected only %s, got %+v", t2ID, listed)
	}

	// 2. inspect (--patch, --correlation, --questions)
	out.Reset()
	if err := runInspect([]string{"--state-file", stateFile, "--task-id", t1ID, "--patch"}, &out); err != nil {
		t.Fatalf("runInspect --patch failed: %v", err)
	}
	if !strings.Contains(out.String(), "+hello world") {
		t.Fatalf("expected patch diff, got %s", out.String())
	}

	out.Reset()
	if err := runInspect([]string{"--state-file", stateFile, "--task-id", t1ID, "--correlation"}, &out); err != nil {
		t.Fatalf("runInspect --correlation failed: %v", err)
	}
	var corr contracts.CorrelationRecord
	if err := json.Unmarshal(out.Bytes(), &corr); err != nil || corr.DurationMs != 125 {
		t.Fatalf("unexpected correlation output: %s (err=%v)", out.String(), err)
	}

	out.Reset()
	if err := runInspect([]string{"--state-file", stateFile, "--task-id", t3ID, "--questions"}, &out); err != nil {
		t.Fatalf("runInspect --questions failed: %v", err)
	}
	if !strings.Contains(out.String(), "Allow read?") {
		t.Fatalf("expected question in inspect output: %s", out.String())
	}

	// 3. decide (reject review task)
	out.Reset()
	if err := runDecide([]string{"--state-file", stateFile, "--task-id", t3ID, "--status", "rejected"}, &out); err != nil {
		t.Fatalf("runDecide failed: %v", err)
	}
	if !strings.Contains(out.String(), `"acceptanceStatus": "rejected"`) {
		t.Fatalf("expected rejected acceptanceStatus, got %s", out.String())
	}
	if err := runDecide([]string{"--state-file", stateFile, "--task-id", t3ID, "--status", "bogus"}, &out); err == nil {
		t.Fatalf("expected invalid decide status to fail")
	}

	// 4. reconcile unknown task
	out.Reset()
	if err := runReconcile([]string{"--state-file", stateFile, "--task-id", t2ID, "--status", "cancelled", "--note", "verified stopped"}, &out); err != nil {
		t.Fatalf("runReconcile failed: %v", err)
	}
	if !strings.Contains(out.String(), `"status": "cancelled"`) {
		t.Fatalf("expected cancelled status after reconcile, got %s", out.String())
	}

	// 5. snapshot create + apply-patch --dry-run + apply-patch --accept + snapshot restore
	snapFile := filepath.Join(t.TempDir(), "snap.json")
	out.Reset()
	if err := runSnapshot([]string{"--state-file", stateFile, "--action", "create", "--snapshot-file", snapFile}, &out); err != nil {
		t.Fatalf("runSnapshot create failed: %v", err)
	}

	out.Reset()
	if err := runApplyPatch([]string{"--state-file", stateFile, "--task-id", t1ID, "--target-dir", repo, "--dry-run"}, &out); err != nil {
		t.Fatalf("runApplyPatch --dry-run failed: %v", err)
	}
	out.Reset()
	if err := runApplyPatch([]string{"--state-file", stateFile, "--task-id", t1ID, "--target-dir", repo, "--accept"}, &out); err != nil {
		t.Fatalf("runApplyPatch --accept failed: %v", err)
	}
	readmeBytes, err := os.ReadFile(filepath.Join(repo, "README.md"))
	if err != nil || strings.TrimSpace(string(readmeBytes)) != "hello world" {
		t.Fatalf("expected patched README.md, got %q (err=%v)", string(readmeBytes), err)
	}

	out.Reset()
	if err := runSnapshot([]string{"--state-file", stateFile, "--action", "restore", "--snapshot-file", snapFile}, &out); err != nil {
		t.Fatalf("runSnapshot restore failed: %v", err)
	}
	stReloaded, _ := store.New(stateFile)
	rec1, _ := stReloaded.GetTask("", t1ID)
	if rec1.Manifest.AcceptanceStatus != contracts.AcceptancePending {
		t.Fatalf("expected restored acceptanceStatus=pending, got %s", rec1.Manifest.AcceptanceStatus)
	}
}

func TestPruneProtectsActiveAndUnacceptedWorktrees(t *testing.T) {
	t.Parallel()

	repo, baseSHA := initFixtureRepo(t)
	stateFile := filepath.Join(t.TempDir(), "state.json")
	t1ID, t2ID, _ := seedGovernanceState(t, stateFile, baseSHA)

	st, _ := store.New(stateFile)
	r1, _ := st.GetTask("", t1ID) // completed keep-until-accepted (unaccepted)
	r2, _ := st.GetTask("", t2ID) // unknown (non-terminal)

	wtRoot := filepath.Join(t.TempDir(), "wt")
	reg := workspace.NewRegistry()
	_ = reg.Register("my-app", repo)
	mgr, _ := workspace.NewManager(reg, wtRoot)

	ctx := context.Background()
	a1, err := mgr.Allocate(ctx, "my-app", r1.ContextID, r1.CurrentAttemptID, baseSHA, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = a1.Release(false)

	a2, err := mgr.Allocate(ctx, "my-app", r2.ContextID, r2.CurrentAttemptID, baseSHA, false)
	if err != nil {
		t.Fatal(err)
	}
	_ = a2.Release(false)

	aOrphan, err := mgr.Allocate(ctx, "my-app", "ctx-orphan", "att-orphan", baseSHA, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = aOrphan.Release(false)

	// Dry run removes only orphan; keeps both unaccepted r1 and unknown r2
	var out bytes.Buffer
	if err := runPrune([]string{"--repo", repo, "--worktree-root", wtRoot, "--state-file", stateFile, "--dry-run"}, &out); err != nil {
		t.Fatalf("runPrune --dry-run failed: %v", err)
	}
	var rep workspace.PruneReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Removed) != 1 || rep.Removed[0] != filepath.Base(aOrphan.WorktreePath) || len(rep.Kept) != 2 {
		t.Fatalf("unexpected dry-run prune report: %+v", rep)
	}

	// Real prune removes orphan, keeps r1 & r2
	out.Reset()
	if err := runPrune([]string{"--repo", repo, "--worktree-root", wtRoot, "--state-file", stateFile}, &out); err != nil {
		t.Fatalf("runPrune failed: %v", err)
	}
	if _, err := os.Stat(aOrphan.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("expected orphan worktree removed, err=%v", err)
	}
	if _, err := os.Stat(a1.WorktreePath); err != nil {
		t.Fatalf("expected unaccepted keep-until-accepted worktree kept, err=%v", err)
	}
	if _, err := os.Stat(a2.WorktreePath); err != nil {
		t.Fatalf("expected unknown task worktree kept, err=%v", err)
	}

	// --include-unaccepted removes r1 while still keeping unknown r2
	out.Reset()
	if err := runPrune([]string{"--repo", repo, "--worktree-root", wtRoot, "--state-file", stateFile, "--include-unaccepted"}, &out); err != nil {
		t.Fatalf("runPrune --include-unaccepted failed: %v", err)
	}
	if _, err := os.Stat(a1.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("expected unaccepted terminal worktree pruned under --include-unaccepted, err=%v", err)
	}
	if _, err := os.Stat(a2.WorktreePath); err != nil {
		t.Fatalf("expected unknown worktree still kept under --include-unaccepted, err=%v", err)
	}
}

func TestSetupAndDoctor(t *testing.T) {
	t.Parallel()

	repo, baseSHA := initFixtureRepo(t)
	stateFile := filepath.Join(t.TempDir(), "state.json")
	_, _, _ = seedGovernanceState(t, stateFile, baseSHA)

	// Setup outputs for all harnesses
	for _, h := range []string{"opencode", "claude", "codex", "cursor", "a2a"} {
		var out bytes.Buffer
		err := runSetup([]string{
			"--harness", h,
			"--worker", "agy",
			"--workspace-id", "demo",
			"--repo", repo,
			"--state-file", stateFile,
			"--binary", "/usr/local/bin/agy-harness",
		}, &out)
		if err != nil {
			t.Fatalf("runSetup(%s) failed: %v", h, err)
		}
		if !strings.Contains(out.String(), "agy-harness") || !strings.Contains(out.String(), "demo") {
			t.Fatalf("unexpected setup output for %s:\n%s", h, out.String())
		}
	}

	// --write creates opencode.json and refuses overwrite without --force
	var out bytes.Buffer
	if err := runSetup([]string{"--harness", "opencode", "--repo", repo, "--write"}, &out); err != nil {
		t.Fatalf("runSetup --write failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "opencode.json")); err != nil {
		t.Fatalf("expected opencode.json written: %v", err)
	}
	if err := runSetup([]string{"--harness", "opencode", "--repo", repo, "--write"}, &out); err == nil {
		t.Fatalf("expected overwrite error without --force")
	}
	if err := runSetup([]string{"--harness", "opencode", "--repo", repo, "--write", "--force"}, &out); err != nil {
		t.Fatalf("runSetup --write --force failed: %v", err)
	}

	// Doctor detects warnings (.gitignore missing + unknown task) and fails under --strict
	out.Reset()
	err := runDoctor([]string{"--repo", repo, "--state-file", stateFile, "--strict", "--format", "table"}, &out)
	if err == nil {
		t.Fatalf("expected doctor --strict to fail when warnings/missing checks exist; output:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "governance.unknown_tasks") || !strings.Contains(out.String(), "repo.gitignore") {
		t.Fatalf("expected gitignore and unknown_tasks checks in doctor output:\n%s", out.String())
	}

	// Doctor fails on corrupt state file
	badState := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(badState, []byte("{corrupt"), 0o644)
	out.Reset()
	if err := runDoctor([]string{"--repo", repo, "--state-file", badState}, &out); err == nil {
		t.Fatalf("expected doctor to fail on corrupt state file")
	}
}
