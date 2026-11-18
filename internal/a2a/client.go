package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
)

// Client talks to an A2A 1.0 server endpoint over HTTP/JSON-RPC 2.0.
type Client struct {
	baseURL    string
	bearer     string
	httpClient *http.Client
	nextID     atomic.Int64
}

// NewClient constructs an A2A 1.0 client targeting baseURL (e.g. http://127.0.0.1:8080).
func NewClient(baseURL, bearerToken string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 60 * time.Second}
	}
	return &Client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		bearer:     bearerToken,
		httpClient: httpClient,
	}
}

// Discover fetches the remote /.well-known/agent-card.json document.
func (c *Client) Discover(ctx context.Context) (*AgentCard, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/.well-known/agent-card.json", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("agent card discovery returned HTTP %d", resp.StatusCode)
	}
	var card AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&card); err != nil {
		return nil, fmt.Errorf("decode agent card: %w", err)
	}
	return &card, nil
}

// SendMessage submits a DelegationRequest wrapped in an A2A DataPart.
func (c *Client) SendMessage(ctx context.Context, delReq contracts.DelegationRequest, blocking bool) (*Task, error) {
	rawReq, err := json.Marshal(delReq)
	if err != nil {
		return nil, err
	}
	params := map[string]any{
		"message": Message{
			Role: "user",
			Parts: []Part{
				{
					Kind: "data",
					Data: rawReq,
				},
			},
		},
		"configuration": map[string]any{
			"blocking": blocking,
		},
	}

	var out struct {
		Task Task `json:"task"`
	}
	if err := c.rpcCall(ctx, "SendMessage", params, &out); err != nil {
		return nil, err
	}
	return &out.Task, nil
}

// GetTask fetches the current A2A task status and artifacts.
func (c *Client) GetTask(ctx context.Context, taskID string) (*Task, error) {
	var out Task
	if err := c.rpcCall(ctx, "GetTask", map[string]any{"id": taskID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CancelTask cancels an active remote A2A task.
func (c *Client) CancelTask(ctx context.Context, taskID string) (*Task, error) {
	var out Task
	if err := c.rpcCall(ctx, "CancelTask", map[string]any{"id": taskID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AnswerQuestion delivers a sequence-bound ApprovalAnswer for a pending input-required task.
func (c *Client) AnswerQuestion(ctx context.Context, ans contracts.ApprovalAnswer) (*Task, error) {
	var out Task
	if err := c.rpcCall(ctx, "AnswerQuestion", ans, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Delegate satisfies coordinator.A2ADispatcher by submitting a blocking SendMessage
// and extracting the ResultManifest from the task's result-manifest artifact.
func (c *Client) Delegate(ctx context.Context, req contracts.DelegationRequest) (*contracts.ResultManifest, error) {
	task, err := c.SendMessage(ctx, req, true)
	if err != nil {
		return nil, err
	}
	return ExtractManifest(task)
}

// ExtractManifest decodes the ResultManifest carried inside task artifacts.
func ExtractManifest(task *Task) (*contracts.ResultManifest, error) {
	if task == nil {
		return nil, errors.New("task is nil")
	}
	for _, art := range task.Artifacts {
		for _, p := range art.Parts {
			if len(p.Data) > 0 {
				var m contracts.ResultManifest
				if err := json.Unmarshal(p.Data, &m); err == nil && m.SchemaVersion == contracts.ResultSchemaVersion {
					return &m, nil
				}
			}
		}
	}
	return nil, fmt.Errorf("task %s (state=%s) has no result-manifest artifact", task.ID, task.Status.State)
}

func (c *Client) rpcCall(ctx context.Context, method string, params any, out any) error {
	id := c.nextID.Add(1)
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/a2a", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderVersion, ProtocolVersion)
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var rpcResp struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rpcResp); err != nil {
		return fmt.Errorf("HTTP %d decode rpc response: %w", resp.StatusCode, err)
	}
	if rpcResp.Error != nil {
		return fmt.Errorf("a2a rpc error %d: %s", rpcResp.Error.Code, rpcResp.Error.Message)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("a2a http error %d", resp.StatusCode)
	}
	if out != nil && len(rpcResp.Result) > 0 {
		if err := json.Unmarshal(rpcResp.Result, out); err != nil {
			return fmt.Errorf("decode %s result: %w", method, err)
		}
	}
	return nil
}
