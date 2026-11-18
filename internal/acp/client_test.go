package acp

import (
	"bufio"
	"context"
	"errors"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

func startMockACPServer(t *testing.T, handler func(line string, write func(any))) *Client {
	t.Helper()
	clientOutR, serverInW := io.Pipe()
	serverOutR, clientInW := io.Pipe()

	go func() {
		defer serverInW.Close()
		sc := bufio.NewScanner(serverOutR)
		sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
		write := func(v any) {
			b, _ := json.Marshal(v)
			_, _ = serverInW.Write(append(b, '\n'))
		}
		for sc.Scan() {
			handler(sc.Text(), write)
		}
	}()

	return NewStreamClient(clientInW, clientOutR, serverOutR)
}

func TestACPClientLargeLineStreamingAndPermissions(t *testing.T) {
	t.Parallel()

	largePad := strings.Repeat("x", 160*1024) // > 130KB to verify buffer limit mitigation
	var observedPermOutcome string
	var gotCancel bool

	client := startMockACPServer(t, func(line string, write func(any)) {
		var req map[string]any
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			return
		}
		method, _ := req["method"].(string)
		switch method {
		case "initialize":
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      req["id"],
				"result": map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": "Mock ACP", "version": "1.5.10"},
				},
			})
		case "session/new":
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      req["id"],
				"result": map[string]any{
					"sessionId": "sess-123",
				},
			})
		case "session/set_config_option":
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      req["id"],
				"result":  map[string]any{},
			})
		case "session/prompt":
			// 1. Emit >160KB available_commands_update notification
			write(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "sess-123",
					"update": map[string]any{
						"sessionUpdate": "available_commands_update",
						"title":         largePad,
					},
				},
			})
			// 2. Request permission for an edit tool
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      "perm-1",
				"method":  "session/request_permission",
				"params": map[string]any{
					"sessionId": "sess-123",
					"toolCall":  map[string]any{"toolCallId": "tc-1", "kind": "edit", "title": "Edit main.go"},
					"options": []map[string]any{
						{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
						{"optionId": "reject_once", "name": "Reject once", "kind": "reject_once"},
					},
				},
			})
		case "session/cancel":
			gotCancel = true
		default:
			if req["id"] == "perm-1" {
				raw, _ := json.Marshal(req["result"])
				observedPermOutcome = string(raw)
				write(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "sess-123",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "Hello AGY"},
						},
					},
				})
				write(map[string]any{
					"jsonrpc": "2.0",
					"id":      4,
					"result":  map[string]any{"stopReason": "end_turn"},
				})
			}
		}
	})
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	initRes, err := client.Initialize(ctx)
	if err != nil || initRes.ProtocolVersion != 1 || initRes.AgentInfo.Version != "1.5.10" {
		t.Fatalf("Initialize failed: %+v, err=%v", initRes, err)
	}

	sessRes, err := client.NewSession(ctx, ".")
	if err != nil || sessRes.SessionID != "sess-123" {
		t.Fatalf("NewSession failed: %+v, err=%v", sessRes, err)
	}

	if err := client.SetConfigOption(ctx, sessRes.SessionID, "model", "gemini-3.8-flash"); err != nil {
		t.Fatalf("SetConfigOption failed: %v", err)
	}

	var updateCount int
	mediator := NewPolicyMediator("read-only-review", nil)
	promptRes, err := client.Prompt(ctx, sessRes.SessionID, "Say hello", func(u SessionUpdate) {
		updateCount++
	}, mediator)
	if err != nil {
		t.Fatalf("Prompt failed: %v", err)
	}
	if promptRes.StopReason != "end_turn" || promptRes.Text != "Hello AGY" {
		t.Fatalf("unexpected promptRes: %+v", promptRes)
	}
	if updateCount < 2 {
		t.Fatalf("expected >= 2 updates (including 160KB line), got %d", updateCount)
	}
	if !strings.Contains(observedPermOutcome, `"reject_once"`) {
		t.Fatalf("expected read-only policy to reject edit with reject_once, got %s", observedPermOutcome)
	}

	if err := client.Cancel(ctx, sessRes.SessionID); err != nil {
		t.Fatalf("Cancel failed: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if !gotCancel {
		t.Fatalf("expected mock server to observe session/cancel")
	}
}

func TestACPTransportErrorAndRPCError(t *testing.T) {
	t.Parallel()

	// Test JSON-RPC error propagation
	errClient := startMockACPServer(t, func(line string, write func(any)) {
		var req map[string]any
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			return
		}
		write(map[string]any{
			"jsonrpc": "2.0",
			"id":      req["id"],
			"error":   map[string]any{"code": -32603, "message": "boom"},
		})
	})
	if _, err := errClient.Initialize(context.Background()); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected rpc error boom, got %v", err)
	}
	_ = errClient.Close()

	// Test broken pipe yields ErrTransportLost
	eofClient := startMockACPServer(t, func(line string, write func(any)) {})
	_ = eofClient.stdout.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := eofClient.Initialize(ctx)
	if !errors.Is(err, ErrTransportLost) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected ErrTransportLost on broken pipe, got %v", err)
	}
	_ = eofClient.Close()

	// Test NewProcessClient failure on missing binary
	if _, err := NewProcessClient(context.Background(), "definitely-nonexistent-agy-binary-xyz", nil, ""); err == nil {
		t.Fatalf("expected error launching missing binary")
	}
}

