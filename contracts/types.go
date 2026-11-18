// Package contracts defines the immutable application-level schemas,
// identity separation records, validation, and canonical hashing for
// the AGY dual-route (ACP / A2A) delegation harness.
package contracts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	// RequestSchemaVersion is the current supported delegation request schema.
	RequestSchemaVersion = "development.delegation.v1"
	// ResultSchemaVersion is the current supported result manifest schema.
	ResultSchemaVersion = "development.result.v1"
)

// Route identifies the caller-selected delegation transport.
type Route string

const (
	RouteACP Route = "acp"
	RouteA2A Route = "a2a"
)

// IsValid reports whether r is a supported delegation route.
func (r Route) IsValid() bool {
	return r == RouteACP || r == RouteA2A
}

// Operation identifies the bounded type of delegated task.
type Operation string

const (
	OpReview    Operation = "review"
	OpImplement Operation = "implement"
	OpValidate  Operation = "validate"
)

// ExecutionStatus tracks worker execution independently of validation and acceptance.
type ExecutionStatus string

const (
	StatusPending       ExecutionStatus = "pending"
	StatusWorking       ExecutionStatus = "working"
	StatusInputRequired ExecutionStatus = "input-required"
	StatusCompleted     ExecutionStatus = "completed"
	StatusFailed        ExecutionStatus = "failed"
	StatusCancelled     ExecutionStatus = "cancelled"
	StatusUnknown       ExecutionStatus = "unknown"
)

// IsTerminal reports whether the execution status cannot receive further normal completions.
// StatusUnknown is non-terminal until explicitly reconciled.
func (s ExecutionStatus) IsTerminal() bool {
	return s == StatusCompleted || s == StatusFailed || s == StatusCancelled
}

// ValidationStatus tracks objective checks independently of worker execution.
type ValidationStatus string

const (
	ValidationNotRun ValidationStatus = "not-run"
	ValidationPassed ValidationStatus = "passed"
	ValidationFailed ValidationStatus = "failed"
)

// AcceptanceStatus tracks lead harness acceptance independently of worker/validation status.
type AcceptanceStatus string

const (
	AcceptancePending  AcceptanceStatus = "pending"
	AcceptanceAccepted AcceptanceStatus = "accepted"
	AcceptanceRejected AcceptanceStatus = "rejected"
)

// IsValid reports whether a is a recognized lead acceptance status.
func (a AcceptanceStatus) IsValid() bool {
	return a == AcceptancePending || a == AcceptanceAccepted || a == AcceptanceRejected
}

// RetentionPolicy governs whether an isolated execution worktree is deleted or preserved.
type RetentionPolicy string

const (
	RetentionAlwaysClean        RetentionPolicy = "always-clean"
	RetentionKeepOnFailure      RetentionPolicy = "keep-on-failure"
	RetentionKeepUntilAccepted  RetentionPolicy = "keep-until-accepted"
)

// IsValid reports whether p is an empty or recognized retention policy.
func (p RetentionPolicy) IsValid() bool {
	return p == "" || p == RetentionAlwaysClean || p == RetentionKeepOnFailure || p == RetentionKeepUntilAccepted
}

// IdentityRecord keeps all protocol, session, request, attempt, and workspace identifiers distinct.
type IdentityRecord struct {
	PrincipalID  string `json:"principalId"`
	RequestID    string `json:"requestId"`
	AttemptID    string `json:"attemptId"`
	Route        Route  `json:"route"`
	WorkerID     string `json:"workerId,omitempty"`
	WorkspaceID  string `json:"workspaceId"`
	BaseCommit   string `json:"baseCommit,omitempty"`
	AGYSessionID string `json:"agySessionId,omitempty"`
	A2ATaskID    string `json:"a2aTaskId,omitempty"`
	A2AContextID string `json:"a2aContextId,omitempty"`
}

// WorkspaceSpec resolves an authorized project from the server-controlled registry.
type WorkspaceSpec struct {
	ID         string `json:"id"`
	BaseCommit string `json:"baseCommit,omitempty"`
}

