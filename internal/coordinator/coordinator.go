// Package coordinator unifies Direct ACP and AGY-backed A2A 1.0 execution
// under the Common Execution Contract.
package coordinator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/acp"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/artifacts"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/store"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/workspace"
	"github.com/FaCoOm/A2A-Agnostic-Harness/pkg/harnesskit"
)

var (
	ErrMaxDelegationDepth    = errors.New("delegationDepth exceeds configured MaxDelegationDepth")
	ErrDestinationNotAllowed = errors.New("targetDestination is not in AllowedDestinations")
)

// ACPWorker abstracts the ACP client methods required for one delegation attempt.
type ACPWorker interface {
	Initialize(ctx context.Context) (*acp.InitializeResult, error)
	NewSession(ctx context.Context, cwd string) (*acp.NewSessionResult, error)
	ResumeSession(ctx context.Context, sessionID, cwd string) (*acp.NewSessionResult, error)
	SetConfigOption(ctx context.Context, sessionID, configID, value string) error
	SetMaxOutputBytes(limit int64)
	Prompt(ctx context.Context, sessionID, text string, onUpdate acp.UpdateHandler, onPermission acp.PermissionHandler) (*acp.PromptResult, error)
	Cancel(ctx context.Context, sessionID string) error
	Close() error
}

// WorkerFactory creates an ACPWorker bound to workDir.
type WorkerFactory func(ctx context.Context, workDir string) (ACPWorker, error)

// A2ADispatcher dispatches a request to a remote AGY-backed A2A 1.0 endpoint.
type A2ADispatcher interface {
	Delegate(ctx context.Context, req contracts.DelegationRequest) (*contracts.ResultManifest, error)
}

// TaskEvent is emitted to stream subscribers during task execution.
type TaskEvent struct {
	TaskID    string                    `json:"taskId"`
	Status    contracts.ExecutionStatus `json:"status"`
	Chunk     string                    `json:"chunk,omitempty"`
	Question  *contracts.ApprovalQuestion `json:"question,omitempty"`
	Manifest  *contracts.ResultManifest `json:"manifest,omitempty"`
	Timestamp time.Time                 `json:"timestamp"`
}

// ExecOptions customizes a single execution call.
type ExecOptions struct {
	CleanupWorktree      bool
	Retention            contracts.RetentionPolicy
	MaxOutputBytes       int64
	InteractiveApprovals bool
	DefaultModel         string
	OnUpdate             acp.UpdateHandler
	OnEscalation         acp.PermissionHandler
}

// Config configures a Coordinator instance.
type Config struct {
	Store                 *store.Store
	Workspaces            *workspace.Manager
	WorkerFactory         WorkerFactory
	A2AClient             A2ADispatcher
	WorkerID              string
	DefaultModel          string
	IncludeCustomizations bool
	MaxDelegationDepth    int
	AllowedDestinations   []string
}

// Coordinator manages admission, workspace allocation, route dispatch,
// cancellation, and result verification across ACP and A2A routes.
type Coordinator struct {
	store               *store.Store
	workspaces          *workspace.Manager
	workerFactory       WorkerFactory
	a2aClient           A2ADispatcher
	workerProfile       harnesskit.WorkerProfile
	defaultModel        string
	maxDelegationDepth  int
	allowedDestinations map[string]bool

	activeMu sync.Mutex
	active   map[string]activeExecution // taskID -> cancel/session controls

	approvalMu       sync.Mutex
	pendingApprovals map[string]chan contracts.ApprovalAnswer // questionID -> answer channel

	subMu       sync.RWMutex
	subscribers map[string][]chan TaskEvent
}

type activeExecution struct {
	cancel    context.CancelFunc
	worker    ACPWorker
	sessionID string
}

