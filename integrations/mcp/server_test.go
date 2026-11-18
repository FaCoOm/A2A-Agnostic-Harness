package mcp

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
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/acp"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/coordinator"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/store"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/workspace"
)

type stubWorker struct{}

func (w *stubWorker) Initialize(ctx context.Context) (*acp.InitializeResult, error) {
	var r acp.InitializeResult
	r.ProtocolVersion = 1
	r.AgentInfo.Name = "Stub"
	r.AgentInfo.Version = "1.5.10"
	return &r, nil
}
func (w *stubWorker) NewSession(ctx context.Context, cwd string) (*acp.NewSessionResult, error) {
	return &acp.NewSessionResult{SessionID: "mcp-sess-1"}, nil
}
func (w *stubWorker) ResumeSession(ctx context.Context, sessionID, cwd string) (*acp.NewSessionResult, error) {
	return &acp.NewSessionResult{SessionID: sessionID}, nil
}
func (w *stubWorker) SetConfigOption(ctx context.Context, sessionID, configID, value string) error {
	return nil
}
func (w *stubWorker) SetMaxOutputBytes(limit int64) {}
func (w *stubWorker) Prompt(ctx context.Context, sessionID, text string, onUpdate acp.UpdateHandler, onPermission acp.PermissionHandler) (*acp.PromptResult, error) {
	return &acp.PromptResult{StopReason: "end_turn", Text: "MCP_TOOL_OK"}, nil
}
func (w *stubWorker) Cancel(ctx context.Context, sessionID string) error { return nil }
func (w *stubWorker) Close() error                                       { return nil }

func setupMCPFixture(t *testing.T) (*Server, *store.Store, string) {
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
			return &stubWorker{}, nil
		},
	})
	srv, err := NewServer(Config{
		Coordinator:        coord,
		PrincipalID:        "mcp-user",
		DefaultWorkspaceID: "repo",
		CleanupWorktrees:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv, st, sha
}

func TestMCPServeInitializeToolsListAndCalls(t *testing.T) {
	t.Parallel()

	if _, err := NewServer(Config{}); err == nil {
		t.Fatalf("expected error on nil Coordinator")
	}

	srv, st, sha := setupMCPFixture(t)

	// Pre-seed a task with a pending approval question so answer_question & cancel_task can exercise it
	rec, _, err := st.AdmitRequest("mcp-user", contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         "req-pre-1",
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: "repo", BaseCommit: sha},
		Instructions:      "Pending review",
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
	}, contracts.RouteACP)
	if err != nil {
		t.Fatal(err)
	}
	q, err := st.RecordQuestion(rec.TaskID, rec.CurrentAttemptID, "Allow?", "read", []string{"allow_once"})
	if err != nil {
		t.Fatal(err)
	}

	lines := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"delegate_task","arguments":{"requestId":"req-mcp-1","instructions":"Check code","baseCommit":"` + sha + `"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"answer_question","arguments":{"taskId":"` + rec.TaskID + `","attemptId":"` + rec.CurrentAttemptID + `","questionId":"` + q.QuestionID + `","sequence":1,"optionId":"allow_once","approved":true}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"get_task","arguments":{"taskId":"` + rec.TaskID + `"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"cancel_task","arguments":{"taskId":"` + rec.TaskID + `"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"get_artifact","arguments":{"taskId":"` + rec.TaskID + `"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"unknown_tool","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"unknown/method"}`,
		`{invalid json`,
	}

	var out bytes.Buffer
	err = srv.Serve(context.Background(), strings.NewReader(strings.Join(lines, "\n")+"\n"), &out)
	if err != nil {
		t.Fatalf("Serve failed: %v", err)
	}

	outLines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(outLines) != 11 { // 12 input lines minus 1 notification
		t.Fatalf("expected 11 response lines, got %d:\n%s", len(outLines), out.String())
	}

	// Verify tools/list returned all 5 tools
	var listResp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(outLines[2]), &listResp); err != nil || len(listResp.Result.Tools) != 5 {
		t.Fatalf("expected 5 tools in tools/list, got %s (err=%v)", outLines[2], err)
	}

	// Verify delegate_task output contains MCP_TOOL_OK
	if !strings.Contains(outLines[3], "MCP_TOOL_OK") {
		t.Fatalf("expected delegate_task response to contain MCP_TOOL_OK, got %s", outLines[3])
	}
	// Verify answer_question succeeded without isError
	if strings.Contains(outLines[4], `"isError":true`) {
		t.Fatalf("expected answer_question to succeed, got %s", outLines[4])
	}
	// Verify get_artifact after cancel returns summary
	if !strings.Contains(outLines[7], `"executionStatus": "cancelled"`) && !strings.Contains(outLines[7], "cancelled") {
		t.Fatalf("expected get_artifact to include cancelled status, got %s", outLines[7])
	}
}
