package coordinator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/acp"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/store"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/workspace"
)

type fakeWorker struct {
	workDir       string
	promptHandler func(ctx context.Context, sessionID, text string, onUpdate acp.UpdateHandler, onPermission acp.PermissionHandler) (*acp.PromptResult, error)
	initErr       error
	sessErr       error
	resumeErr     error
	maxOutput     int64
	cancelled     bool
	closed        bool
}

func (f *fakeWorker) Initialize(ctx context.Context) (*acp.InitializeResult, error) {
	if f.initErr != nil {
		return nil, f.initErr
	}
	var r acp.InitializeResult
	r.ProtocolVersion = 1
	r.AgentInfo.Name = "Fake ACP"
	r.AgentInfo.Version = "1.5.10"
	return &r, nil
}

func (f *fakeWorker) NewSession(ctx context.Context, cwd string) (*acp.NewSessionResult, error) {
	if f.sessErr != nil {
		return nil, f.sessErr
	}
	return &acp.NewSessionResult{SessionID: "fake-sess-1"}, nil
}

func (f *fakeWorker) ResumeSession(ctx context.Context, sessionID, cwd string) (*acp.NewSessionResult, error) {
	if f.resumeErr != nil {
		return nil, f.resumeErr
	}
	return &acp.NewSessionResult{SessionID: sessionID}, nil
}

func (f *fakeWorker) SetConfigOption(ctx context.Context, sessionID, configID, value string) error {
	return nil
}

func (f *fakeWorker) SetMaxOutputBytes(limit int64) {
	f.maxOutput = limit
}

func (f *fakeWorker) Prompt(ctx context.Context, sessionID, text string, onUpdate acp.UpdateHandler, onPermission acp.PermissionHandler) (*acp.PromptResult, error) {
	if f.promptHandler != nil {
		return f.promptHandler(ctx, sessionID, text, onUpdate, onPermission)
	}
	if onUpdate != nil {
		onUpdate(acp.SessionUpdate{
			SessionID: sessionID,
			Update: acp.SessionUpdateBody{
				SessionUpdate: "agent_message_chunk",
				Content: &acp.ContentBlock{
					Type: "text",
					Text: "Review complete",
				},
			},
		})
	}
	return &acp.PromptResult{StopReason: "end_turn", Text: "Review complete"}, nil
}

func (f *fakeWorker) Cancel(ctx context.Context, sessionID string) error {
	f.cancelled = true
	return nil
}

func (f *fakeWorker) Close() error {
	f.closed = true
	return nil
}

type fakeA2ADispatcher struct {
	manifest *contracts.ResultManifest
	err      error
}

func (d *fakeA2ADispatcher) Delegate(ctx context.Context, req contracts.DelegationRequest) (*contracts.ResultManifest, error) {
	if d.err != nil {
		return nil, d.err
	}
	return d.manifest, nil
}

func setupCoordFixture(t *testing.T) (*store.Store, *workspace.Manager, string) {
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
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")
	sha := runGit("rev-parse", "HEAD")

	st, err := store.New("")
	if err != nil {
		t.Fatal(err)
	}
	reg := workspace.NewRegistry()
	if err := reg.Register("repo", repo); err != nil {
		t.Fatal(err)
	}
	mgr, err := workspace.NewManager(reg, filepath.Join(t.TempDir(), "wt"))
	if err != nil {
		t.Fatal(err)
	}
	return st, mgr, sha
}

