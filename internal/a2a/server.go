// Package a2a implements an AGY-backed A2A 1.0 HTTP/JSON-RPC 2.0 server,
// SSE streaming endpoint, Agent Card discovery, and matching A2A 1.0 client.
package a2a

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/coordinator"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/store"
)

const (
	// ProtocolVersion is the pinned A2A wire version enforced by this server and client.
	ProtocolVersion = "1.0"
	// HeaderVersion is the mandatory request header for A2A 1.0 calls.
	HeaderVersion = "A2A-Version"
)

// AgentCard describes the A2A 1.0 agent metadata served at /.well-known/agent-card.json.
type AgentCard struct {
	Name               string         `json:"name"`
	Description        string         `json:"description"`
	Version            string         `json:"version"`
	ProtocolVersion    string         `json:"protocolVersion"`
	URL                string         `json:"url"`
	Capabilities       map[string]any `json:"capabilities"`
	DefaultInputModes  []string       `json:"defaultInputModes"`
	DefaultOutputModes []string       `json:"defaultOutputModes"`
	Skills             []AgentSkill   `json:"skills"`
}

// AgentSkill advertises a bounded capability on the Agent Card.
type AgentSkill struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags,omitempty"`
}

// Part represents a data or text part in an A2A message or artifact.
type Part struct {
	Kind string          `json:"kind,omitempty"`
	Type string          `json:"type,omitempty"`
	Text string          `json:"text,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

// Message represents an A2A message payload.
type Message struct {
	Role  string `json:"role"`
	Parts []Part `json:"parts"`
}

// Artifact holds a structured output returned by an A2A task.
type Artifact struct {
	ArtifactID string `json:"artifactId"`
	Name       string `json:"name"`
	Parts      []Part `json:"parts"`
}

// TaskStatus conveys the A2A task lifecycle state.
type TaskStatus struct {
	State     string `json:"state"`
	Timestamp string `json:"timestamp,omitempty"`
	Message   string `json:"message,omitempty"`
}

// Task represents the A2A 1.0 task resource.
type Task struct {
	ID        string     `json:"id"`
	ContextID string     `json:"contextId"`
	Status    TaskStatus `json:"status"`
	Artifacts []Artifact `json:"artifacts,omitempty"`
}

// ServerConfig configures the A2A 1.0 HTTP server.
type ServerConfig struct {
	Coordinator        *coordinator.Coordinator
	BaseURL            string
	Tokens             map[string]string // bearer token -> principalID
	DefaultWorkspaceID string
	CleanupWorktrees   bool
}

// Server exposes /.well-known/agent-card.json, POST /a2a, and GET /a2a/stream.
type Server struct {
	coord              *coordinator.Coordinator
	baseURL            string
	tokens             map[string]string
	defaultWorkspaceID string
	cleanupWorktrees   bool
	mux                *http.ServeMux
}

// NewServer constructs an A2A 1.0 http.Handler backed by Coordinator.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Coordinator == nil {
		return nil, errors.New("coordinator is required")
	}
	baseURL := strings.TrimRight(cfg.BaseURL, "/")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:8080"
	}
	tokensCopy := make(map[string]string, len(cfg.Tokens))
	for k, v := range cfg.Tokens {
		tokensCopy[k] = v
	}

	s := &Server{
		coord:              cfg.Coordinator,
		baseURL:            baseURL,
		tokens:             tokensCopy,
		defaultWorkspaceID: cfg.DefaultWorkspaceID,
		cleanupWorktrees:   cfg.CleanupWorktrees,
		mux:                http.NewServeMux(),
	}
	s.mux.HandleFunc("/.well-known/agent-card.json", s.handleAgentCard)
	s.mux.HandleFunc("/a2a", s.withAuthAndVersion(s.handleRPC))
	s.mux.HandleFunc("/a2a/stream", s.withAuthAndVersion(s.handleStream))
	return s, nil
}

// ServeHTTP dispatches HTTP requests to the A2A 1.0 endpoints.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) handleAgentCard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	card := AgentCard{
		Name:            "AGY Agnostic Harness Worker",
		Description:     "Bounded, isolated coding and repository review worker backed by Google Antigravity CLI (ACP).",
		Version:         "0.1.0",
		ProtocolVersion: ProtocolVersion,
		URL:             s.baseURL + "/a2a",
		Capabilities: map[string]any{
			"streaming":              true,
			"pushNotifications":      false,
			"stateTransitionHistory": true,
		},
		DefaultInputModes:  []string{"application/json", "text/plain"},
		DefaultOutputModes: []string{"application/json", "text/plain"},
		Skills: []AgentSkill{
			{
				ID:          "repository-review",
				Name:        "Repository Review",
				Description: "Read-only bounded repository analysis under strict policy isolation.",
				Tags:        []string{"review", "read-only"},
			},
			{
				ID:          "workspace-patch",
				Name:        "Workspace Patch",
				Description: "Isolated Git worktree implementation returning binary-safe patch and validation evidence.",
				Tags:        []string{"implement", "patch", "validation"},
			},
		},
	}
	writeJSON(w, http.StatusOK, card)
}

func (s *Server) withAuthAndVersion(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ver := strings.TrimSpace(r.Header.Get(HeaderVersion))
		if ver != ProtocolVersion {
			writeRPCError(w, http.StatusBadRequest, nil, -32600,
				fmt.Sprintf("unsupported or missing %s header %q: expected %q", HeaderVersion, ver, ProtocolVersion))
			return
		}

		principalID, ok := s.authenticate(r)
		if !ok {
			writeRPCError(w, http.StatusUnauthorized, nil, -32001, "unauthorized: valid Bearer token required")
			return
		}
		next(w, r, principalID)
	}
}

func (s *Server) authenticate(r *http.Request) (string, bool) {
	if len(s.tokens) == 0 {
		return "local-owner", true
	}
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	const prefix = "Bearer "
	if !strings.HasPrefix(authz, prefix) {
		return "", false
	}
	token := strings.TrimSpace(strings.TrimPrefix(authz, prefix))
	for expectedToken, principal := range s.tokens {
		if subtle.ConstantTimeCompare([]byte(token), []byte(expectedToken)) == 1 {
			return principal, true
		}
	}
	return "", false
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func (s *Server) handleRPC(w http.ResponseWriter, r *http.Request, principalID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req rpcRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*1024*1024)).Decode(&req); err != nil {
		writeRPCError(w, http.StatusBadRequest, nil, -32700, "invalid JSON-RPC payload")
		return
	}
	if req.JSONRPC != "2.0" {
		writeRPCError(w, http.StatusBadRequest, req.ID, -32600, "jsonrpc must be '2.0'")
		return
	}

	switch req.Method {
	case "SendMessage":
		s.handleSendMessage(w, r, principalID, req.ID, req.Params)
	case "GetTask":
		s.handleGetTask(w, principalID, req.ID, req.Params)
	case "CancelTask":
		s.handleCancelTask(w, principalID, req.ID, req.Params)
	case "AnswerQuestion":
		s.handleAnswerQuestion(w, principalID, req.ID, req.Params)
	default:
		writeRPCError(w, http.StatusBadRequest, req.ID, -32601, fmt.Sprintf("method %q not found", req.Method))
	}
}

type sendMessageParams struct {
	Message       Message `json:"message"`
	Configuration *struct {
		Blocking *bool `json:"blocking,omitempty"`
	} `json:"configuration,omitempty"`
}

func (s *Server) handleSendMessage(w http.ResponseWriter, r *http.Request, principalID string, id json.RawMessage, rawParams json.RawMessage) {
	var params sendMessageParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		writeRPCError(w, http.StatusBadRequest, id, -32602, "invalid SendMessage params")
		return
	}

	delReq, err := s.extractDelegationRequest(params.Message)
	if err != nil {
		writeRPCError(w, http.StatusBadRequest, id, -32602, err.Error())
		return
	}

	blocking := true
	if params.Configuration != nil && params.Configuration.Blocking != nil {
		blocking = *params.Configuration.Blocking
	}

	opts := coordinator.ExecOptions{CleanupWorktree: s.cleanupWorktrees}
	if !blocking {
		opts.InteractiveApprovals = true
		rec, _, err := s.coord.SubmitAsync(r.Context(), principalID, delReq, contracts.RouteACP, opts)
		if err != nil {
			s.writeCoordinatorError(w, id, err)
			return
		}
		writeRPCResult(w, id, map[string]any{"task": taskFromRecord(rec)})
		return
	}

	manifest, _, err := s.coord.Execute(r.Context(), principalID, delReq, contracts.RouteACP, opts)
	if err != nil {
		s.writeCoordinatorError(w, id, err)
		return
	}
	task := taskFromManifest(manifest)
	writeRPCResult(w, id, map[string]any{"task": task})
}

func (s *Server) extractDelegationRequest(msg Message) (contracts.DelegationRequest, error) {
	var textFallback string
	for _, p := range msg.Parts {
		kind := p.Kind
		if kind == "" {
			kind = p.Type
		}
		if kind == "data" && len(p.Data) > 0 {
			var dr contracts.DelegationRequest
			if err := json.Unmarshal(p.Data, &dr); err != nil {
				return contracts.DelegationRequest{}, fmt.Errorf("invalid DelegationRequest data part: %w", err)
			}
			return dr, nil
		}
		if kind == "text" && strings.TrimSpace(p.Text) != "" {
			textFallback = strings.TrimSpace(p.Text)
		}
	}

	if textFallback != "" && s.defaultWorkspaceID != "" {
		return contracts.DelegationRequest{
			SchemaVersion:     contracts.RequestSchemaVersion,
			RequestID:         fmt.Sprintf("text-%d", time.Now().UnixNano()),
			Operation:         contracts.OpReview,
			Workspace:         contracts.WorkspaceSpec{ID: s.defaultWorkspaceID},
			Instructions:      textFallback,
			PolicyProfile:     "read-only-review",
			ValidationProfile: "none",
		}, nil
	}
	return contracts.DelegationRequest{}, errors.New("SendMessage requires a DelegationRequest DataPart (or TextPart with configured defaultWorkspace)")
}

type taskIDParams struct {
	ID     string `json:"id"`
	TaskID string `json:"taskId"`
}

func (p taskIDParams) resolvedID() string {
	if p.ID != "" {
		return p.ID
	}
	return p.TaskID
}

func (s *Server) handleGetTask(w http.ResponseWriter, principalID string, id json.RawMessage, rawParams json.RawMessage) {
	var p taskIDParams
	if err := json.Unmarshal(rawParams, &p); err != nil || p.resolvedID() == "" {
		writeRPCError(w, http.StatusBadRequest, id, -32602, "task id is required")
		return
	}
	rec, err := s.coord.GetTask(principalID, p.resolvedID())
	if err != nil {
		s.writeCoordinatorError(w, id, err)
		return
	}
	writeRPCResult(w, id, taskFromRecord(rec))
}

func (s *Server) handleCancelTask(w http.ResponseWriter, principalID string, id json.RawMessage, rawParams json.RawMessage) {
	var p taskIDParams
	if err := json.Unmarshal(rawParams, &p); err != nil || p.resolvedID() == "" {
		writeRPCError(w, http.StatusBadRequest, id, -32602, "task id is required")
		return
	}
	rec, err := s.coord.CancelTask(principalID, p.resolvedID())
	if err != nil {
		s.writeCoordinatorError(w, id, err)
		return
	}
	writeRPCResult(w, id, taskFromRecord(rec))
}

func (s *Server) handleAnswerQuestion(w http.ResponseWriter, principalID string, id json.RawMessage, rawParams json.RawMessage) {
	var ans contracts.ApprovalAnswer
	if err := json.Unmarshal(rawParams, &ans); err != nil || ans.TaskID == "" || ans.QuestionID == "" || ans.Sequence <= 0 {
		writeRPCError(w, http.StatusBadRequest, id, -32602, "valid ApprovalAnswer (taskId, attemptId, questionId, sequence) is required")
		return
	}
	rec, err := s.coord.AnswerQuestion(principalID, ans)
	if err != nil {
		s.writeCoordinatorError(w, id, err)
		return
	}
	writeRPCResult(w, id, taskFromRecord(rec))
}

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request, principalID string) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	taskID := strings.TrimSpace(r.URL.Query().Get("taskId"))
	if taskID == "" {
		http.Error(w, "taskId query parameter is required", http.StatusBadRequest)
		return
	}
	rec, err := s.coord.GetTask(principalID, taskID)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, store.ErrNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, store.ErrUnauthorized) {
			status = http.StatusForbidden
		}
		http.Error(w, err.Error(), status)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	ch, unsub := s.coord.Subscribe(taskID)
	defer unsub()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// Emit current snapshot immediately so reconnects observe latest state
	writeSSE(w, "task-update", coordinator.TaskEvent{
		TaskID:    rec.TaskID,
		Status:    rec.Status,
		Manifest:  rec.Manifest,
		Timestamp: rec.UpdatedAt,
	})
	flusher.Flush()
	if rec.Status.IsTerminal() {
		return
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-ch:
			writeSSE(w, "task-update", ev)
			flusher.Flush()
			if ev.Status.IsTerminal() {
				return
			}
		}
	}
}

func (s *Server) writeCoordinatorError(w http.ResponseWriter, id json.RawMessage, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeRPCError(w, http.StatusNotFound, id, -32004, err.Error())
	case errors.Is(err, store.ErrUnauthorized):
		writeRPCError(w, http.StatusForbidden, id, -32003, err.Error())
	case errors.Is(err, store.ErrPayloadMismatch), errors.Is(err, store.ErrRouteConflict),
		errors.Is(err, store.ErrApprovalReplay), errors.Is(err, store.ErrStaleAttempt):
		writeRPCError(w, http.StatusConflict, id, -32602, err.Error())
	default:
		writeRPCError(w, http.StatusBadRequest, id, -32602, err.Error())
	}
}

func taskFromRecord(rec *store.TaskRecord) Task {
	if rec.Manifest != nil {
		return taskFromManifest(rec.Manifest)
	}
	var artifacts []Artifact
	for _, q := range rec.Questions {
		if !q.Answered {
			rawQ, _ := json.Marshal(q)
			artifacts = append(artifacts, Artifact{
				ArtifactID: "question-" + q.QuestionID,
				Name:       "approval-question",
				Parts:      []Part{{Kind: "data", Data: rawQ}},
			})
		}
	}
	return Task{
		ID:        rec.TaskID,
		ContextID: rec.ContextID,
		Status: TaskStatus{
			State:     string(rec.Status),
			Timestamp: rec.UpdatedAt.Format(time.RFC3339),
		},
		Artifacts: artifacts,
	}
}

func taskFromManifest(m *contracts.ResultManifest) Task {
	raw, _ := json.Marshal(m)
	return Task{
		ID:        m.Identity.A2ATaskID,
		ContextID: m.Identity.A2AContextID,
		Status: TaskStatus{
			State:     string(m.ExecutionStatus),
			Timestamp: m.CreatedAt.Format(time.RFC3339),
			Message:   m.Summary,
		},
		Artifacts: []Artifact{
			{
				ArtifactID: "manifest-" + m.Identity.AttemptID,
				Name:       "result-manifest",
				Parts: []Part{
					{
						Kind: "data",
						Data: raw,
					},
				},
			},
		},
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeRPCResult(w http.ResponseWriter, id json.RawMessage, result any) {
	writeJSON(w, http.StatusOK, map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func writeRPCError(w http.ResponseWriter, status int, id json.RawMessage, code int, msg string) {
	writeJSON(w, status, map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": msg,
		},
	})
}

func writeSSE(w http.ResponseWriter, event string, payload any) {
	raw, _ := json.Marshal(payload)
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, string(raw))
}
