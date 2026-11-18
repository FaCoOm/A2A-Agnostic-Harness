// Package acp implements a JSON-RPC 2.0 stdio client for Google Antigravity CLI
// (`agy acp --stdio`), supporting large NDJSON notifications (>130KB), streamed
// updates, policy-mediated permission requests, cancellation, and Windows
// process-tree cleanup.
package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultMaxLineBytes supports large available_commands_update NDJSON lines (>130KB)
	// without hitting Go's default 64KB bufio.Scanner token limit.
	DefaultMaxLineBytes = 16 * 1024 * 1024
	// DefaultMaxOutputBytes bounds streamed prompt text accumulation per turn (2 MiB).
	DefaultMaxOutputBytes = 2 * 1024 * 1024
)

var (
	ErrTransportLost       = errors.New("acp transport closed unexpectedly")
	ErrLineTooLarge        = errors.New("acp message exceeds maximum line size")
	ErrOutputLimitExceeded = errors.New("acp prompt output exceeded configured maximum bytes")
)

// ClientCapabilities declares client capabilities during ACP initialize.
type ClientCapabilities struct {
	FS       *FSCapabilities `json:"fs,omitempty"`
	Terminal bool            `json:"terminal,omitempty"`
}

// FSCapabilities declares filesystem capabilities.
type FSCapabilities struct {
	ReadTextFile  bool `json:"readTextFile,omitempty"`
	WriteTextFile bool `json:"writeTextFile,omitempty"`
}

// ClientInfo identifies the calling harness.
type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// InitializeResult represents the parsed ACP initialize response.
type InitializeResult struct {
	ProtocolVersion   int             `json:"protocolVersion"`
	AgentCapabilities json.RawMessage `json:"agentCapabilities,omitempty"`
	AgentInfo         struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"agentInfo"`
	AuthMethods []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"authMethods,omitempty"`
	Meta json.RawMessage `json:"_meta,omitempty"`
}

// ModelInfo describes a model advertised in session/new.
type ModelInfo struct {
	ModelID string `json:"modelId"`
	Name    string `json:"name"`
}

// ModeInfo describes an execution mode advertised in session/new.
type ModeInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// ConfigOption describes a configurable session option (model, thought_level, mode).
type ConfigOption struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Category     string `json:"category"`
	Type         string `json:"type"`
	CurrentValue string `json:"currentValue"`
}

// NewSessionResult represents the parsed session/new response.
type NewSessionResult struct {
	SessionID string `json:"sessionId"`
	Models    struct {
		AvailableModels []ModelInfo `json:"availableModels"`
		CurrentModelID  string      `json:"currentModelId"`
	} `json:"models"`
	Modes struct {
		CurrentModeID  string     `json:"currentModeId"`
		AvailableModes []ModeInfo `json:"availableModes"`
	} `json:"modes"`
	ConfigOptions []ConfigOption  `json:"configOptions,omitempty"`
	Meta          json.RawMessage `json:"_meta,omitempty"`
}

// ContentBlock represents text or structured content inside a session update.
type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// SessionUpdateBody conveys the payload of a session/update notification.
type SessionUpdateBody struct {
	SessionUpdate string          `json:"sessionUpdate"`
	Title         string          `json:"title,omitempty"`
	Content       *ContentBlock   `json:"content,omitempty"`
	Used          int64           `json:"used,omitempty"`
	Size          int64           `json:"size,omitempty"`
	Raw           json.RawMessage `json:"-"`
}

// SessionUpdate conveys a streamed session/update notification.
type SessionUpdate struct {
	SessionID string            `json:"sessionId"`
	Update    SessionUpdateBody `json:"update"`
}

// PermissionOption represents one selectable choice in session/request_permission.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"` // allow_once | allow_always | reject_once | reject_always
}

// PermissionRequest represents an inbound session/request_permission call from AGY.
type PermissionRequest struct {
	SessionID string `json:"sessionId"`
	ToolCall  struct {
		ToolCallID string `json:"toolCallId,omitempty"`
		Title      string `json:"title,omitempty"`
		Kind       string `json:"kind,omitempty"`
	} `json:"toolCall"`
	Options []PermissionOption `json:"options"`
}