// ContextSpec carries bounded file references and prior artifact IDs.
type ContextSpec struct {
	Files            []string `json:"files,omitempty"`
	PriorArtifactIDs []string `json:"priorArtifactIds,omitempty"`
}

// DelegationRequest represents a bounded assignment under development.delegation.v1.
type DelegationRequest struct {
	SchemaVersion     string          `json:"schemaVersion"`
	RequestID         string          `json:"requestId"`
	ContextID         string          `json:"contextId,omitempty"`
	LinkedFromTaskID  string          `json:"linkedFromTaskId,omitempty"`
	ResumeSessionID   string          `json:"resumeSessionId,omitempty"`
	WorkerID          string          `json:"workerId,omitempty"`
	DelegationDepth   int             `json:"delegationDepth,omitempty"`
	TargetDestination string          `json:"targetDestination,omitempty"`
	Operation         Operation       `json:"operation"`
	Workspace         WorkspaceSpec   `json:"workspace"`
	Instructions      string          `json:"instructions"`
	Context           ContextSpec     `json:"context,omitempty"`
	Model             string          `json:"model,omitempty"`
	PolicyProfile     string          `json:"policyProfile"`
	ValidationProfile string          `json:"validationProfile"`
	RetentionPolicy   RetentionPolicy `json:"retentionPolicy,omitempty"`
	MaxOutputBytes    int64           `json:"maxOutputBytes,omitempty"`
	Deliverables      []string        `json:"deliverables,omitempty"`
}

// ApprovalQuestion binds a runtime permission prompt to an exact task, attempt, and sequence number.
type ApprovalQuestion struct {
	TaskID     string    `json:"taskId"`
	AttemptID  string    `json:"attemptId"`
	QuestionID string    `json:"questionId"`
	Sequence   int64     `json:"sequence"`
	Prompt     string    `json:"prompt"`
	ToolKind   string    `json:"toolKind,omitempty"`
	Options    []string  `json:"options,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	Answered   bool      `json:"answered"`
}

// ApprovalAnswer carries a request-bound decision referencing exact task, attempt, question, and sequence.
type ApprovalAnswer struct {
	TaskID     string `json:"taskId"`
	AttemptID  string `json:"attemptId"`
	QuestionID string `json:"questionId"`
	Sequence   int64  `json:"sequence"`
	OptionID   string `json:"optionId"`
	Approved   bool   `json:"approved"`
}

// FileChange records metadata for a single file modified, added, deleted, or renamed in a worktree.
type FileChange struct {
	Path      string `json:"path"`
	Action    string `json:"action"` // added | modified | deleted | renamed
	Binary    bool   `json:"binary,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	SizeBytes int64  `json:"sizeBytes,omitempty"`
}

// ChangePackage contains the reviewable patch and file inventory against BaseCommit.
type ChangePackage struct {
	BaseCommit   string       `json:"baseCommit"`
	WorktreePath string       `json:"worktreePath,omitempty"`
	Patch        string       `json:"patch,omitempty"`
	Files        []FileChange `json:"files,omitempty"`
}

// CheckResult records the observed outcome of a single pre-approved validation command.
type CheckResult struct {
	Name       string `json:"name"`
	Command    string `json:"command,omitempty"`
	Passed     bool   `json:"passed"`
	ExitCode   int    `json:"exitCode"`
	Output     string `json:"output,omitempty"`
	DurationMs int64  `json:"durationMs"`
}

// ValidationReport records observed check results and explicitly lists skipped/unrun checks.
type ValidationReport struct {
	Profile      string        `json:"profile"`
	Checks       []CheckResult `json:"checks,omitempty"`
	ChecksNotRun []string      `json:"checksNotRun,omitempty"`
}