// New creates a Coordinator. If WorkerFactory is nil, the resolved profile factory is used.
func New(cfg Config) (*Coordinator, error) {
	if cfg.Store == nil {
		return nil, errors.New("store is required")
	}
	if cfg.Workspaces == nil {
		return nil, errors.New("workspace manager is required")
	}
	profile, err := harnesskit.ResolveProfile(cfg.WorkerID, cfg.IncludeCustomizations)
	if err != nil {
		return nil, err
	}

	factory := cfg.WorkerFactory
	if factory == nil {
		factory = func(ctx context.Context, workDir string) (ACPWorker, error) {
			return harnesskit.NewACPClientForProfile(ctx, profile, workDir)
		}
	}
	model := cfg.DefaultModel
	if model == "" {
		model = profile.DefaultModel
	}
	maxDepth := cfg.MaxDelegationDepth
	if maxDepth <= 0 {
		maxDepth = 3
	}
	var allowed map[string]bool
	if len(cfg.AllowedDestinations) > 0 {
		allowed = make(map[string]bool, len(cfg.AllowedDestinations))
		for _, d := range cfg.AllowedDestinations {
			allowed[strings.TrimRight(strings.TrimSpace(d), "/")] = true
		}
	}

	return &Coordinator{
		store:               cfg.Store,
		workspaces:          cfg.Workspaces,
		workerFactory:       factory,
		a2aClient:           cfg.A2AClient,
		workerProfile:       profile,
		defaultModel:        model,
		maxDelegationDepth:  maxDepth,
		allowedDestinations: allowed,
		active:              make(map[string]activeExecution),
		pendingApprovals:    make(map[string]chan contracts.ApprovalAnswer),
		subscribers:         make(map[string][]chan TaskEvent),
	}, nil
}

// DefaultACPArgs returns the CLI arguments for launching agy acp --stdio,
// disabling default .agents/ customization scans unless opt-in is true.
func DefaultACPArgs(includeCustomizations bool) []string {
	return harnesskit.AGYProfile(includeCustomizations).Args
}

// DefaultProcessWorkerFactory creates a WorkerFactory launching local agy acp --stdio.
func DefaultProcessWorkerFactory(includeCustomizations bool) WorkerFactory {
	profile := harnesskit.AGYProfile(includeCustomizations)
	return func(ctx context.Context, workDir string) (ACPWorker, error) {
		return harnesskit.NewACPClientForProfile(ctx, profile, workDir)
	}
}

func (c *Coordinator) checkOutboundGuardrails(req contracts.DelegationRequest, route contracts.Route) error {
	if req.DelegationDepth > c.maxDelegationDepth {
		return fmt.Errorf("%w: got %d, max %d", ErrMaxDelegationDepth, req.DelegationDepth, c.maxDelegationDepth)
	}
	if len(c.allowedDestinations) > 0 && (route == contracts.RouteA2A || req.TargetDestination != "") {
		dest := strings.TrimRight(strings.TrimSpace(req.TargetDestination), "/")
		if !c.allowedDestinations[dest] {
			return fmt.Errorf("%w: %q", ErrDestinationNotAllowed, req.TargetDestination)
		}
	}
	return nil
}

// Execute synchronously admits and runs a bounded delegation request on route.
func (c *Coordinator) Execute(ctx context.Context, principalID string, req contracts.DelegationRequest, route contracts.Route, opts ExecOptions) (*contracts.ResultManifest, bool, error) {
	if err := c.checkOutboundGuardrails(req, route); err != nil {
		return nil, false, err
	}
	rec, deduped, err := c.store.AdmitRequest(principalID, req, route)
	if err != nil {
		return nil, false, err
	}
	if deduped {
		if rec.Manifest != nil {
			return rec.Manifest, true, nil
		}
		return &contracts.ResultManifest{
			SchemaVersion: contracts.ResultSchemaVersion,
			Identity: contracts.IdentityRecord{
				PrincipalID:  rec.PrincipalID,
				RequestID:    rec.RequestID,
				AttemptID:    rec.CurrentAttemptID,
				Route:        rec.Route,
				WorkerID:     c.workerIDForRequest(rec.Request),
				WorkspaceID:  rec.Request.Workspace.ID,
				BaseCommit:   rec.Request.Workspace.BaseCommit,
				AGYSessionID: rec.AGYSessionID,
				A2ATaskID:    rec.TaskID,
				A2AContextID: rec.ContextID,
			},
			ExecutionStatus:  rec.Status,
			ValidationStatus: contracts.ValidationNotRun,
			AcceptanceStatus: contracts.AcceptancePending,
			Summary:          "duplicate request mapped to existing task",
			CreatedAt:        rec.UpdatedAt,
		}, true, nil
	}

	manifest := c.runAdmitted(ctx, rec, opts)
	return manifest, false, nil
}

