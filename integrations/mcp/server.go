// Package mcp implements a narrow Model Context Protocol (MCP) JSON-RPC 2.0
// stdio façade exposing the bounded delegation contract tools (`delegate_task`,
// `get_task`, `cancel_task`, `answer_question`, `get_artifact`) to MCP-only callers.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/coordinator"
)

const (
	ProtocolVersion = "2024-11-05"
	maxLineBytes    = 4 * 1024 * 1024
)

// Server exposes Coordinator operations as an MCP stdio JSON-RPC 2.0 tool server.
type Server struct {
	coord              *coordinator.Coordinator
	principalID        string
	defaultWorkspaceID string
	cleanupWorktrees   bool
	writeMu            sync.Mutex
}

// Config configures an MCP façade server.
type Config struct {
	Coordinator        *coordinator.Coordinator
	PrincipalID        string
	DefaultWorkspaceID string
	CleanupWorktrees   bool
}

// NewServer constructs an MCP façade Server backed by cfg.Coordinator.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Coordinator == nil {
		return nil, errors.New("coordinator is required")
	}
	principal := cfg.PrincipalID
	if principal == "" {
		principal = "mcp-caller"
	}
	return &Server{
		coord:              cfg.Coordinator,
		principalID:        principal,
		defaultWorkspaceID: cfg.DefaultWorkspaceID,
		cleanupWorktrees:   cfg.CleanupWorktrees,
	}, nil
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Serve reads NDJSON MCP requests from in and writes JSON-RPC responses to out until EOF or ctx cancellation.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	reader := bufio.NewReaderSize(in, 64*1024)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line, err := readLineBounded(reader, maxLineBytes)
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			s.handleLine(ctx, trimmed, out)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (s *Server) handleLine(ctx context.Context, raw []byte, out io.Writer) {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		_ = s.writeError(out, nil, -32700, "parse error")
		return
	}

	// Notifications have no ID and receive no JSON-RPC response.
	if len(bytes.TrimSpace(req.ID)) == 0 {
		return
	}

	switch req.Method {
	case "initialize":
		_ = s.writeResult(out, req.ID, map[string]any{
			"protocolVersion": ProtocolVersion,
			"capabilities": map[string]any{
				"tools": map[string]any{},
			},
			"serverInfo": map[string]any{
				"name":    "agy-harness-mcp",
				"version": "0.1.0",
			},
		})
	case "ping":
		_ = s.writeResult(out, req.ID, map[string]any{})
	case "tools/list":
		_ = s.writeResult(out, req.ID, map[string]any{"tools": toolDefinitions()})
	case "tools/call":
		s.handleToolCall(ctx, req.ID, req.Params, out)
	default:
		_ = s.writeError(out, req.ID, -32601, fmt.Sprintf("method %q not found", req.Method))
	}
}

type toolCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

func (s *Server) handleToolCall(ctx context.Context, id json.RawMessage, rawParams json.RawMessage, out io.Writer) {
	var params toolCallParams
	if err := json.Unmarshal(rawParams, &params); err != nil || params.Name == "" {
		_ = s.writeError(out, id, -32602, "invalid tools/call params")
		return
	}

	var (
		res any
		err error
	)
	switch params.Name {
	case "delegate_task":
		res, err = s.callDelegateTask(ctx, params.Arguments)
	case "get_task":
		res, err = s.callGetTask(params.Arguments)
	case "cancel_task":
		res, err = s.callCancelTask(params.Arguments)
	case "answer_question":
		res, err = s.callAnswerQuestion(params.Arguments)
	case "get_artifact":
		res, err = s.callGetArtifact(params.Arguments)
	default:
		_ = s.writeError(out, id, -32602, fmt.Sprintf("unknown tool %q", params.Name))
		return
	}

	if err != nil {
		_ = s.writeResult(out, id, map[string]any{
			"isError": true,
			"content": []map[string]any{
				{"type": "text", "text": err.Error()},
			},
		})
		return
	}

	encoded, mErr := json.MarshalIndent(res, "", "  ")
	if mErr != nil {
		_ = s.writeError(out, id, -32603, mErr.Error())
		return
	}
	_ = s.writeResult(out, id, map[string]any{
		"content": []map[string]any{
			{"type": "text", "text": string(encoded)},
		},
	})
}

type delegateTaskArgs struct {
	Route             string `json:"route"`
	RequestID         string `json:"requestId"`
	ContextID         string `json:"contextId"`
	Operation         string `json:"operation"`
	WorkspaceID       string `json:"workspaceId"`
	BaseCommit        string `json:"baseCommit"`
	Instructions      string `json:"instructions"`
	PolicyProfile     string `json:"policyProfile"`
	ValidationProfile string `json:"validationProfile"`
	Model             string `json:"model"`
	WorkerID          string `json:"workerId"`
}

func (s *Server) callDelegateTask(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	var args delegateTaskArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid delegate_task arguments: %w", err)
	}
	route := contracts.Route(strings.TrimSpace(args.Route))
	if route == "" {
		route = contracts.RouteACP
	}
	wsID := args.WorkspaceID
	if wsID == "" {
		wsID = s.defaultWorkspaceID
	}
	op := contracts.Operation(args.Operation)
	if op == "" {
		op = contracts.OpReview
	}
	policy := args.PolicyProfile
	if policy == "" {
		policy = "read-only-review"
	}
	valProfile := args.ValidationProfile
	if valProfile == "" {
		valProfile = "none"
	}

	req := contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         args.RequestID,
		ContextID:         args.ContextID,
		WorkerID:          args.WorkerID,
		Operation:         op,
		Workspace:         contracts.WorkspaceSpec{ID: wsID, BaseCommit: args.BaseCommit},
		Instructions:      args.Instructions,
		Model:             args.Model,
		PolicyProfile:     policy,
		ValidationProfile: valProfile,
		Deliverables:      []string{"summary", "result-manifest"},
	}

	manifest, _, err := s.coord.Execute(ctx, s.principalID, req, route, coordinator.ExecOptions{
		CleanupWorktree: s.cleanupWorktrees,
		DefaultModel:    args.Model,
	})
	return manifest, err
}