func TestCoordinatorACPImplementWithValidationAndDedup(t *testing.T) {
	t.Parallel()

	st, mgr, sha := setupCoordFixture(t)
	calls := 0

	coord, err := New(Config{
		Store:      st,
		Workspaces: mgr,
		WorkerFactory: func(ctx context.Context, workDir string) (ACPWorker, error) {
			calls++
			return &fakeWorker{
				workDir: workDir,
				promptHandler: func(ctx context.Context, sessionID, text string, onUpdate acp.UpdateHandler, onPermission acp.PermissionHandler) (*acp.PromptResult, error) {
					// Trigger escalation callback via terminal permission request
					if onPermission != nil {
						pReq := acp.PermissionRequest{
							SessionID: sessionID,
							Options: []acp.PermissionOption{
								{OptionID: "allow_once", Kind: "allow_once"},
								{OptionID: "reject_once", Kind: "reject_once"},
							},
						}
						pReq.ToolCall.Kind = "terminal"
						pReq.ToolCall.Title = "Run check"
						out := onPermission(pReq)
						if out.OptionID != "allow_once" {
							return nil, errors.New("expected escalation allow_once")
						}
					}
					if err := os.WriteFile(filepath.Join(workDir, "patch.txt"), []byte("patched\n"), 0o644); err != nil {
						return nil, err
					}
					return &acp.PromptResult{StopReason: "end_turn", Text: "Implemented patch.txt"}, nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	req := contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-impl-1",
		ContextID:         "ctx-impl-1",
		Operation:         contracts.OpImplement,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Context:           contracts.ContextSpec{Files: []string{"file.txt"}},
		Instructions:      "Add patch.txt",
		PolicyProfile:     "workspace-patch",
		ValidationProfile: "git-diff-check",
	}

	m1, dedup1, err := coord.Execute(context.Background(), "alice", req, contracts.RouteACP, ExecOptions{
		CleanupWorktree: true,
		OnEscalation: func(r acp.PermissionRequest) acp.PermissionOutcome {
			return acp.PermissionOutcome{Outcome: "selected", OptionID: "allow_once"}
		},
	})
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if dedup1 || m1.ExecutionStatus != contracts.StatusCompleted || m1.ValidationStatus != contracts.ValidationPassed {
		t.Fatalf("unexpected manifest: dedup=%v %+v", dedup1, m1)
	}
	if m1.ChangePackage == nil || len(m1.ChangePackage.Files) != 1 || m1.ChangePackage.Files[0].Path != "patch.txt" {
		t.Fatalf("expected patch.txt in change package, got %+v", m1.ChangePackage)
	}

	// Duplicate submission must NOT invoke worker a second time
	m2, dedup2, err := coord.Execute(context.Background(), "alice", req, contracts.RouteACP, ExecOptions{CleanupWorktree: true})
	if err != nil {
		t.Fatalf("Dedup Execute failed: %v", err)
	}
	if !dedup2 || calls != 1 || m2.Identity.AttemptID != m1.Identity.AttemptID {
		t.Fatalf("expected deduplication with calls=1, got dedup=%v calls=%d", dedup2, calls)
	}
}

func TestCoordinatorErrorPathsAndUnknown(t *testing.T) {
	t.Parallel()

	st, mgr, sha := setupCoordFixture(t)
	if _, err := New(Config{Workspaces: mgr}); err == nil {
		t.Fatalf("expected error on missing Store")
	}
	if _, err := New(Config{Store: st}); err == nil {
		t.Fatalf("expected error on missing Workspaces")
	}

	// 1. Transport loss yields StatusUnknown
	coordLoss, _ := New(Config{
		Store:      st,
		Workspaces: mgr,
		WorkerFactory: func(ctx context.Context, workDir string) (ACPWorker, error) {
			return &fakeWorker{
				workDir: workDir,
				promptHandler: func(ctx context.Context, sessionID, text string, onUpdate acp.UpdateHandler, onPermission acp.PermissionHandler) (*acp.PromptResult, error) {
					return nil, acp.ErrTransportLost
				},
			}, nil
		},
	})
	mLoss, _, err := coordLoss.Execute(context.Background(), "alice", contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-loss-1",
		ContextID:         "ctx-loss-1",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Review repo",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}, contracts.RouteACP, ExecOptions{CleanupWorktree: true})
	if err != nil || mLoss.ExecutionStatus != contracts.StatusUnknown {
		t.Fatalf("expected StatusUnknown on transport loss, got status=%v err=%v", mLoss.ExecutionStatus, err)
	}

	// 2. Initialize failure yields StatusFailed
	coordInitErr, _ := New(Config{
		Store:      st,
		Workspaces: mgr,
		WorkerFactory: func(ctx context.Context, workDir string) (ACPWorker, error) {
			return &fakeWorker{initErr: errors.New("init boom")}, nil
		},
	})
	mInitErr, _, _ := coordInitErr.Execute(context.Background(), "alice", contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-init-err",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Review",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}, contracts.RouteACP, ExecOptions{CleanupWorktree: true})
	if mInitErr.ExecutionStatus != contracts.StatusFailed {
		t.Fatalf("expected StatusFailed on init err, got %s", mInitErr.ExecutionStatus)
	}

	// 3. Unregistered workspace yields StatusFailed
	mBadWS, _, _ := coordInitErr.Execute(context.Background(), "alice", contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-bad-ws",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "missing-repo"},
		Instructions:      "Review",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}, contracts.RouteACP, ExecOptions{CleanupWorktree: true})
	if mBadWS.ExecutionStatus != contracts.StatusFailed {
		t.Fatalf("expected StatusFailed on missing workspace, got %s", mBadWS.ExecutionStatus)
	}

	// 4. RouteA2A without A2AClient yields StatusFailed
	mNoA2A, _, _ := coordInitErr.Execute(context.Background(), "alice", contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-no-a2a",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Review",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}, contracts.RouteA2A, ExecOptions{})
	if mNoA2A.ExecutionStatus != contracts.StatusFailed {
		t.Fatalf("expected StatusFailed when A2AClient is nil, got %s", mNoA2A.ExecutionStatus)
	}
}

func TestCoordinatorAsyncCancellationAndA2ADispatch(t *testing.T) {
	t.Parallel()

	st, mgr, sha := setupCoordFixture(t)
	started := make(chan struct{})
	fw := &fakeWorker{
		promptHandler: func(ctx context.Context, sessionID, text string, onUpdate acp.UpdateHandler, onPermission acp.PermissionHandler) (*acp.PromptResult, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}

	coord, err := New(Config{
		Store:      st,
		Workspaces: mgr,
		WorkerFactory: func(ctx context.Context, workDir string) (ACPWorker, error) {
			return fw, nil
		},
		A2AClient: &fakeA2ADispatcher{
			manifest: &contracts.ResultManifest{
				SchemaVersion:    contracts.ResultSchemaVersion,
				ExecutionStatus:  contracts.StatusCompleted,
				ValidationStatus: contracts.ValidationNotRun,
				AcceptanceStatus: contracts.AcceptancePending,
				Summary:          "Remote A2A review ok",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	req := contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-cancel-1",
		ContextID:         "ctx-cancel-1",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Long review",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}

	rec, _, err := coord.SubmitAsync(context.Background(), "alice", req, contracts.RouteACP, ExecOptions{CleanupWorktree: true})
	if err != nil {
		t.Fatalf("SubmitAsync failed: %v", err)
	}
	ch, unsub := coord.Subscribe(rec.TaskID)
	defer unsub()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatalf("worker did not start")
	}

	cancelledRec, err := coord.CancelTask("alice", rec.TaskID)
	if err != nil {
		t.Fatalf("CancelTask failed: %v", err)
	}
	if cancelledRec.Status != contracts.StatusCancelled {
		t.Fatalf("expected StatusCancelled, got %s", cancelledRec.Status)
	}
	if !fw.cancelled {
		t.Fatalf("expected fakeWorker.Cancel to be called")
	}

	select {
	case ev := <-ch:
		if ev.TaskID != rec.TaskID {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("expected subscriber to receive event")
	}

	// RouteA2A success
	reqA2A := contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-a2a-1",
		ContextID:         "ctx-a2a-1",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Remote review",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}
	mA2A, _, err := coord.Execute(context.Background(), "alice", reqA2A, contracts.RouteA2A, ExecOptions{})
	if err != nil {
		t.Fatalf("RouteA2A Execute failed: %v", err)
	}
	if mA2A.ExecutionStatus != contracts.StatusCompleted || mA2A.Identity.Route != contracts.RouteA2A {
		t.Fatalf("unexpected A2A manifest: %+v", mA2A)
	}

	// RouteA2A EOF yields StatusUnknown
	coordA2ALoss, _ := New(Config{
		Store:      st,
		Workspaces: mgr,
		A2AClient:  &fakeA2ADispatcher{err: errors.New("unexpected EOF")},
	})
	mA2ALoss, _, _ := coordA2ALoss.Execute(context.Background(), "alice", contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-a2a-eof",
		ContextID:         "ctx-a2a-eof",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Remote review",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}, contracts.RouteA2A, ExecOptions{})
	if mA2ALoss.ExecutionStatus != contracts.StatusUnknown {
		t.Fatalf("expected StatusUnknown on A2A EOF, got %s", mA2ALoss.ExecutionStatus)
	}
}

func TestDefaultACPArgs(t *testing.T) {
	t.Parallel()

	argsOff := DefaultACPArgs(false)
	if len(argsOff) != 3 || argsOff[2] != "--include-default-customizations=false" {
		t.Fatalf("unexpected default ACP args: %v", argsOff)
	}
	argsOn := DefaultACPArgs(true)
	if len(argsOn) != 3 || argsOn[2] != "--include-default-customizations=true" {
		t.Fatalf("unexpected opt-in ACP args: %v", argsOn)
	}
}

func TestCoordinatorSessionContinuationPartialCrashAndRetention(t *testing.T) {
	t.Parallel()

	st, mgr, sha := setupCoordFixture(t)

	// 1. Successful session continuation
	coordResumeOK, _ := New(Config{
		Store:      st,
		Workspaces: mgr,
		WorkerFactory: func(ctx context.Context, workDir string) (ACPWorker, error) {
			return &fakeWorker{workDir: workDir}, nil
		},
	})
	mResumed, _, err := coordResumeOK.Execute(context.Background(), "alice", contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-resume-ok",
		ResumeSessionID:   "prior-sess-99",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Continue review",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}, contracts.RouteACP, ExecOptions{CleanupWorktree: true})
	if err != nil || !mResumed.SessionRestored || mResumed.Identity.AGYSessionID != "prior-sess-99" {
		t.Fatalf("expected session restored=true with prior-sess-99, got %+v err=%v", mResumed, err)
	}

	// 2. Failed session restoration falls back to NewSession and discloses SessionResetReason
	coordResumeFail, _ := New(Config{
		Store:      st,
		Workspaces: mgr,
		WorkerFactory: func(ctx context.Context, workDir string) (ACPWorker, error) {
			return &fakeWorker{workDir: workDir, resumeErr: errors.New("expired session")}, nil
		},
	})
	mReset, _, err := coordResumeFail.Execute(context.Background(), "alice", contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-resume-fail",
		ResumeSessionID:   "missing-sess",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Continue review",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}, contracts.RouteACP, ExecOptions{CleanupWorktree: true})
	if err != nil || mReset.SessionRestored || !strings.Contains(mReset.SessionResetReason, "expired session") {
		t.Fatalf("expected disclosed session reset reason, got %+v err=%v", mReset, err)
	}

	// 3. Crash after partial edit + partial output preserves both and retains worktree under RetentionKeepOnFailure
	coordCrash, _ := New(Config{
		Store:      st,
		Workspaces: mgr,
		WorkerFactory: func(ctx context.Context, workDir string) (ACPWorker, error) {
			return &fakeWorker{
				workDir: workDir,
				promptHandler: func(ctx context.Context, sessionID, text string, onUpdate acp.UpdateHandler, onPermission acp.PermissionHandler) (*acp.PromptResult, error) {
					_ = os.WriteFile(filepath.Join(workDir, "partial.txt"), []byte("wip\n"), 0o644)
					return &acp.PromptResult{Text: "wrote half of file"}, acp.ErrTransportLost
				},
			}, nil
		},
	})
	mCrash, _, err := coordCrash.Execute(context.Background(), "alice", contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-crash-partial",
		Operation:         contracts.OpImplement,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Write partial",
		PolicyProfile:     "workspace-patch",
		ValidationProfile: "none",
		RetentionPolicy:   contracts.RetentionKeepOnFailure,
	}, contracts.RouteACP, ExecOptions{CleanupWorktree: true})
	if err != nil || mCrash.ExecutionStatus != contracts.StatusUnknown {
		t.Fatalf("expected StatusUnknown on crash, got %+v err=%v", mCrash, err)
	}
	if !strings.Contains(mCrash.Summary, "wrote half of file") || mCrash.ChangePackage == nil || len(mCrash.ChangePackage.Files) != 1 {
		t.Fatalf("expected partial text and partial ChangePackage preserved, got %+v", mCrash)
	}
	if _, statErr := os.Stat(mCrash.ChangePackage.WorktreePath); statErr != nil {
		t.Fatalf("expected RetentionKeepOnFailure to preserve worktree %s: %v", mCrash.ChangePackage.WorktreePath, statErr)
	}
	_ = os.RemoveAll(mCrash.ChangePackage.WorktreePath)

	// 4. Output limit exceeded yields StatusFailed
	coordLimit, _ := New(Config{
		Store:      st,
		Workspaces: mgr,
		WorkerFactory: func(ctx context.Context, workDir string) (ACPWorker, error) {
			return &fakeWorker{
				workDir: workDir,
				promptHandler: func(ctx context.Context, sessionID, text string, onUpdate acp.UpdateHandler, onPermission acp.PermissionHandler) (*acp.PromptResult, error) {
					return &acp.PromptResult{Text: "truncated"}, acp.ErrOutputLimitExceeded
				},
			}, nil
		},
	})
	mLimit, _, _ := coordLimit.Execute(context.Background(), "alice", contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-limit",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Stream huge",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
		MaxOutputBytes:    100,
	}, contracts.RouteACP, ExecOptions{CleanupWorktree: true})
	if mLimit.ExecutionStatus != contracts.StatusFailed || !strings.Contains(mLimit.Error, "exceeded") {
		t.Fatalf("expected StatusFailed on output limit, got %+v", mLimit)
	}
}

func TestCoordinatorInteractiveApprovalRoundTrip(t *testing.T) {
	t.Parallel()

	st, mgr, sha := setupCoordFixture(t)
	coord, _ := New(Config{
		Store:      st,
		Workspaces: mgr,
		WorkerFactory: func(ctx context.Context, workDir string) (ACPWorker, error) {
			return &fakeWorker{
				workDir: workDir,
				promptHandler: func(ctx context.Context, sessionID, text string, onUpdate acp.UpdateHandler, onPermission acp.PermissionHandler) (*acp.PromptResult, error) {
					pReq := acp.PermissionRequest{
						SessionID: sessionID,
						Options: []acp.PermissionOption{
							{OptionID: "allow_once", Kind: "allow_once"},
							{OptionID: "reject_once", Kind: "reject_once"},
						},
					}
					pReq.ToolCall.Kind = "terminal"
					pReq.ToolCall.Title = "Run go test"
					out := onPermission(pReq)
					if out.OptionID != "allow_once" {
						return nil, errors.New("expected interactive allow_once")
					}
					return &acp.PromptResult{StopReason: "end_turn", Text: "Approved and ran"}, nil
				},
			}, nil
		},
	})

	rec, _, err := coord.SubmitAsync(context.Background(), "alice", contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-interactive-1",
		ContextID:         "ctx-interactive-1",
		Operation:         contracts.OpImplement,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Run command with approval",
		PolicyProfile:     "workspace-patch",
		ValidationProfile: "none",
	}, contracts.RouteACP, ExecOptions{CleanupWorktree: true, InteractiveApprovals: true})
	if err != nil {
		t.Fatalf("SubmitAsync failed: %v", err)
	}

	ch, unsub := coord.Subscribe(rec.TaskID)
	defer unsub()

	var q *contracts.ApprovalQuestion
	var finalStatus contracts.ExecutionStatus
	deadline := time.After(3 * time.Second)
	for finalStatus == "" {
		select {
		case ev := <-ch:
			if ev.Question != nil && q == nil {
				q = ev.Question
				if _, ansErr := coord.AnswerQuestion("alice", contracts.ApprovalAnswer{
					TaskID:     rec.TaskID,
					AttemptID:  rec.CurrentAttemptID,
					QuestionID: q.QuestionID,
					Sequence:   q.Sequence,
					OptionID:   "allow_once",
					Approved:   true,
				}); ansErr != nil {
					t.Fatalf("AnswerQuestion failed: %v", ansErr)
				}
			}
			if ev.Status.IsTerminal() {
				finalStatus = ev.Status
			}
		case <-deadline:
			t.Fatalf("timed out waiting for interactive completion")
		}
	}
	if finalStatus != contracts.StatusCompleted {
		t.Fatalf("expected StatusCompleted, got %s", finalStatus)
	}
}

func TestCoordinatorOutboundGuardrailsAndSecondWorkerProfile(t *testing.T) {
	t.Parallel()

	st, mgr, sha := setupCoordFixture(t)
	coord, err := New(Config{
		Store:               st,
		Workspaces:          mgr,
		WorkerID:            "opencode",
		MaxDelegationDepth:  2,
		AllowedDestinations: []string{"http://127.0.0.1:8080"},
		WorkerFactory: func(ctx context.Context, workDir string) (ACPWorker, error) {
			return &fakeWorker{workDir: workDir}, nil
		},
		A2AClient: &fakeA2ADispatcher{
			manifest: &contracts.ResultManifest{
				SchemaVersion:    contracts.ResultSchemaVersion,
				ExecutionStatus:  contracts.StatusCompleted,
				ValidationStatus: contracts.ValidationNotRun,
				AcceptanceStatus: contracts.AcceptancePending,
				Summary:          "Allowed A2A target ok",
			},
		},
	})
	if err != nil {
		t.Fatalf("New coordinator failed: %v", err)
	}

	// Exceeding MaxDelegationDepth is rejected
	_, _, err = coord.Execute(context.Background(), "alice", contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-depth-fail",
		DelegationDepth:   3,
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Too deep",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}, contracts.RouteACP, ExecOptions{CleanupWorktree: true})
	if !errors.Is(err, ErrMaxDelegationDepth) {
		t.Fatalf("expected ErrMaxDelegationDepth, got %v", err)
	}

	// Disallowed A2A targetDestination is rejected
	_, _, err = coord.Execute(context.Background(), "alice", contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-dest-fail",
		TargetDestination: "http://evil.example.com",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Bad dest",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}, contracts.RouteA2A, ExecOptions{})
	if !errors.Is(err, ErrDestinationNotAllowed) {
		t.Fatalf("expected ErrDestinationNotAllowed, got %v", err)
	}

	// Allowed destination + valid depth + opencode worker identity recorded
	mOC, _, err := coord.Execute(context.Background(), "alice", contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-oc-ok",
		DelegationDepth:   1,
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Review with OpenCode",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}, contracts.RouteACP, ExecOptions{CleanupWorktree: true})
	if err != nil {
		t.Fatalf("OpenCode worker Execute failed: %v", err)
	}
	if mOC.Identity.WorkerID != "opencode" || mOC.Correlation().WorkerID != "opencode" {
		t.Fatalf("expected workerId opencode in identity & correlation, got %+v", mOC.Identity)
	}
}