// ResultManifest is the authoritative output of a delegation attempt.
type ResultManifest struct {
	SchemaVersion        string            `json:"schemaVersion"`
	Identity             IdentityRecord    `json:"identity"`
	ExecutionStatus      ExecutionStatus   `json:"executionStatus"`
	ValidationStatus     ValidationStatus  `json:"validationStatus"`
	AcceptanceStatus     AcceptanceStatus  `json:"acceptanceStatus"`
	RuntimeVersion       string            `json:"runtimeVersion,omitempty"`
	Model                string            `json:"model,omitempty"`
	Summary              string            `json:"summary"`
	Error                string            `json:"error,omitempty"`
	CancellationVerified bool              `json:"cancellationVerified,omitempty"`
	SessionRestored      bool              `json:"sessionRestored,omitempty"`
	SessionResetReason   string            `json:"sessionResetReason,omitempty"`
	DurationMs           int64             `json:"durationMs,omitempty"`
	ChangePackage        *ChangePackage    `json:"changePackage,omitempty"`
	ValidationReport     *ValidationReport `json:"validationReport,omitempty"`
	CreatedAt            time.Time         `json:"createdAt"`
}

// CorrelationRecord captures non-sensitive observability identifiers and outcomes
// connecting principal, request, task, context, attempt, worker, workspace, and session.
type CorrelationRecord struct {
	PrincipalID      string           `json:"principalId"`
	RequestID        string           `json:"requestId"`
	A2ATaskID        string           `json:"a2aTaskId,omitempty"`
	A2AContextID     string           `json:"a2aContextId,omitempty"`
	AttemptID        string           `json:"attemptId"`
	Route            Route            `json:"route"`
	WorkerID         string           `json:"workerId,omitempty"`
	WorkspaceID      string           `json:"workspaceId"`
	BaseCommit       string           `json:"baseCommit,omitempty"`
	AGYSessionID     string           `json:"agySessionId,omitempty"`
	ExecutionStatus  ExecutionStatus  `json:"executionStatus"`
	ValidationStatus ValidationStatus `json:"validationStatus"`
	AcceptanceStatus AcceptanceStatus `json:"acceptanceStatus"`
	DurationMs       int64            `json:"durationMs,omitempty"`
}

// Correlation returns the non-sensitive operational correlation record for m.
func (m ResultManifest) Correlation() CorrelationRecord {
	return CorrelationRecord{
		PrincipalID:      m.Identity.PrincipalID,
		RequestID:        m.Identity.RequestID,
		A2ATaskID:        m.Identity.A2ATaskID,
		A2AContextID:     m.Identity.A2AContextID,
		AttemptID:        m.Identity.AttemptID,
		Route:            m.Identity.Route,
		WorkerID:         m.Identity.WorkerID,
		WorkspaceID:      m.Identity.WorkspaceID,
		BaseCommit:       m.Identity.BaseCommit,
		AGYSessionID:     m.Identity.AGYSessionID,
		ExecutionStatus:  m.ExecutionStatus,
		ValidationStatus: m.ValidationStatus,
		AcceptanceStatus: m.AcceptanceStatus,
		DurationMs:       m.DurationMs,
	}
}