func (s *Server) callGetTask(rawArgs json.RawMessage) (any, error) {
	var args struct {
		TaskID string `json:"taskId"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || args.TaskID == "" {
		return nil, errors.New("taskId is required")
	}
	return s.coord.GetTask(s.principalID, args.TaskID)
}

func (s *Server) callCancelTask(rawArgs json.RawMessage) (any, error) {
	var args struct {
		TaskID string `json:"taskId"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || args.TaskID == "" {
		return nil, errors.New("taskId is required")
	}
	return s.coord.CancelTask(s.principalID, args.TaskID)
}

func (s *Server) callAnswerQuestion(rawArgs json.RawMessage) (any, error) {
	var ans contracts.ApprovalAnswer
	if err := json.Unmarshal(rawArgs, &ans); err != nil || ans.TaskID == "" || ans.QuestionID == "" {
		return nil, errors.New("valid ApprovalAnswer (taskId, attemptId, questionId, sequence, optionId) is required")
	}
	return s.coord.AnswerQuestion(s.principalID, ans)
}

func (s *Server) callGetArtifact(rawArgs json.RawMessage) (any, error) {
	var args struct {
		TaskID string `json:"taskId"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || args.TaskID == "" {
		return nil, errors.New("taskId is required")
	}
	rec, err := s.coord.GetTask(s.principalID, args.TaskID)
	if err != nil {
		return nil, err
	}
	if rec.Manifest == nil {
		return nil, fmt.Errorf("task %s has no manifest artifact yet (status=%s)", args.TaskID, rec.Status)
	}
	return map[string]any{
		"taskId":           rec.TaskID,
		"executionStatus":  rec.Manifest.ExecutionStatus,
		"validationStatus": rec.Manifest.ValidationStatus,
		"acceptanceStatus": rec.Manifest.AcceptanceStatus,
		"changePackage":    rec.Manifest.ChangePackage,
		"validationReport": rec.Manifest.ValidationReport,
		"summary":          rec.Manifest.Summary,
	}, nil
}

func (s *Server) writeResult(out io.Writer, id json.RawMessage, result any) error {
	return s.writeJSONLine(out, map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func (s *Server) writeError(out io.Writer, id json.RawMessage, code int, msg string) error {
	return s.writeJSONLine(out, map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": msg,
		},
	})
}

func (s *Server) writeJSONLine(out io.Writer, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = out.Write(raw)
	return err
}

func readLineBounded(r *bufio.Reader, limit int) ([]byte, error) {
	var buf bytes.Buffer
	for {
		chunk, isPrefix, err := r.ReadLine()
		if len(chunk) > 0 {
			if buf.Len()+len(chunk) > limit {
				return nil, errors.New("mcp input line exceeds maximum size")
			}
			buf.Write(chunk)
		}
		if err != nil {
			return buf.Bytes(), err
		}
		if !isPrefix {
			return buf.Bytes(), nil
		}
	}
}

func toolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "delegate_task",
			"description": "Delegate a bounded coding or repository review task to an isolated ACP or A2A worker.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"requestId", "instructions"},
				"properties": map[string]any{
					"route":             map[string]any{"type": "string", "enum": []string{"acp", "a2a"}},
					"requestId":         map[string]any{"type": "string"},
					"contextId":         map[string]any{"type": "string"},
					"operation":         map[string]any{"type": "string", "enum": []string{"review", "implement", "validate"}},
					"workspaceId":       map[string]any{"type": "string"},
					"baseCommit":        map[string]any{"type": "string"},
					"instructions":      map[string]any{"type": "string"},
					"policyProfile":     map[string]any{"type": "string"},
					"validationProfile": map[string]any{"type": "string"},
					"model":             map[string]any{"type": "string"},
					"workerId":          map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "get_task",
			"description": "Retrieve status and result manifest for an owned delegated task.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"taskId"},
				"properties": map[string]any{
					"taskId": map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "cancel_task",
			"description": "Cancel an active delegated task and verify worker stop.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"taskId"},
				"properties": map[string]any{
					"taskId": map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "answer_question",
			"description": "Answer a sequence-bound approval question for a task waiting on input.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"taskId", "attemptId", "questionId", "sequence", "optionId"},
				"properties": map[string]any{
					"taskId":     map[string]any{"type": "string"},
					"attemptId":  map[string]any{"type": "string"},
					"questionId": map[string]any{"type": "string"},
					"sequence":   map[string]any{"type": "integer"},
					"optionId":   map[string]any{"type": "string"},
					"approved":   map[string]any{"type": "boolean"},
				},
			},
		},
		{
			"name":        "get_artifact",
			"description": "Retrieve the ChangePackage patch, validation report, and result status for a completed task.",
			"inputSchema": map[string]any{
				"type":     "object",
				"required": []string{"taskId"},
				"properties": map[string]any{
					"taskId": map[string]any{"type": "string"},
				},
			},
		},
	}
}
