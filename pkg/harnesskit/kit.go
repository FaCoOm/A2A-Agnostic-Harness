// Package harnesskit provides the extracted, reusable multi-worker profile
// definitions, command resolution helpers, and contract request builders shared
// across ACP and A2A 1.0 delegation harnesses.
package harnesskit

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/acp"
)

// WorkerProfile describes how to start and configure an ACP-capable worker runtime.
type WorkerProfile struct {
	ID           string            `json:"id"`
	Binary       string            `json:"binary"`
	Args         []string          `json:"args"`
	DefaultModel string            `json:"defaultModel"`
	ModeByPolicy map[string]string `json:"modeByPolicy,omitempty"`
}

// ModeForPolicy returns the worker-specific ACP mode matching policyProfile, if any.
func (p WorkerProfile) ModeForPolicy(policyProfile string) string {
	if p.ModeByPolicy == nil {
		return ""
	}
	return p.ModeByPolicy[policyProfile]
}

// AGYProfile returns the pinned worker profile for Google Antigravity CLI (`agy`).
func AGYProfile(includeCustomizations bool) WorkerProfile {
	custFlag := "--include-default-customizations=false"
	if includeCustomizations {
		custFlag = "--include-default-customizations=true"
	}
	return WorkerProfile{
		ID:           "agy",
		Binary:       "agy",
		Args:         []string{"acp", "--stdio", custFlag},
		DefaultModel: "gemini-3.8-flash",
		ModeByPolicy: map[string]string{
			"read-only-review":   "default",
			"workspace-patch":    "accept-edits",
			"extension-standard": "auto",
		},
	}
}

// OpenCodeProfile returns the pinned worker profile for OpenCode CLI (`opencode acp --pure`).
func OpenCodeProfile() WorkerProfile {
	return WorkerProfile{
		ID:           "opencode",
		Binary:       "opencode",
		Args:         []string{"acp", "--pure"},
		DefaultModel: "omniroute/auto",
		ModeByPolicy: map[string]string{
			"read-only-review":   "plan",
			"workspace-patch":    "build",
			"extension-standard": "build",
		},
	}
}

// ResolveProfile returns the WorkerProfile for workerID (defaulting to "agy" when empty).
func ResolveProfile(workerID string, includeCustomizations bool) (WorkerProfile, error) {
	switch strings.ToLower(strings.TrimSpace(workerID)) {
	case "", "agy":
		return AGYProfile(includeCustomizations), nil
	case "opencode":
		return OpenCodeProfile(), nil
	default:
		return WorkerProfile{}, fmt.Errorf("unsupported worker profile %q", workerID)
	}
}

// ResolveOSCommand resolves binary and args for reliable subprocess execution across OSes.
// On Windows, batch wrappers (.cmd / .bat) are executed via cmd.exe /c.
func ResolveOSCommand(binary string, args []string) (string, []string) {
	argsCopy := make([]string, len(args))
	copy(argsCopy, args)

	if runtime.GOOS != "windows" {
		return binary, argsCopy
	}

	resolved := binary
	if found, err := exec.LookPath(binary); err == nil {
		resolved = found
	}
	ext := strings.ToLower(filepath.Ext(resolved))
	if ext == ".cmd" || ext == ".bat" {
		wrapped := append([]string{"/c", resolved}, argsCopy...)
		return "cmd.exe", wrapped
	}
	return resolved, argsCopy
}

// NewACPClientForProfile launches an ACP stdio client configured from profile in workDir.
func NewACPClientForProfile(ctx context.Context, profile WorkerProfile, workDir string) (*acp.Client, error) {
	cmdBin, cmdArgs := ResolveOSCommand(profile.Binary, profile.Args)
	return acp.NewProcessClient(ctx, cmdBin, cmdArgs, workDir)
}

// NewReviewRequest constructs a bounded read-only DelegationRequest under development.delegation.v1.
func NewReviewRequest(requestID, workspaceID, instructions string) contracts.DelegationRequest {
	return contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         requestID,
		Operation:         contracts.OpReview,
		Workspace:         contracts.WorkspaceSpec{ID: workspaceID},
		Instructions:      instructions,
		PolicyProfile:     "read-only-review",
		ValidationProfile: "none",
		Deliverables:      []string{"summary", "result-manifest"},
	}
}

// NewPatchRequest constructs a bounded writable DelegationRequest pinned to baseCommit.
func NewPatchRequest(requestID, workspaceID, baseCommit, instructions string) contracts.DelegationRequest {
	return contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         requestID,
		Operation:         contracts.OpImplement,
		Workspace:         contracts.WorkspaceSpec{ID: workspaceID, BaseCommit: baseCommit},
		Instructions:      instructions,
		PolicyProfile:     "workspace-patch",
		ValidationProfile: "git-diff-check",
		Deliverables:      []string{"summary", "patch", "validation-report", "result-manifest"},
	}
}
