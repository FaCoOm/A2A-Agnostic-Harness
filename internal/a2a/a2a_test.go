package a2a

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/acp"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/coordinator"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/store"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/workspace"
)

type stubACPWorker struct {
	delay time.Duration
}

func (w *stubACPWorker) Initialize(ctx context.Context) (*acp.InitializeResult, error) {
	var r acp.InitializeResult
	r.ProtocolVersion = 1
	r.AgentInfo.Name = "Stub AGY"
	r.AgentInfo.Version = "1.5.10"
	return &r, nil
}
func (w *stubACPWorker) NewSession(ctx context.Context, cwd string) (*acp.NewSessionResult, error) {
	return &acp.NewSessionResult{SessionID: "stub-sess-1"}, nil
}
func (w *stubACPWorker) ResumeSession(ctx context.Context, sessionID, cwd string) (*acp.NewSessionResult, error) {
	return &acp.NewSessionResult{SessionID: sessionID}, nil
}
func (w *stubACPWorker) SetConfigOption(ctx context.Context, sessionID, configID, value string) error {
	return nil
}
func (w *stubACPWorker) SetMaxOutputBytes(limit int64) {}
func (w *stubACPWorker) Prompt(ctx context.Context, sessionID, text string, onUpdate acp.UpdateHandler, onPermission acp.PermissionHandler) (*acp.PromptResult, error) {
	if w.delay > 0 {
		select {
		case <-time.After(w.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &acp.PromptResult{StopReason: "end_turn", Text: "A2A review completed"}, nil
}
func (w *stubACPWorker) Cancel(ctx context.Context, sessionID string) error { return nil }
func (w *stubACPWorker) Close() error                                       { return nil }

func setupTestA2AServer(t *testing.T, delay time.Duration) (*httptest.Server, string) {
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
	_ = os.WriteFile(filepath.Join(repo, "README.md"), []byte("hi\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "base")
	sha := runGit("rev-parse", "HEAD")

	st, _ := store.New("")
	reg := workspace.NewRegistry()
	_ = reg.Register("repo", repo)
	mgr, _ := workspace.NewManager(reg, filepath.Join(t.TempDir(), "wt"))
	coord, _ := coordinator.New(coordinator.Config{
		Store:      st,
		Workspaces: mgr,
		WorkerFactory: func(ctx context.Context, workDir string) (coordinator.ACPWorker, error) {
			return &stubACPWorker{delay: delay}, nil
		},
	})

	srv, err := NewServer(ServerConfig{
		Coordinator:        coord,
		Tokens:             map[string]string{"secret-alice": "alice", "secret-bob": "bob"},
		DefaultWorkspaceID: "repo",
		CleanupWorktrees:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts, sha
}

func TestA2ADiscoveryVersionHeaderAuthAndDelegation(t *testing.T) {
	t.Parallel()

	if _, err := NewServer(ServerConfig{}); err == nil {
		t.Fatalf("expected error when Coordinator is nil")
	}

	ts, sha := setupTestA2AServer(t, 0)
	client := NewClient(ts.URL, "secret-alice", ts.Client())

	// 1. Agent Card Discovery
	card, err := client.Discover(context.Background())
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}
	if card.ProtocolVersion != "1.0" || len(card.Skills) != 2 {
		t.Fatalf("unexpected Agent Card: %+v", card)
	}

	// 2. Missing or legacy 0.3 A2A-Version header must fail with HTTP 400
	badReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/a2a", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"x"}}`))
	badReq.Header.Set("Authorization", "Bearer secret-alice")
	badReq.Header.Set("A2A-Version", "0.3")
	badResp, err := ts.Client().Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for A2A-Version 0.3, got %d", badResp.StatusCode)
	}

	// 3. Missing Bearer token must fail with HTTP 401
	unauthReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/a2a", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"x"}}`))
	unauthReq.Header.Set("A2A-Version", "1.0")
	unauthResp, err := ts.Client().Do(unauthReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without Bearer token, got %d", unauthResp.StatusCode)
	}

	// 4. Unknown RPC method returns HTTP 400
	unknownReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/a2a", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"DoesNotExist","params":{}}`))
	unknownReq.Header.Set("A2A-Version", "1.0")
	unknownReq.Header.Set("Authorization", "Bearer secret-alice")
	unknownResp, err := ts.Client().Do(unknownReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = unknownResp.Body.Close()
	if unknownResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown method, got %d", unknownResp.StatusCode)
	}

	// 5. Text-part fallback SendMessage
	textReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/a2a", bytes.NewBufferString(`{"jsonrpc":"2.0","id":2,"method":"SendMessage","params":{"message":{"role":"user","parts":[{"kind":"text","text":"Summarize repo"}]}}}`))
	textReq.Header.Set("A2A-Version", "1.0")
	textReq.Header.Set("Authorization", "Bearer secret-alice")
	textResp, err := ts.Client().Do(textReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = textResp.Body.Close()
	if textResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for text fallback SendMessage, got %d", textResp.StatusCode)
	}

	// 6. Blocking SendMessage + Delegate + GetTask + Payload Mismatch
	delReq := contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-a2a-1",
		ContextID:         "ctx-a2a-1",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Review via A2A",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}

	manifest, err := client.Delegate(context.Background(), delReq)
	if err != nil {
		t.Fatalf("Delegate failed: %v", err)
	}
	if manifest.ExecutionStatus != contracts.StatusCompleted || manifest.Summary != "A2A review completed" {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}

	// Payload mismatch returns error
	mismatchReq := delReq
	mismatchReq.Instructions = "Different instructions"
	if _, err := client.Delegate(context.Background(), mismatchReq); err == nil {
		t.Fatalf("expected payload mismatch error")
	}

	// Cross-principal GetTask must be rejected
	bobClient := NewClient(ts.URL, "secret-bob", ts.Client())
	if _, err := bobClient.GetTask(context.Background(), manifest.Identity.A2ATaskID); err == nil {
		t.Fatalf("expected bob to be denied access to alice's task")
	}

	// Owner GetTask succeeds
	gotTask, err := client.GetTask(context.Background(), manifest.Identity.A2ATaskID)
	if err != nil || gotTask.Status.State != "completed" {
		t.Fatalf("GetTask failed: task=%+v err=%v", gotTask, err)
	}

	// ExtractManifest error branches
	if _, err := ExtractManifest(nil); err == nil {
		t.Fatalf("expected nil task error")
	}
	if _, err := ExtractManifest(&Task{ID: "t1", Status: TaskStatus{State: "pending"}}); err == nil {
		t.Fatalf("expected missing artifact error")
	}
}

func TestA2AStreamingAndCancellation(t *testing.T) {
	t.Parallel()

	ts, sha := setupTestA2AServer(t, 500*time.Millisecond)
	client := NewClient(ts.URL, "secret-alice", ts.Client())

	delReq := contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-stream-1",
		ContextID:         "ctx-stream-1",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Async stream review",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}

	task, err := client.SendMessage(context.Background(), delReq, false)
	if err != nil {
		t.Fatalf("non-blocking SendMessage failed: %v", err)
	}

	// Open SSE stream
	streamReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/a2a/stream?taskId="+task.ID, nil)
	streamReq.Header.Set("A2A-Version", "1.0")
	streamReq.Header.Set("Authorization", "Bearer secret-alice")
	streamResp, err := ts.Client().Do(streamReq)
	if err != nil {
		t.Fatal(err)
	}
	defer streamResp.Body.Close()

	// Cancel task while streaming
	cancelledTask, err := client.CancelTask(context.Background(), task.ID)
	if err != nil {
		t.Fatalf("CancelTask failed: %v", err)
	}
	if cancelledTask.Status.State != "cancelled" {
		t.Fatalf("expected cancelled state, got %s", cancelledTask.Status.State)
	}

	// Read SSE stream until cancelled event appears
	sc := bufio.NewScanner(streamResp.Body)
	sawCancelled := false
	for sc.Scan() {
		line := sc.Text()
		if strings.Contains(line, `"status":"cancelled"`) {
			sawCancelled = true
			break
		}
	}
	if !sawCancelled {
		t.Fatalf("expected SSE stream to emit cancelled event")
	}
}

func TestA2AServerValidationAndErrorBranches(t *testing.T) {
	t.Parallel()

	ts, _ := setupTestA2AServer(t, 0)

	checkStatus := func(method, path string, headers map[string]string, body string, want int) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, bytes.NewBufferString(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s %s: expected HTTP %d, got %d", method, path, want, resp.StatusCode)
		}
	}

	h := map[string]string{"A2A-Version": "1.0", "Authorization": "Bearer secret-alice"}
	checkStatus(http.MethodPost, "/.well-known/agent-card.json", nil, "", http.StatusMethodNotAllowed)
	checkStatus(http.MethodGet, "/a2a", h, "", http.StatusMethodNotAllowed)
	checkStatus(http.MethodPost, "/a2a", h, `{bad`, http.StatusBadRequest)
	checkStatus(http.MethodPost, "/a2a", h, `{"jsonrpc":"1.0","id":1,"method":"GetTask"}`, http.StatusBadRequest)
	checkStatus(http.MethodPost, "/a2a", h, `{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{}}`, http.StatusBadRequest)
	checkStatus(http.MethodPost, "/a2a", h, `{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"missing"}}`, http.StatusNotFound)
	checkStatus(http.MethodPost, "/a2a", h, `{"jsonrpc":"2.0","id":1,"method":"CancelTask","params":{}}`, http.StatusBadRequest)
	checkStatus(http.MethodPost, "/a2a", h, `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"role":"user","parts":[]}}}`, http.StatusBadRequest)
	checkStatus(http.MethodPost, "/a2a/stream", h, "", http.StatusMethodNotAllowed)
	checkStatus(http.MethodGet, "/a2a/stream", h, "", http.StatusBadRequest)
	checkStatus(http.MethodGet, "/a2a/stream?taskId=missing", h, "", http.StatusNotFound)
}

func TestA2AInteractiveApprovalReplayAndRouteParity(t *testing.T) {
	t.Parallel()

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
	_ = os.WriteFile(filepath.Join(repo, "README.md"), []byte("hi\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "base")
	sha := runGit("rev-parse", "HEAD")

	st, _ := store.New("")
	reg := workspace.NewRegistry()
	_ = reg.Register("repo", repo)
	mgr, _ := workspace.NewManager(reg, filepath.Join(t.TempDir(), "wt"))

	type promptFn func(ctx context.Context, sessionID, text string, onUpdate acp.UpdateHandler, onPermission acp.PermissionHandler) (*acp.PromptResult, error)
	var customPrompt promptFn = func(ctx context.Context, sessionID, text string, onUpdate acp.UpdateHandler, onPermission acp.PermissionHandler) (*acp.PromptResult, error) {
		pReq := acp.PermissionRequest{
			SessionID: sessionID,
			Options: []acp.PermissionOption{
				{OptionID: "allow_once", Kind: "allow_once"},
				{OptionID: "reject_once", Kind: "reject_once"},
			},
		}
		pReq.ToolCall.Kind = "terminal"
		pReq.ToolCall.Title = "Run validation command"
		out := onPermission(pReq)
		if out.OptionID != "allow_once" {
			return nil, errors.New("expected allow_once")
		}
		return &acp.PromptResult{StopReason: "end_turn", Text: "Parity OK"}, nil
	}

	coord, _ := coordinator.New(coordinator.Config{
		Store:      st,
		Workspaces: mgr,
		WorkerFactory: func(ctx context.Context, workDir string) (coordinator.ACPWorker, error) {
			return &customWorker{prompt: customPrompt}, nil
		},
	})
	srv, _ := NewServer(ServerConfig{
		Coordinator:        coord,
		Tokens:             map[string]string{"tok-alice": "alice"},
		DefaultWorkspaceID: "repo",
		CleanupWorktrees:   true,
	})
	ts := httptest.NewServer(srv)
	defer ts.Close()

	client := NewClient(ts.URL, "tok-alice", ts.Client())

	// 1. Submit non-blocking task that escalates to input-required
	reqA2A := contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-parity-a2a",
		ContextID:         "ctx-parity-a2a",
		Operation:         contracts.OpImplement,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Do work needing approval",
		PolicyProfile:     "workspace-patch",
		ValidationProfile: "none",
	}
	task, err := client.SendMessage(context.Background(), reqA2A, false)
	if err != nil {
		t.Fatalf("non-blocking SendMessage failed: %v", err)
	}

	// Poll GetTask until input-required question artifact appears
	var q contracts.ApprovalQuestion
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cur, gErr := client.GetTask(context.Background(), task.ID)
		if gErr == nil && cur.Status.State == string(contracts.StatusInputRequired) && len(cur.Artifacts) > 0 {
			if uErr := json.Unmarshal(cur.Artifacts[0].Parts[0].Data, &q); uErr == nil && q.QuestionID != "" {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if q.QuestionID == "" {
		t.Fatalf("did not observe pending approval-question artifact via GetTask")
	}

	// 2. Answer question via A2A AnswerQuestion
	ans := contracts.ApprovalAnswer{
		TaskID:     task.ID,
		AttemptID:  q.AttemptID,
		QuestionID: q.QuestionID,
		Sequence:   q.Sequence,
		OptionID:   "allow_once",
		Approved:   true,
	}
	if _, err := client.AnswerQuestion(context.Background(), ans); err != nil {
		t.Fatalf("AnswerQuestion failed: %v", err)
	}

	// Replaying the same answer via A2A must fail
	if _, err := client.AnswerQuestion(context.Background(), ans); err == nil {
		t.Fatalf("expected replay AnswerQuestion to fail")
	}

	// Poll until completed and verify ResultManifest parity with direct ACP
	var a2aManifest *contracts.ResultManifest
	for time.Now().Before(deadline) {
		cur, gErr := client.GetTask(context.Background(), task.ID)
		if gErr == nil && cur.Status.State == string(contracts.StatusCompleted) {
			a2aManifest, _ = ExtractManifest(cur)
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if a2aManifest == nil || a2aManifest.ExecutionStatus != contracts.StatusCompleted || a2aManifest.Summary != "Parity OK" {
		t.Fatalf("expected completed A2A manifest with Parity OK, got %+v", a2aManifest)
	}

	// Direct ACP comparison on same instructions
	acpManifest, _, err := coord.Execute(context.Background(), "alice", contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-parity-acp",
		ContextID:         "ctx-parity-acp",
		Operation:         contracts.OpImplement,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Do work needing approval",
		PolicyProfile:     "workspace-patch",
		ValidationProfile: "none",
	}, contracts.RouteACP, coordinator.ExecOptions{
		CleanupWorktree: true,
		OnEscalation: func(r acp.PermissionRequest) acp.PermissionOutcome {
			return acp.PermissionOutcome{Outcome: "selected", OptionID: "allow_once"}
		},
	})
	if err != nil || acpManifest.ExecutionStatus != a2aManifest.ExecutionStatus || acpManifest.Summary != a2aManifest.Summary {
		t.Fatalf("expected route parity between ACP and A2A: acp=%+v a2a=%+v err=%v", acpManifest, a2aManifest, err)
	}
}

type customWorker struct {
	stubACPWorker
	prompt func(ctx context.Context, sessionID, text string, onUpdate acp.UpdateHandler, onPermission acp.PermissionHandler) (*acp.PromptResult, error)
}

func (w *customWorker) Prompt(ctx context.Context, sessionID, text string, onUpdate acp.UpdateHandler, onPermission acp.PermissionHandler) (*acp.PromptResult, error) {
	return w.prompt(ctx, sessionID, text, onUpdate, onPermission)
}