// SubmitAsync admits a request and executes it in a background goroutine.
func (c *Coordinator) SubmitAsync(ctx context.Context, principalID string, req contracts.DelegationRequest, route contracts.Route, opts ExecOptions) (*store.TaskRecord, bool, error) {
	if err := c.checkOutboundGuardrails(req, route); err != nil {
		return nil, false, err
	}
	rec, deduped, err := c.store.AdmitRequest(principalID, req, route)
	if err != nil || deduped {
		return rec, deduped, err
	}

	runCtx, cancel := context.WithCancel(context.Background())
	c.setActiveCancel(rec.TaskID, cancel)

	go func() {
		defer cancel()
		_ = c.runAdmitted(runCtx, rec, opts)
	}()

	return rec, false, nil
}

// GetTask fetches task state authorized for principalID.
func (c *Coordinator) GetTask(principalID, taskID string) (*store.TaskRecord, error) {
	return c.store.GetTask(principalID, taskID)
}

// AnswerQuestion verifies principal ownership, enforces sequence-bound replay protection,
// and delivers the answer to any waiting ACP permission escalation.
func (c *Coordinator) AnswerQuestion(principalID string, ans contracts.ApprovalAnswer) (*store.TaskRecord, error) {
	if _, err := c.store.GetTask(principalID, ans.TaskID); err != nil {
		return nil, err
	}
	if err := c.store.AnswerQuestion(ans); err != nil {
		return nil, err
	}

	c.approvalMu.Lock()
	ch, waiting := c.pendingApprovals[ans.QuestionID]
	if waiting {
		delete(c.pendingApprovals, ans.QuestionID)
	}
	c.approvalMu.Unlock()
	if waiting {
		ch <- ans
		close(ch)
	}

	c.publish(TaskEvent{
		TaskID:    ans.TaskID,
		Status:    contracts.StatusWorking,
		Timestamp: time.Now().UTC(),
	})
	return c.store.GetTask(principalID, ans.TaskID)
}

// ReconcileUnknown explicitly resolves a StatusUnknown task owned by principalID.
func (c *Coordinator) ReconcileUnknown(principalID, taskID string, status contracts.ExecutionStatus, note string) (*store.TaskRecord, error) {
	return c.store.ReconcileUnknown(principalID, taskID, status, note)
}

// SetAcceptance records lead acceptance independently of worker execution and validation.
func (c *Coordinator) SetAcceptance(principalID, taskID string, acc contracts.AcceptanceStatus) (*store.TaskRecord, error) {
	return c.store.SetAcceptance(principalID, taskID, acc)
}

// CancelTask cancels an in-flight execution owned by principalID and verifies worker shutdown.
func (c *Coordinator) CancelTask(principalID, taskID string) (*store.TaskRecord, error) {
	rec, err := c.store.GetTask(principalID, taskID)
	if err != nil {
		return nil, err
	}
	if rec.Status.IsTerminal() {
		return rec, nil
	}

	c.activeMu.Lock()
	execInfo, exists := c.active[taskID]
	c.activeMu.Unlock()

	verified := false
	if exists {
		if execInfo.worker != nil && execInfo.sessionID != "" {
			cancelCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = execInfo.worker.Cancel(cancelCtx, execInfo.sessionID)
			cancel()
		}
		if execInfo.cancel != nil {
			execInfo.cancel()
		}
		if execInfo.worker != nil {
			if closeErr := execInfo.worker.Close(); closeErr == nil {
				verified = true
			}
		} else {
			verified = true
		}
	}

	// Ensure task moves to cancelled if not already finalized by runAdmitted
	manifest := contracts.ResultManifest{
		SchemaVersion: contracts.ResultSchemaVersion,
		Identity: contracts.IdentityRecord{
			PrincipalID:  rec.PrincipalID,
			RequestID:    rec.RequestID,
			AttemptID:    rec.CurrentAttemptID,
			Route:        rec.Route,
			WorkspaceID:  rec.Request.Workspace.ID,
			BaseCommit:   rec.Request.Workspace.BaseCommit,
			AGYSessionID: rec.AGYSessionID,
			A2ATaskID:    rec.TaskID,
			A2AContextID: rec.ContextID,
		},
		ExecutionStatus:      contracts.StatusCancelled,
		ValidationStatus:     contracts.ValidationNotRun,
		AcceptanceStatus:     contracts.AcceptancePending,
		CancellationVerified: verified,
		Summary:              "task cancelled by caller",
		CreatedAt:            time.Now().UTC(),
	}
	_ = c.store.CompleteAttempt(rec.TaskID, rec.CurrentAttemptID, manifest)
	c.publish(TaskEvent{
		TaskID:    rec.TaskID,
		Status:    contracts.StatusCancelled,
		Manifest:  &manifest,
		Timestamp: time.Now().UTC(),
	})

	return c.store.GetTask(principalID, taskID)
}