func TestPolicyMediatorProfiles(t *testing.T) {
	t.Parallel()

	opts := []PermissionOption{
		{OptionID: "allow_once", Kind: "allow_once"},
		{OptionID: "reject_once", Kind: "reject_once"},
	}

	readReq := PermissionRequest{Options: opts}
	readReq.ToolCall.Kind = "read"

	editReq := PermissionRequest{Options: opts}
	editReq.ToolCall.Kind = "edit"

	termReq := PermissionRequest{Options: opts}
	termReq.ToolCall.Kind = "terminal"

	unknownReq := PermissionRequest{Options: opts}
	unknownReq.ToolCall.Kind = "network"

	ro := NewPolicyMediator("read-only-review", nil)
	if ro(readReq).OptionID != "allow_once" || ro(editReq).OptionID != "reject_once" {
		t.Fatalf("read-only-review mediator mismatch")
	}

	fallbackCalled := false
	wp := NewPolicyMediator("workspace-patch", func(r PermissionRequest) PermissionOutcome {
		fallbackCalled = true
		return PermissionOutcome{Outcome: "selected", OptionID: "reject_once"}
	})
	if wp(editReq).OptionID != "allow_once" || wp(readReq).OptionID != "allow_once" {
		t.Fatalf("workspace-patch should allow read and edit")
	}
	if wp(termReq).OptionID != "reject_once" || !fallbackCalled {
		t.Fatalf("workspace-patch should escalate terminal to fallback")
	}

	ext := NewPolicyMediator("extension-standard", nil)
	if ext(termReq).OptionID != "allow_once" || ext(unknownReq).Outcome != "selected" {
		t.Fatalf("extension-standard mismatch")
	}

	def := NewPolicyMediator("unknown-policy", nil)
	if def(editReq).OptionID != "reject_once" {
		t.Fatalf("default mediator should deny without fallback")
	}

	// Empty options fallback to cancelled
	if out := selectOption(nil, false); out.Outcome != "cancelled" {
		t.Fatalf("expected cancelled on deny with empty options, got %+v", out)
	}
	if out := selectOption([]PermissionOption{{OptionID: "custom"}}, true); out.OptionID != "custom" {
		t.Fatalf("expected first option fallback on allow, got %+v", out)
	}
}

func TestACPBoundedReaderAndCancelContext(t *testing.T) {
	t.Parallel()

	// Exceeding maxLineBytes returns ErrLineTooLarge
	r := bufio.NewReader(strings.NewReader(strings.Repeat("a", 64) + "\n"))
	if _, err := readLineBounded(r, 32); !errors.Is(err, ErrLineTooLarge) {
		t.Fatalf("expected ErrLineTooLarge, got %v", err)
	}

	// Context cancellation unblocks pending RPC call and invalid permission params returns RPC error
	var sawInvalidPermErr bool
	c := startMockACPServer(t, func(line string, write func(any)) {
		if strings.Contains(line, `"code":-32602`) {
			sawInvalidPermErr = true
		}
	})
	defer c.Close()

	// Dispatch malformed session/request_permission directly
	c.dispatchMessage([]byte(`{"jsonrpc":"2.0","id":99,"method":"session/request_permission","params":"bad"}`))
	time.Sleep(30 * time.Millisecond)
	if !sawInvalidPermErr {
		t.Fatalf("expected -32602 error response for malformed permission params")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.Initialize(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
}

func TestACPResumeSessionOutputLimitAndProcessClose(t *testing.T) {
	t.Parallel()

	var sawCancel bool
	c := startMockACPServer(t, func(line string, write func(any)) {
		var req map[string]any
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			return
		}
		method, _ := req["method"].(string)
		switch method {
		case "session/resume":
			// Return -32601 to test session/load fallback
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      req["id"],
				"error":   map[string]any{"code": -32601, "message": "method not found"},
			})
		case "session/load":
			write(map[string]any{
				"jsonrpc": "2.0",
				"id":      req["id"],
				"result":  map[string]any{"sessionId": "loaded-sess-1"},
			})
		case "session/prompt":
			write(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": "loaded-sess-1",
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "12345678901234567890"},
					},
				},
			})
		case "session/cancel":
			sawCancel = true
		}
	})
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	resumed, err := c.ResumeSession(ctx, "loaded-sess-1", ".")
	if err != nil || resumed.SessionID != "loaded-sess-1" {
		t.Fatalf("ResumeSession fallback failed: %+v err=%v", resumed, err)
	}

	c.SetMaxOutputBytes(10)
	promptRes, err := c.Prompt(ctx, "loaded-sess-1", "stream lots", nil, nil)
	if !errors.Is(err, ErrOutputLimitExceeded) {
		t.Fatalf("expected ErrOutputLimitExceeded, got %v", err)
	}
	if len(promptRes.Text) != 10 {
		t.Fatalf("expected bounded 10 bytes, got %d (%q)", len(promptRes.Text), promptRes.Text)
	}
	time.Sleep(30 * time.Millisecond)
	if !sawCancel {
		t.Fatalf("expected session/cancel after output limit exceeded")
	}

	// Verify real process spawn + Close() cleanup with benign git command
	procClient, err := NewProcessClient(context.Background(), "git", []string{"--version"}, "")
	if err != nil {
		t.Fatalf("NewProcessClient git --version failed: %v", err)
	}
	_ = procClient.Close()
}
