// Package workspace manages the authorized repository registry, single-owner
// context locks, base commit verification, and isolated detached Git worktrees.
package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

var (
	ErrUnknownWorkspace = errors.New("workspace.id is not registered")
	ErrContextBusy      = errors.New("execution context already has an active workspace owner")
	ErrInvalidCommit    = errors.New("baseCommit could not be verified in repository")
)

// Allocation represents an isolated detached Git worktree owned by one active execution.
type Allocation struct {
	WorkspaceID  string
	ContextID    string
	RepoPath     string
	WorktreePath string
	BaseCommit   string
	Writable     bool
	released     bool
	releaseFn    func(cleanup bool) error
}

// Release frees the single-owner context lock and optionally removes the detached worktree.
func (a *Allocation) Release(cleanup bool) error {
	if a == nil || a.released || a.releaseFn == nil {
		return nil
	}
	a.released = true
	return a.releaseFn(cleanup)
}

// Registry maps logical workspace IDs to vetted canonical host repository paths.
type Registry struct {
	mu    sync.RWMutex
	repos map[string]string
}

// NewRegistry creates an empty workspace registry.
func NewRegistry() *Registry {
	return &Registry{
		repos: make(map[string]string),
	}
}

// Register binds workspaceID to an existing directory on disk.
func (r *Registry) Register(workspaceID, repoPath string) error {
	if workspaceID == "" {
		return errors.New("workspaceID must not be empty")
	}
	abs, err := filepath.Abs(repoPath)
	if err != nil {
		return fmt.Errorf("resolve repo path: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return fmt.Errorf("stat repo path: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("repo path %s is not a directory", abs)
	}

	r.mu.Lock()
	r.repos[workspaceID] = abs
	r.mu.Unlock()
	return nil
}

// Resolve returns the registered repository path for workspaceID.
func (r *Registry) Resolve(workspaceID string) (string, error) {
	r.mu.RLock()
	p, ok := r.repos[workspaceID]
	r.mu.RUnlock()
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrUnknownWorkspace, workspaceID)
	}
	return p, nil
}

// Manager coordinates context ownership locks and detached Git worktree lifecycle.
type Manager struct {
	registry     *Registry
	worktreeRoot string

	mu           sync.Mutex
	activeOwners map[string]string // contextID -> attemptID
}

// NewManager constructs a Manager storing isolated worktrees beneath worktreeRoot.
func NewManager(registry *Registry, worktreeRoot string) (*Manager, error) {
	if registry == nil {
		return nil, errors.New("registry is required")
	}
	if worktreeRoot == "" {
		return nil, errors.New("worktreeRoot is required")
	}
	absRoot, err := filepath.Abs(worktreeRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve worktreeRoot: %w", err)
	}
	if err := os.MkdirAll(absRoot, 0o755); err != nil {
		return nil, fmt.Errorf("create worktreeRoot: %w", err)
	}
	return &Manager{
		registry:     registry,
		worktreeRoot: absRoot,
		activeOwners: make(map[string]string),
	}, nil
}

// Allocate acquires an exclusive context lock, verifies baseCommit (defaulting to HEAD),
// and creates a detached Git worktree dedicated to attemptID.
func (m *Manager) Allocate(ctx context.Context, workspaceID, contextID, attemptID, baseCommit string, writable bool) (*Allocation, error) {
	if contextID == "" || attemptID == "" {
		return nil, errors.New("contextID and attemptID are required")
	}
	repoPath, err := m.registry.Resolve(workspaceID)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	if owner, busy := m.activeOwners[contextID]; busy {
		m.mu.Unlock()
		return nil, fmt.Errorf("%w: context %s owned by %s", ErrContextBusy, contextID, owner)
	}
	m.activeOwners[contextID] = attemptID
	m.mu.Unlock()

	releaseLock := func() {
		m.mu.Lock()
		if m.activeOwners[contextID] == attemptID {
			delete(m.activeOwners, contextID)
		}
		m.mu.Unlock()
	}

	resolvedCommit, err := verifyCommit(ctx, repoPath, baseCommit)
	if err != nil {
		releaseLock()
		return nil, err
	}

	wtPath := filepath.Join(m.worktreeRoot, fmt.Sprintf("%s-%s", sanitizeSegment(workspaceID), sanitizeSegment(attemptID)))
	if err := addDetachedWorktree(ctx, repoPath, wtPath, resolvedCommit); err != nil {
		releaseLock()
		return nil, err
	}

	alloc := &Allocation{
		WorkspaceID:  workspaceID,
		ContextID:    contextID,
		RepoPath:     repoPath,
		WorktreePath: wtPath,
		BaseCommit:   resolvedCommit,
		Writable:     writable,
		releaseFn: func(cleanup bool) error {
			defer releaseLock()
			if !cleanup {
				return nil
			}
			return removeWorktree(context.Background(), repoPath, wtPath)
		},
	}
	return alloc, nil
}