// PermissionOutcome captures the JSON-RPC outcome returned to AGY.
type PermissionOutcome struct {
	Outcome  string `json:"outcome"` // selected | cancelled
	OptionID string `json:"optionId,omitempty"`
}

// PromptResult represents the final response to session/prompt.
type PromptResult struct {
	StopReason string `json:"stopReason"`
	Text       string `json:"-"`
	Usage      *struct {
		InputTokens  int64 `json:"inputTokens"`
		OutputTokens int64 `json:"outputTokens"`
		TotalTokens  int64 `json:"totalTokens"`
	} `json:"usage,omitempty"`
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("acp rpc error %d: %s", e.Code, e.Message)
}

// UpdateHandler receives streamed session/update notifications.
type UpdateHandler func(SessionUpdate)

// PermissionHandler resolves inbound session/request_permission calls.
type PermissionHandler func(PermissionRequest) PermissionOutcome

// Client manages an ACP JSON-RPC 2.0 session over stdio or custom streams.
type Client struct {
	stdin  io.WriteCloser
	stdout io.ReadCloser
	closer io.Closer
	cmd    *exec.Cmd

	maxLineBytes   int
	maxOutputBytes atomic.Int64
	nextID         atomic.Int64

	writeMu sync.Mutex

	pendingMu sync.Mutex
	pending   map[string]chan rpcEnvelope

	handlerMu    sync.RWMutex
	onUpdate     UpdateHandler
	onPermission PermissionHandler

	closedOnce sync.Once
	doneCh     chan struct{}
	readErrMu  sync.RWMutex
	readErr    error
}

// NewProcessClient starts the ACP binary (typically agy acp --stdio) in workDir.
func NewProcessClient(ctx context.Context, binary string, args []string, workDir string) (*Client, error) {
	if binary == "" {
		binary = "agy"
	}
	if len(args) == 0 {
		args = []string{"acp", "--stdio", "--include-default-customizations=false"}
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	// Discard stderr asynchronously to prevent pipe blocking while keeping clean JSON-RPC stdout.
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start acp process %s: %w", binary, err)
	}

	c := newBaseClient(stdin, stdout, nil, cmd)
	go c.readLoop()
	return c, nil
}

// NewStreamClient wraps an arbitrary bidirectional NDJSON stream pair (useful for testing).
func NewStreamClient(stdin io.WriteCloser, stdout io.ReadCloser, closer io.Closer) *Client {
	c := newBaseClient(stdin, stdout, closer, nil)
	go c.readLoop()
	return c
}

func newBaseClient(stdin io.WriteCloser, stdout io.ReadCloser, closer io.Closer, cmd *exec.Cmd) *Client {
	c := &Client{
		stdin:        stdin,
		stdout:       stdout,
		closer:       closer,
		cmd:          cmd,
		maxLineBytes: DefaultMaxLineBytes,
		pending:      make(map[string]chan rpcEnvelope),
		doneCh:       make(chan struct{}),
	}
	c.maxOutputBytes.Store(DefaultMaxOutputBytes)
	return c
}

// SetMaxOutputBytes overrides the per-turn output byte limit (<= 0 disables limit).
func (c *Client) SetMaxOutputBytes(limit int64) {
	c.maxOutputBytes.Store(limit)
}

func (c *Client) readLoop() {
	defer close(c.doneCh)
	reader := bufio.NewReaderSize(c.stdout, 64*1024)

	for {
		line, err := readLineBounded(reader, c.maxLineBytes)
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				c.dispatchMessage(trimmed)
			}
		}
		if err != nil {
			c.readErrMu.Lock()
			if errors.Is(err, io.EOF) {
				c.readErr = ErrTransportLost
			} else {
				c.readErr = fmt.Errorf("%w: %v", ErrTransportLost, err)
			}
			c.readErrMu.Unlock()
			c.failAllPending()
			return
		}
	}
}