var (
	safeIDRegex   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	modelIDRegex  = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,256}$`)
	hexCommitRe   = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)
	allowedPolicy = map[string]bool{
		"read-only-review":   true,
		"workspace-patch":    true,
		"extension-standard": true,
	}
	allowedValidation = map[string]bool{
		"none":               true,
		"git-diff-check":     true,
		"go-test":            true,
		"extension-standard": true,
	}
	allowedDeliverables = map[string]bool{
		"summary":           true,
		"patch":             true,
		"validation-report": true,
		"result-manifest":   true,
	}
)

// ValidateRequest enforces strict schema, boundary, and path safety checks on req.
func ValidateRequest(req DelegationRequest) error {
	if req.SchemaVersion != RequestSchemaVersion {
		return fmt.Errorf("unsupported schemaVersion %q: expected %q", req.SchemaVersion, RequestSchemaVersion)
	}
	if !safeIDRegex.MatchString(req.RequestID) {
		return fmt.Errorf("invalid requestId %q", req.RequestID)
	}
	if req.ContextID != "" && !safeIDRegex.MatchString(req.ContextID) {
		return fmt.Errorf("invalid contextId %q", req.ContextID)
	}
	if req.Operation != OpReview && req.Operation != OpImplement && req.Operation != OpValidate {
		return fmt.Errorf("invalid operation %q", req.Operation)
	}
	if !safeIDRegex.MatchString(req.Workspace.ID) || strings.Contains(req.Workspace.ID, "..") {
		return fmt.Errorf("invalid workspace.id %q", req.Workspace.ID)
	}
	if req.Workspace.BaseCommit != "" && !hexCommitRe.MatchString(req.Workspace.BaseCommit) {
		return fmt.Errorf("invalid workspace.baseCommit %q", req.Workspace.BaseCommit)
	}
	if strings.TrimSpace(req.Instructions) == "" {
		return errors.New("instructions must not be empty")
	}
	if !allowedPolicy[req.PolicyProfile] {
		return fmt.Errorf("unsupported policyProfile %q", req.PolicyProfile)
	}
	if !allowedValidation[req.ValidationProfile] {
		return fmt.Errorf("unsupported validationProfile %q", req.ValidationProfile)
	}
	if req.Operation == OpImplement && req.PolicyProfile == "read-only-review" {
		return errors.New("operation 'implement' cannot run under 'read-only-review' policyProfile")
	}
	for _, f := range req.Context.Files {
		if err := validateRelativePath(f); err != nil {
			return fmt.Errorf("invalid context.files entry %q: %w", f, err)
		}
	}
	for _, d := range req.Deliverables {
		if !allowedDeliverables[d] {
			return fmt.Errorf("unsupported deliverable %q", d)
		}
	}
	if req.Model != "" && (!modelIDRegex.MatchString(req.Model) || strings.Contains(req.Model, "..")) {
		return fmt.Errorf("invalid model identifier %q", req.Model)
	}
	if req.WorkerID != "" && !safeIDRegex.MatchString(req.WorkerID) {
		return fmt.Errorf("invalid workerId %q", req.WorkerID)
	}
	if req.DelegationDepth < 0 {
		return fmt.Errorf("delegationDepth must be non-negative, got %d", req.DelegationDepth)
	}
	if req.ResumeSessionID != "" && !safeIDRegex.MatchString(req.ResumeSessionID) {
		return fmt.Errorf("invalid resumeSessionId %q", req.ResumeSessionID)
	}
	if !req.RetentionPolicy.IsValid() {
		return fmt.Errorf("invalid retentionPolicy %q", req.RetentionPolicy)
	}
	if req.MaxOutputBytes < 0 {
		return fmt.Errorf("maxOutputBytes must be non-negative, got %d", req.MaxOutputBytes)
	}
	return nil
}

func validateRelativePath(p string) error {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return errors.New("empty path")
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) || filepath.IsAbs(trimmed) {
		return errors.New("absolute paths are forbidden")
	}
	if len(trimmed) >= 2 && trimmed[1] == ':' {
		return errors.New("drive-prefixed paths are forbidden")
	}
	cleaned := filepath.ToSlash(filepath.Clean(trimmed))
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(trimmed, "..") {
		return errors.New("path traversal is forbidden")
	}
	return nil
}

// ComputePayloadHash returns a deterministic SHA-256 hex digest over canonicalized request fields.
// Input slices are copied rather than mutated.
func ComputePayloadHash(req DelegationRequest) (string, error) {
	canonical := req
	canonical.Instructions = strings.TrimSpace(req.Instructions)
	if len(req.Context.Files) > 0 {
		filesCopy := make([]string, len(req.Context.Files))
		copy(filesCopy, req.Context.Files)
		canonical.Context.Files = filesCopy
	}
	if len(req.Context.PriorArtifactIDs) > 0 {
		artCopy := make([]string, len(req.Context.PriorArtifactIDs))
		copy(artCopy, req.Context.PriorArtifactIDs)
		canonical.Context.PriorArtifactIDs = artCopy
	}
	if len(req.Deliverables) > 0 {
		delivCopy := make([]string, len(req.Deliverables))
		copy(delivCopy, req.Deliverables)
		canonical.Deliverables = delivCopy
	}

	raw, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("marshal canonical request: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