func verifyCommit(ctx context.Context, repoPath, commitRef string) (string, error) {
	ref := commitRef
	if ref == "" {
		ref = "HEAD"
	}
	cmd := exec.CommandContext(ctx, "git", "-C", repoPath, "rev-parse", "--verify", ref+"^{commit}")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w (%s): %s", ErrInvalidCommit, ref, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func addDetachedWorktree(ctx context.Context, repoPath, wtPath, commitSHA string) error {
	if err := os.MkdirAll(filepath.Dir(wtPath), 0o755); err != nil {
		return fmt.Errorf("create worktree parent: %w", err)
	}
	cmd := exec.CommandContext(ctx, "git", "-C", repoPath, "worktree", "add", "--detach", wtPath, commitSHA)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git worktree add failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func removeWorktree(ctx context.Context, repoPath, wtPath string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", repoPath, "worktree", "remove", "--force", wtPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		// Fall back to filesystem removal + prune when Windows file locks linger briefly.
		rmErr := os.RemoveAll(wtPath)
		_ = exec.CommandContext(ctx, "git", "-C", repoPath, "worktree", "prune").Run()
		if rmErr != nil {
			return fmt.Errorf("git worktree remove failed (%s) and os.RemoveAll failed: %w", strings.TrimSpace(string(out)), rmErr)
		}
	}
	return nil
}

func sanitizeSegment(s string) string {
	repl := strings.NewReplacer("/", "-", `\`, "-", ":", "-", "..", "-")
	return repl.Replace(s)
}

// PruneReport summarizes removed and retained worktree directories beneath worktreeRoot.
type PruneReport struct {
	WorktreeRoot string   `json:"worktreeRoot"`
	DryRun       bool     `json:"dryRun"`
	Removed      []string `json:"removed,omitempty"`
	Kept         []string `json:"kept,omitempty"`
}

// PruneWorktrees inspects subdirectories under worktreeRoot, removes any directory for which
// shouldKeep(dirName) returns false (unless dryRun is true), and prunes stale Git metadata.
func PruneWorktrees(ctx context.Context, repoPath, worktreeRoot string, shouldKeep func(dirName string) bool, dryRun bool) (PruneReport, error) {
	absRoot, err := filepath.Abs(worktreeRoot)
	if err != nil {
		return PruneReport{}, fmt.Errorf("resolve worktreeRoot: %w", err)
	}
	report := PruneReport{
		WorktreeRoot: absRoot,
		DryRun:       dryRun,
	}

	entries, err := os.ReadDir(absRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return report, nil
		}
		return report, fmt.Errorf("read worktreeRoot: %w", err)
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if shouldKeep != nil && shouldKeep(name) {
			report.Kept = append(report.Kept, name)
			continue
		}
		fullPath := filepath.Join(absRoot, name)
		if !dryRun {
			if repoPath != "" {
				if err := removeWorktree(ctx, repoPath, fullPath); err != nil {
					return report, err
				}
			} else if err := os.RemoveAll(fullPath); err != nil {
				return report, fmt.Errorf("remove worktree dir %s: %w", fullPath, err)
			}
		}
		report.Removed = append(report.Removed, name)
	}

	if !dryRun && repoPath != "" {
		_ = exec.CommandContext(ctx, "git", "-C", repoPath, "worktree", "prune").Run()
	}
	return report, nil
}