func readLineBounded(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf bytes.Buffer
	for {
		chunk, isPrefix, err := r.ReadLine()
		if len(chunk) > 0 {
			if buf.Len()+len(chunk) > maxBytes {
				return nil, ErrLineTooLarge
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

func (c *Client) dispatchMessage(raw []byte) {
	var env rpcEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return
	}

	// Response to an outbound request (has id and no method)
	if len(env.ID) > 0 && env.Method == "" {
		key := string(bytes.TrimSpace(env.ID))
		c.pendingMu.Lock()
		ch, ok := c.pending[key]
		if ok {
			delete(c.pending, key)
		}
		c.pendingMu.Unlock()
		if ok {
			ch <- env
			close(ch)
		}
		return
	}

	// Inbound notification (no id, has method)
	if len(env.ID) == 0 && env.Method == "session/update" {
		var upd SessionUpdate
		if err := json.Unmarshal(env.Params, &upd); err == nil {
			c.handlerMu.RLock()
			fn := c.onUpdate
			c.handlerMu.RUnlock()
			if fn != nil {
				fn(upd)
			}
		}
		return
	}

	// Inbound server -> client request (has id and method)
	if len(env.ID) > 0 && env.Method == "session/request_permission" {
		var req PermissionRequest
		if err := json.Unmarshal(env.Params, &req); err != nil {
			_ = c.sendError(env.ID, -32602, "invalid permission params")
			return
		}
		go func(id json.RawMessage, pReq PermissionRequest) {
			c.handlerMu.RLock()
			fn := c.onPermission
			c.handlerMu.RUnlock()
			outcome := PermissionOutcome{Outcome: "cancelled"}
			if fn != nil {
				outcome = fn(pReq)
			}
			_ = c.sendResult(id, map[string]any{"outcome": outcome})
		}(env.ID, req)
	}
}

func (c *Client) failAllPending() {
	c.pendingMu.Lock()
	for k, ch := range c.pending {
		delete(c.pending, k)
		close(ch)
	}
	c.pendingMu.Unlock()
}

func (c *Client) transportError() error {
	c.readErrMu.RLock()
	err := c.readErr
	c.readErrMu.RUnlock()
	if err != nil {
		return err
	}
	return ErrTransportLost
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	idNum := c.nextID.Add(1)
	idKey := strconv.FormatInt(idNum, 10)
	ch := make(chan rpcEnvelope, 1)

	c.pendingMu.Lock()
	select {
	case <-c.doneCh:
		c.pendingMu.Unlock()
		return c.transportError()
	default:
	}
	c.pending[idKey] = ch
	c.pendingMu.Unlock()

	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      idNum,
		"method":  method,
		"params":  params,
	}
	if err := c.writeJSONLine(req); err != nil {
		c.pendingMu.Lock()
		delete(c.pending, idKey)
		c.pendingMu.Unlock()
		return err
	}

	select {
	case env, ok := <-ch:
		if !ok {
			return c.transportError()
		}
		if env.Error != nil {
			return env.Error
		}
		if out != nil && len(env.Result) > 0 {
			if err := json.Unmarshal(env.Result, out); err != nil {
				return fmt.Errorf("decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.pendingMu.Lock()
		delete(c.pending, idKey)
		c.pendingMu.Unlock()
		return ctx.Err()
	}
}

func (c *Client) notify(method string, params any) error {
	return c.writeJSONLine(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (c *Client) sendResult(id json.RawMessage, result any) error {
	return c.writeJSONLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func (c *Client) sendError(id json.RawMessage, code int, msg string) error {
	return c.writeJSONLine(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   rpcError{Code: code, Message: msg},
	})
}

func (c *Client) writeJSONLine(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal rpc payload: %w", err)
	}
	raw = append(raw, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.stdin.Write(raw); err != nil {
		return fmt.Errorf("%w: %v", ErrTransportLost, err)
	}
	return nil
}

// Initialize runs the ACP protocol handshake.
func (c *Client) Initialize(ctx context.Context) (*InitializeResult, error) {
	params := map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": ClientCapabilities{
			FS: &FSCapabilities{
				ReadTextFile:  true,
				WriteTextFile: true,
			},
			Terminal: true,
		},
		"clientInfo": ClientInfo{
			Name:    "agy-harness",
			Version: "0.1.0",
		},
	}
	var res InitializeResult
	if err := c.call(ctx, "initialize", params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// NewSession opens a new ACP session pinned to cwd.
func (c *Client) NewSession(ctx context.Context, cwd string) (*NewSessionResult, error) {
	params := map[string]any{
		"cwd":        cwd,
		"mcpServers": []any{},
	}
	var res NewSessionResult
	if err := c.call(ctx, "session/new", params, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// ResumeSession attempts to restore an existing ACP session via session/resume
// (falling back to session/load if session/resume is unsupported).
func (c *Client) ResumeSession(ctx context.Context, sessionID, cwd string) (*NewSessionResult, error) {
	if sessionID == "" {
		return nil, errors.New("sessionID is required")
	}
	params := map[string]any{
		"sessionId":  sessionID,
		"cwd":        cwd,
		"mcpServers": []any{},
	}
	var res NewSessionResult
	err := c.call(ctx, "session/resume", params, &res)
	if err != nil {
		var rpcErr *rpcError
		if errors.As(err, &rpcErr) && rpcErr.Code == -32601 {
			err = c.call(ctx, "session/load", params, &res)
		}
	}
	if err != nil {
		return nil, err
	}
	if res.SessionID == "" {
		res.SessionID = sessionID
	}
	return &res, nil
}

// SetConfigOption applies a configuration setting (such as "model" or "mode") on sessionID.
func (c *Client) SetConfigOption(ctx context.Context, sessionID, configID, value string) error {
	params := map[string]any{
		"sessionId": sessionID,
		"configId":  configID,
		"value":     value,
	}
	return c.call(ctx, "session/set_config_option", params, nil)
}

// Prompt sends a turn prompt and streams updates / mediates permissions until completion.
func (c *Client) Prompt(
	ctx context.Context,
	sessionID string,
	text string,
	onUpdate UpdateHandler,
	onPermission PermissionHandler,
) (*PromptResult, error) {
	var textMu sync.Mutex
	var sb strings.Builder
	var limitExceeded atomic.Bool
	var cancelOnce sync.Once

	turnCtx, turnCancel := context.WithCancel(ctx)
	defer turnCancel()

	maxBytes := c.maxOutputBytes.Load()

	c.handlerMu.Lock()
	c.onUpdate = func(u SessionUpdate) {
		if u.Update.SessionUpdate == "agent_message_chunk" && u.Update.Content != nil {
			chunk := u.Update.Content.Text
			textMu.Lock()
			if maxBytes > 0 && int64(sb.Len())+int64(len(chunk)) > maxBytes {
				rem := int(maxBytes) - sb.Len()
				if rem > 0 {
					sb.WriteString(chunk[:rem])
				}
				textMu.Unlock()
				if limitExceeded.CompareAndSwap(false, true) {
					cancelOnce.Do(func() {
						_ = c.Cancel(context.Background(), sessionID)
						turnCancel()
					})
				}
				return
			}
			sb.WriteString(chunk)
			textMu.Unlock()
		}
		if onUpdate != nil {
			onUpdate(u)
		}
	}
	c.onPermission = onPermission
	c.handlerMu.Unlock()

	params := map[string]any{
		"sessionId": sessionID,
		"prompt": []map[string]any{
			{"type": "text", "text": text},
		},
	}

	var res PromptResult
	err := c.call(turnCtx, "session/prompt", params, &res)
	textMu.Lock()
	res.Text = sb.String()
	textMu.Unlock()

	if limitExceeded.Load() {
		return &res, ErrOutputLimitExceeded
	}
	if err != nil {
		return &res, err
	}
	return &res, nil
}

// Cancel sends session/cancel for an active session turn.
func (c *Client) Cancel(ctx context.Context, sessionID string) error {
	return c.notify("session/cancel", map[string]any{
		"sessionId": sessionID,
	})
}

// Close terminates the transport and ensures the full OS process tree exits cleanly.
func (c *Client) Close() error {
	var firstErr error
	c.closedOnce.Do(func() {
		if c.stdin != nil {
			_ = c.stdin.Close()
		}
		if c.cmd != nil && c.cmd.Process != nil {
			// Give the process a brief moment to exit cleanly after stdin close.
			waitDone := make(chan error, 1)
			go func() { waitDone <- c.cmd.Wait() }()
			select {
			case err := <-waitDone:
				if err != nil && !strings.Contains(err.Error(), "exit status") {
					firstErr = err
				}
			case <-time.After(300 * time.Millisecond):
				if runtime.GOOS == "windows" {
					pid := strconv.Itoa(c.cmd.Process.Pid)
					_ = exec.Command("taskkill", "/T", "/F", "/PID", pid).Run()
				}
				_ = c.cmd.Process.Kill()
				<-waitDone
			}
		}
		if c.closer != nil {
			if err := c.closer.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		if c.stdout != nil {
			_ = c.stdout.Close()
		}
		<-c.doneCh
	})
	return firstErr
}

// NewPolicyMediator builds an ACP permission handler enforcing policyProfile boundaries.
func NewPolicyMediator(policyProfile string, fallback PermissionHandler) PermissionHandler {
	return func(req PermissionRequest) PermissionOutcome {
		kind := strings.ToLower(strings.TrimSpace(req.ToolCall.Kind))
		title := strings.ToLower(strings.TrimSpace(req.ToolCall.Title))
		isMutation := isMutationTool(kind, title)

		switch policyProfile {
		case "read-only-review":
			if isMutation {
				return selectOption(req.Options, false)
			}
			return selectOption(req.Options, true)

		case "workspace-patch":
			if isTerminalTool(kind, title) {
				if fallback != nil {
					return fallback(req)
				}
				return selectOption(req.Options, false)
			}
			if isMutation || isReadTool(kind, title) {
				return selectOption(req.Options, true)
			}
			if fallback != nil {
				return fallback(req)
			}
			return selectOption(req.Options, false)

		case "extension-standard":
			if isMutation || isReadTool(kind, title) || isTerminalTool(kind, title) {
				return selectOption(req.Options, true)
			}
			if fallback != nil {
				return fallback(req)
			}
			return selectOption(req.Options, false)

		default:
			if fallback != nil {
				return fallback(req)
			}
			return selectOption(req.Options, false)
		}
	}
}

func selectOption(options []PermissionOption, allow bool) PermissionOutcome {
	targetKinds := []string{"reject_once", "reject_always"}
	if allow {
		targetKinds = []string{"allow_once", "allow_always"}
	}
	for _, want := range targetKinds {
		for _, opt := range options {
			if opt.Kind == want || opt.OptionID == want {
				return PermissionOutcome{Outcome: "selected", OptionID: opt.OptionID}
			}
		}
	}
	if !allow {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	if len(options) > 0 {
		return PermissionOutcome{Outcome: "selected", OptionID: options[0].OptionID}
	}
	return PermissionOutcome{Outcome: "cancelled"}
}

func isReadTool(kind, title string) bool {
	return strings.Contains(kind, "read") || strings.Contains(kind, "search") ||
		strings.Contains(kind, "list") || strings.Contains(title, "read")
}

func isTerminalTool(kind, title string) bool {
	return strings.Contains(kind, "exec") || strings.Contains(kind, "terminal") ||
		strings.Contains(kind, "shell") || strings.Contains(title, "command")
}

func isMutationTool(kind, title string) bool {
	return strings.Contains(kind, "edit") || strings.Contains(kind, "write") ||
		strings.Contains(kind, "delete") || isTerminalTool(kind, title) ||
		strings.Contains(title, "write") || strings.Contains(title, "edit") ||
		strings.Contains(title, "delete")
}