// Subscribe returns a channel receiving live TaskEvents for taskID and a cleanup func.
func (c *Coordinator) Subscribe(taskID string) (<-chan TaskEvent, func()) {
	ch := make(chan TaskEvent, 32)
	c.subMu.Lock()
	c.subscribers[taskID] = append(c.subscribers[taskID], ch)
	c.subMu.Unlock()

	unsub := func() {
		c.subMu.Lock()
		list := c.subscribers[taskID]
		for i, item := range list {
			if item == ch {
				c.subscribers[taskID] = append(list[:i], list[i+1:]...)
				break
			}
		}
		c.subMu.Unlock()
	}
	return ch, unsub
}

func (c *Coordinator) publish(ev TaskEvent) {
	c.subMu.RLock()
	subs := append([]chan TaskEvent(nil), c.subscribers[ev.TaskID]...)
	c.subMu.RUnlock()
	for _, ch := range subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (c *Coordinator) setActiveCancel(taskID string, cancel context.CancelFunc) {
	c.activeMu.Lock()
	cur := c.active[taskID]
	cur.cancel = cancel
	c.active[taskID] = cur
	c.activeMu.Unlock()
}

func (c *Coordinator) setActiveWorker(taskID string, worker ACPWorker, sessionID string) {
	c.activeMu.Lock()
	cur := c.active[taskID]
	cur.worker = worker
	cur.sessionID = sessionID
	c.active[taskID] = cur
	c.activeMu.Unlock()
}

func (c *Coordinator) clearActive(taskID string) {
	c.activeMu.Lock()
	delete(c.active, taskID)
	c.activeMu.Unlock()
}

func (c *Coordinator) workerIDForRequest(req contracts.DelegationRequest) string {
	if req.WorkerID != "" {
		return req.WorkerID
	}
	if c.workerProfile.ID != "" {
		return c.workerProfile.ID
	}
	return "agy"
}

func (c *Coordinator) runAdmitted(ctx context.Context, rec *store.TaskRecord, opts ExecOptions) *contracts.ResultManifest {
	defer c.clearActive(rec.TaskID)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.setActiveCancel(rec.TaskID, cancel)

	identity := contracts.IdentityRecord{
		PrincipalID:  rec.PrincipalID,
		RequestID:    rec.RequestID,
		AttemptID:    rec.CurrentAttemptID,
		Route:        rec.Route,
		WorkerID:     c.workerIDForRequest(rec.Request),
		WorkspaceID:  rec.Request.Workspace.ID,
		BaseCommit:   rec.Request.Workspace.BaseCommit,
		A2ATaskID:    rec.TaskID,
		A2AContextID: rec.ContextID,
	}

	startedAt := time.Now()
	if rec.Route == contracts.RouteA2A {
		return c.runRemoteA2A(runCtx, rec, identity, startedAt)
	}
	return c.runLocalACP(runCtx, rec, identity, opts, startedAt)
}

func (c *Coordinator) runRemoteA2A(ctx context.Context, rec *store.TaskRecord, identity contracts.IdentityRecord, startedAt time.Time) *contracts.ResultManifest {
	if c.a2aClient == nil {
		m := contracts.ResultManifest{
			SchemaVersion:    contracts.ResultSchemaVersion,
			Identity:         identity,
			ExecutionStatus:  contracts.StatusFailed,
			ValidationStatus: contracts.ValidationNotRun,
			AcceptanceStatus: contracts.AcceptancePending,
			Summary:          "a2a route selected but no A2A client endpoint is configured",
			Error:            "a2a dispatcher is nil",
			CreatedAt:        time.Now().UTC(),
		}
		_ = c.store.CompleteAttempt(rec.TaskID, rec.CurrentAttemptID, m)
		return &m
	}

	_ = c.store.MarkWorking(rec.TaskID, rec.CurrentAttemptID, "")
	c.publish(TaskEvent{TaskID: rec.TaskID, Status: contracts.StatusWorking, Timestamp: time.Now().UTC()})

	remoteManifest, err := c.a2aClient.Delegate(ctx, rec.Request)
	if err != nil {
		execStatus := contracts.StatusFailed
		if errors.Is(err, context.Canceled) {
			execStatus = contracts.StatusCancelled
		} else if strings.Contains(strings.ToLower(err.Error()), "eof") || strings.Contains(strings.ToLower(err.Error()), "connection") {
			execStatus = contracts.StatusUnknown
		}
		m := contracts.ResultManifest{
			SchemaVersion:    contracts.ResultSchemaVersion,
			Identity:         identity,
			ExecutionStatus:  execStatus,
			ValidationStatus: contracts.ValidationNotRun,
			AcceptanceStatus: contracts.AcceptancePending,
			Summary:          fmt.Sprintf("A2A delegation finished with error: %v", err),
			Error:            err.Error(),
			CreatedAt:        time.Now().UTC(),
		}
		_ = c.store.CompleteAttempt(rec.TaskID, rec.CurrentAttemptID, m)
		c.publish(TaskEvent{TaskID: rec.TaskID, Status: execStatus, Manifest: &m, Timestamp: time.Now().UTC()})
		return &m
	}

	merged := *remoteManifest
	merged.Identity.PrincipalID = identity.PrincipalID
	merged.Identity.RequestID = identity.RequestID
	merged.Identity.AttemptID = identity.AttemptID
	merged.Identity.Route = contracts.RouteA2A
	if merged.Identity.A2ATaskID == "" {
		merged.Identity.A2ATaskID = identity.A2ATaskID
	}
	if merged.Identity.A2AContextID == "" {
		merged.Identity.A2AContextID = identity.A2AContextID
	}
	merged.DurationMs = time.Since(startedAt).Milliseconds()
	_ = c.store.CompleteAttempt(rec.TaskID, rec.CurrentAttemptID, merged)
	c.publish(TaskEvent{TaskID: rec.TaskID, Status: merged.ExecutionStatus, Manifest: &merged, Timestamp: time.Now().UTC()})
	return &merged
}

func (c *Coordinator) runLocalACP(ctx context.Context, rec *store.TaskRecord, identity contracts.IdentityRecord, opts ExecOptions, startedAt time.Time) *contracts.ResultManifest {
	writable := rec.Request.Operation == contracts.OpImplement
	alloc, err := c.workspaces.Allocate(ctx, rec.Request.Workspace.ID, rec.ContextID, rec.CurrentAttemptID, rec.Request.Workspace.BaseCommit, writable)
	if err != nil {
		m := contracts.ResultManifest{
			SchemaVersion:    contracts.ResultSchemaVersion,
			Identity:         identity,
			ExecutionStatus:  contracts.StatusFailed,
			ValidationStatus: contracts.ValidationNotRun,
			AcceptanceStatus: contracts.AcceptancePending,
			Summary:          "workspace allocation failed",
			Error:            err.Error(),
			CreatedAt:        time.Now().UTC(),
		}
		_ = c.store.CompleteAttempt(rec.TaskID, rec.CurrentAttemptID, m)
		c.publish(TaskEvent{TaskID: rec.TaskID, Status: contracts.StatusFailed, Manifest: &m, Timestamp: time.Now().UTC()})
		return &m
	}

	retention := rec.Request.RetentionPolicy
	if retention == "" {
		retention = opts.Retention
	}
	cleanupOnExit := opts.CleanupWorktree
	defer func() { _ = alloc.Release(cleanupOnExit) }()

	identity.BaseCommit = alloc.BaseCommit

	worker, err := c.workerFactory(ctx, alloc.WorktreePath)
	if err != nil {
		cleanupOnExit = shouldCleanupWorktree(retention, opts.CleanupWorktree, contracts.StatusFailed, contracts.ValidationNotRun)
		m := contracts.ResultManifest{
			SchemaVersion:    contracts.ResultSchemaVersion,
			Identity:         identity,
			ExecutionStatus:  contracts.StatusFailed,
			ValidationStatus: contracts.ValidationNotRun,
			AcceptanceStatus: contracts.AcceptancePending,
			Summary:          "failed to start ACP worker",
			Error:            err.Error(),
			CreatedAt:        time.Now().UTC(),
		}
		_ = c.store.CompleteAttempt(rec.TaskID, rec.CurrentAttemptID, m)
		c.publish(TaskEvent{TaskID: rec.TaskID, Status: contracts.StatusFailed, Manifest: &m, Timestamp: time.Now().UTC()})
		return &m
	}
	c.setActiveWorker(rec.TaskID, worker, "")
	defer func() { _ = worker.Close() }()

	maxOut := rec.Request.MaxOutputBytes
	if maxOut <= 0 {
		maxOut = opts.MaxOutputBytes
	}
	if maxOut > 0 {
		worker.SetMaxOutputBytes(maxOut)
	}

	initRes, err := worker.Initialize(ctx)
	if err != nil {
		cleanupOnExit = shouldCleanupWorktree(retention, opts.CleanupWorktree, contracts.StatusFailed, contracts.ValidationNotRun)
		return c.finalizeWorkerError(rec, identity, "", "", err, false, false, "", "", nil)
	}

	var (
		sessRes            *acp.NewSessionResult
		sessionRestored    bool
		sessionResetReason string
	)
	if rec.Request.ResumeSessionID != "" {
		resumed, rErr := worker.ResumeSession(ctx, rec.Request.ResumeSessionID, alloc.WorktreePath)
		if rErr == nil {
			sessRes = resumed
			sessionRestored = true
		} else {
			sessionResetReason = fmt.Sprintf("failed to restore session %s: %v", rec.Request.ResumeSessionID, rErr)
		}
	}
	if sessRes == nil {
		sessRes, err = worker.NewSession(ctx, alloc.WorktreePath)
		if err != nil {
			cleanupOnExit = shouldCleanupWorktree(retention, opts.CleanupWorktree, contracts.StatusFailed, contracts.ValidationNotRun)
			return c.finalizeWorkerError(rec, identity, initRes.AgentInfo.Version, "", err, false, sessionRestored, sessionResetReason, "", nil)
		}
	}
	identity.AGYSessionID = sessRes.SessionID
	c.setActiveWorker(rec.TaskID, worker, sessRes.SessionID)

	model := rec.Request.Model
	if model == "" {
		model = opts.DefaultModel
	}
	if model == "" {
		model = c.defaultModel
	}
	if model != "" {
		_ = worker.SetConfigOption(ctx, sessRes.SessionID, "model", model)
	}
	if mode := c.workerProfile.ModeForPolicy(rec.Request.PolicyProfile); mode != "" {
		_ = worker.SetConfigOption(ctx, sessRes.SessionID, "mode", mode)
	}

	if err := c.store.MarkWorking(rec.TaskID, rec.CurrentAttemptID, sessRes.SessionID); err != nil {
		cleanupOnExit = shouldCleanupWorktree(retention, opts.CleanupWorktree, contracts.StatusFailed, contracts.ValidationNotRun)
		return c.finalizeWorkerError(rec, identity, initRes.AgentInfo.Version, model, err, false, sessionRestored, sessionResetReason, "", nil)
	}
	c.publish(TaskEvent{TaskID: rec.TaskID, Status: contracts.StatusWorking, Timestamp: time.Now().UTC()})

	promptText := buildBoundedPrompt(rec.Request, alloc.BaseCommit)
	mediator := c.buildEscalationMediator(ctx, rec, opts)

	promptRes, err := worker.Prompt(ctx, sessRes.SessionID, promptText, func(upd acp.SessionUpdate) {
		if upd.Update.SessionUpdate == "agent_message_chunk" && upd.Update.Content != nil {
			c.publish(TaskEvent{TaskID: rec.TaskID, Status: contracts.StatusWorking, Chunk: upd.Update.Content.Text, Timestamp: time.Now().UTC()})
		}
		if opts.OnUpdate != nil {
			opts.OnUpdate(upd)
		}
	}, mediator)

	if err != nil {
		cancelled := errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
		if cancelled {
			cancelCtx, cfn := context.WithTimeout(context.Background(), 2*time.Second)
			_ = worker.Cancel(cancelCtx, sessRes.SessionID)
			cfn()
		}
		partialText := ""
		if promptRes != nil {
			partialText = strings.TrimSpace(promptRes.Text)
		}
		partialPkg := collectChangesBestEffort(context.Background(), alloc.WorktreePath, alloc.BaseCommit, false)
		errStatus := classifyErrorStatus(err, cancelled)
		cleanupOnExit = shouldCleanupWorktree(retention, opts.CleanupWorktree, errStatus, contracts.ValidationNotRun)
		return c.finalizeWorkerError(rec, identity, initRes.AgentInfo.Version, model, err, cancelled, sessionRestored, sessionResetReason, partialText, partialPkg)
	}

	chgPkg := collectChangesBestEffort(ctx, alloc.WorktreePath, alloc.BaseCommit, rec.Request.Operation == contracts.OpImplement)

	valRep, valStatus, valErr := artifacts.RunValidationProfile(ctx, alloc.WorktreePath, rec.Request.ValidationProfile)
	if valErr != nil {
		valStatus = contracts.ValidationFailed
	}

	if rec.Request.Operation == contracts.OpImplement && chgPkg != nil && strings.TrimSpace(chgPkg.Patch) != "" {
		if applyErr := artifacts.VerifyPatchApplies(ctx, alloc.RepoPath, alloc.BaseCommit, chgPkg.Patch); applyErr != nil {
			valStatus = contracts.ValidationFailed
			if valRep == nil {
				valRep = &contracts.ValidationReport{Profile: rec.Request.ValidationProfile}
			}
			valRep.Checks = append(valRep.Checks, contracts.CheckResult{
				Name:     "patch-applies-to-base",
				Command:  "git apply --check --binary",
				Passed:   false,
				ExitCode: 1,
				Output:   applyErr.Error(),
			})
		}
	}

	cleanupOnExit = shouldCleanupWorktree(retention, opts.CleanupWorktree, contracts.StatusCompleted, valStatus)

	summary := strings.TrimSpace(promptRes.Text)
	if summary == "" {
		summary = fmt.Sprintf("ACP turn ended with stopReason=%s", promptRes.StopReason)
	}

	m := contracts.ResultManifest{
		SchemaVersion:      contracts.ResultSchemaVersion,
		Identity:           identity,
		ExecutionStatus:    contracts.StatusCompleted,
		ValidationStatus:   valStatus,
		AcceptanceStatus:   contracts.AcceptancePending,
		RuntimeVersion:     initRes.AgentInfo.Version,
		Model:              model,
		Summary:            summary,
		SessionRestored:    sessionRestored,
		SessionResetReason: sessionResetReason,
		DurationMs:         time.Since(startedAt).Milliseconds(),
		ChangePackage:      chgPkg,
		ValidationReport:   valRep,
		CreatedAt:          time.Now().UTC(),
	}
	_ = c.store.CompleteAttempt(rec.TaskID, rec.CurrentAttemptID, m)
	c.publish(TaskEvent{TaskID: rec.TaskID, Status: contracts.StatusCompleted, Manifest: &m, Timestamp: time.Now().UTC()})
	return &m
}

func (c *Coordinator) buildEscalationMediator(ctx context.Context, rec *store.TaskRecord, opts ExecOptions) acp.PermissionHandler {
	return acp.NewPolicyMediator(rec.Request.PolicyProfile, func(pReq acp.PermissionRequest) acp.PermissionOutcome {
		var optIDs []string
		for _, o := range pReq.Options {
			optIDs = append(optIDs, o.OptionID)
		}
		q, qErr := c.store.RecordQuestion(rec.TaskID, rec.CurrentAttemptID, pReq.ToolCall.Title, pReq.ToolCall.Kind, optIDs)
		if qErr == nil {
			c.publish(TaskEvent{TaskID: rec.TaskID, Status: contracts.StatusInputRequired, Question: &q, Timestamp: time.Now().UTC()})
		}
		if opts.OnEscalation != nil {
			out := opts.OnEscalation(pReq)
			if qErr == nil && out.Outcome == "selected" {
				_ = c.store.AnswerQuestion(contracts.ApprovalAnswer{
					TaskID:     rec.TaskID,
					AttemptID:  rec.CurrentAttemptID,
					QuestionID: q.QuestionID,
					Sequence:   q.Sequence,
					OptionID:   out.OptionID,
					Approved:   !strings.Contains(out.OptionID, "reject"),
				})
			}
			return out
		}
		if opts.InteractiveApprovals && qErr == nil {
			ch := make(chan contracts.ApprovalAnswer, 1)
			c.approvalMu.Lock()
			c.pendingApprovals[q.QuestionID] = ch
			c.approvalMu.Unlock()

			select {
			case ans, ok := <-ch:
				if ok {
					return acp.PermissionOutcome{Outcome: "selected", OptionID: ans.OptionID}
				}
			case <-ctx.Done():
				c.approvalMu.Lock()
				delete(c.pendingApprovals, q.QuestionID)
				c.approvalMu.Unlock()
			}
		}
		return acp.PermissionOutcome{Outcome: "cancelled"}
	})
}

func (c *Coordinator) finalizeWorkerError(
	rec *store.TaskRecord,
	identity contracts.IdentityRecord,
	runtimeVer, model string,
	err error,
	cancelled bool,
	sessionRestored bool,
	sessionResetReason string,
	partialText string,
	partialPkg *contracts.ChangePackage,
) *contracts.ResultManifest {
	status := classifyErrorStatus(err, cancelled)
	summary := fmt.Sprintf("execution terminated with %s: %v", status, err)
	if partialText != "" {
		summary = fmt.Sprintf("%s\n\n[partial output]:\n%s", summary, partialText)
	}

	m := contracts.ResultManifest{
		SchemaVersion:        contracts.ResultSchemaVersion,
		Identity:             identity,
		ExecutionStatus:      status,
		ValidationStatus:     contracts.ValidationNotRun,
		AcceptanceStatus:     contracts.AcceptancePending,
		RuntimeVersion:       runtimeVer,
		Model:                model,
		Summary:              summary,
		Error:                err.Error(),
		CancellationVerified: cancelled,
		SessionRestored:      sessionRestored,
		SessionResetReason:   sessionResetReason,
		ChangePackage:        partialPkg,
		CreatedAt:            time.Now().UTC(),
	}
	_ = c.store.CompleteAttempt(rec.TaskID, rec.CurrentAttemptID, m)
	c.publish(TaskEvent{TaskID: rec.TaskID, Status: status, Manifest: &m, Timestamp: time.Now().UTC()})
	return &m
}

func classifyErrorStatus(err error, cancelled bool) contracts.ExecutionStatus {
	switch {
	case cancelled:
		return contracts.StatusCancelled
	case errors.Is(err, acp.ErrTransportLost):
		// Per Common Execution Contract: transport loss yields unknown until reconciled, never success.
		return contracts.StatusUnknown
	default:
		return contracts.StatusFailed
	}
}

func collectChangesBestEffort(ctx context.Context, worktreePath, baseCommit string, includeEmpty bool) *contracts.ChangePackage {
	pkg, err := artifacts.CollectChangePackage(ctx, worktreePath, baseCommit)
	if err != nil {
		return nil
	}
	if len(pkg.Files) > 0 || includeEmpty {
		return pkg
	}
	return nil
}

func shouldCleanupWorktree(retention contracts.RetentionPolicy, defaultCleanup bool, execStatus contracts.ExecutionStatus, valStatus contracts.ValidationStatus) bool {
	switch retention {
	case contracts.RetentionKeepUntilAccepted:
		return false
	case contracts.RetentionKeepOnFailure:
		if execStatus != contracts.StatusCompleted || valStatus == contracts.ValidationFailed {
			return false
		}
		return true
	case contracts.RetentionAlwaysClean:
		return true
	default:
		return defaultCleanup
	}
}

func buildBoundedPrompt(req contracts.DelegationRequest, baseCommit string) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Operation: %s\n", req.Operation))
	sb.WriteString(fmt.Sprintf("Workspace ID: %s (baseCommit: %s)\n", req.Workspace.ID, baseCommit))
	sb.WriteString(fmt.Sprintf("Policy Profile: %s\n", req.PolicyProfile))
	if len(req.Context.Files) > 0 {
		sb.WriteString("Target context paths: " + strings.Join(req.Context.Files, ", ") + "\n")
	}
	sb.WriteString("\nInstructions:\n")
	sb.WriteString(req.Instructions)
	return sb.String()
}
