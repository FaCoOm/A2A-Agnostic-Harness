// Package artifacts collects binary-safe change packages against a pinned base
// commit and runs bounded, pre-approved validation profiles inside a worktree.
package artifacts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
)

const maxOutputBytes = 64 * 1024

// ValidationCommand defines an approved check command bound to a validation profile.
type ValidationCommand struct {
	Name    string
	Command string
	Args    []string
}

var defaultProfiles = map[string][]ValidationCommand{
	"none": {},
	"git-diff-check": {
		{Name: "git-diff-check", Command: "git", Args: []string{"diff", "--check"}},
	},
	"go-test": {
		{Name: "go-test", Command: "go", Args: []string{"test", "./..."}},
	},
	"extension-standard": {
		{Name: "git-diff-check", Command: "git", Args: []string{"diff", "--check"}},
		{Name: "go-test", Command: "go", Args: []string{"test", "./..."}},
	},
}

// CollectChangePackage inspects worktreePath relative to baseCommit and produces
// a binary-safe ChangePackage containing patch text and per-file SHA-256 inventory.
func CollectChangePackage(ctx context.Context, worktreePath, baseCommit string) (*contracts.ChangePackage, error) {
	if worktreePath == "" || baseCommit == "" {
		return nil, errors.New("worktreePath and baseCommit are required")
	}

	// Capture untracked files first so we can temporarily mark them intent-to-add
	// for unified/binary diff extraction without losing clean worktree state.
	untracked, err := listUntracked(ctx, worktreePath)
	if err != nil {
		return nil, err
	}
	if len(untracked) > 0 {
		args := append([]string{"-C", worktreePath, "add", "-N", "--"}, untracked...)
		if out, err := exec.CommandContext(ctx, "git", args...).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("git add -N failed: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		defer func() {
			resetArgs := append([]string{"-C", worktreePath, "reset", "-q", "--"}, untracked...)
			_ = exec.CommandContext(context.Background(), "git", resetArgs...).Run()
		}()
	}

	// Collect binary-safe patch against baseCommit.
	diffCmd := exec.CommandContext(ctx, "git", "-C", worktreePath, "diff", "--binary", baseCommit)
	patchBytes, err := diffCmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git diff --binary failed: %w", err)
	}

	// Collect name-status summary.
	statusCmd := exec.CommandContext(ctx, "git", "-C", worktreePath, "diff", "--name-status", baseCommit)
	statusOut, err := statusCmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git diff --name-status failed: %w", err)
	}

	files, err := parseFileChanges(worktreePath, string(statusOut))
	if err != nil {
		return nil, err
	}

	return &contracts.ChangePackage{
		BaseCommit:   baseCommit,
		WorktreePath: worktreePath,
		Patch:        string(patchBytes),
		Files:        files,
	}, nil
}

// RunValidationProfile executes only pre-approved commands for profileName inside worktreePath.
// It returns both the ValidationReport and derived ValidationStatus.
func RunValidationProfile(ctx context.Context, worktreePath, profileName string) (*contracts.ValidationReport, contracts.ValidationStatus, error) {
	cmds, ok := defaultProfiles[profileName]
	if !ok {
		return nil, contracts.ValidationFailed, fmt.Errorf("unsupported validation profile %q", profileName)
	}

	report := &contracts.ValidationReport{
		Profile: profileName,
	}

	allKnown := []string{"git-diff-check", "go-test"}
	executed := make(map[string]bool)

	if len(cmds) == 0 {
		report.ChecksNotRun = append(report.ChecksNotRun, allKnown...)
		return report, contracts.ValidationNotRun, nil
	}

	allPassed := true
	for _, vc := range cmds {
		executed[vc.Name] = true
		res := runSingleCheck(ctx, worktreePath, vc)
		if !res.Passed {
			allPassed = false
		}
		report.Checks = append(report.Checks, res)
	}

	for _, name := range allKnown {
		if !executed[name] {
			report.ChecksNotRun = append(report.ChecksNotRun, name)
		}
	}

	if !allPassed {
		return report, contracts.ValidationFailed, nil
	}
	return report, contracts.ValidationPassed, nil
}

func runSingleCheck(ctx context.Context, worktreePath string, vc ValidationCommand) contracts.CheckResult {
	start := time.Now()
	cmd := exec.CommandContext(ctx, vc.Command, vc.Args...)
	cmd.Dir = worktreePath
	out, err := cmd.CombinedOutput()
	dur := time.Since(start).Milliseconds()

	exitCode := 0
	passed := err == nil
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}

	trimmed := string(out)
	if len(trimmed) > maxOutputBytes {
		trimmed = trimmed[:maxOutputBytes] + "\n...[truncated]"
	}

	return contracts.CheckResult{
		Name:       vc.Name,
		Command:    vc.Command + " " + strings.Join(vc.Args, " "),
		Passed:     passed,
		ExitCode:   exitCode,
		Output:     trimmed,
		DurationMs: dur,
	}
}

func listUntracked(ctx context.Context, worktreePath string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", worktreePath, "ls-files", "--others", "--exclude-standard")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files failed: %w", err)
	}
	var files []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			files = append(files, line)
		}
	}
	return files, nil
}

func parseFileChanges(worktreePath, nameStatus string) ([]contracts.FileChange, error) {
	var changes []contracts.FileChange
	for _, rawLine := range strings.Split(strings.TrimSpace(nameStatus), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 2 {
			continue
		}
		code := parts[0]
		path := filepath.ToSlash(parts[len(parts)-1])

		action := "modified"
		switch {
		case strings.HasPrefix(code, "A"):
			action = "added"
		case strings.HasPrefix(code, "D"):
			action = "deleted"
		case strings.HasPrefix(code, "R"):
			action = "renamed"
		}

		fc := contracts.FileChange{
			Path:   path,
			Action: action,
		}
		if action != "deleted" {
			fullPath := filepath.Join(worktreePath, filepath.FromSlash(path))
			data, err := os.ReadFile(fullPath)
			if err != nil {
				return nil, fmt.Errorf("read changed file %s: %w", path, err)
			}
			sum := sha256.Sum256(data)
			fc.SHA256 = hex.EncodeToString(sum[:])
			fc.SizeBytes = int64(len(data))
			fc.Binary = bytes.IndexByte(data, 0) >= 0
		}
		changes = append(changes, fc)
	}
	sort.Slice(changes, func(i, j int) bool {
		return changes[i].Path < changes[j].Path
	})
	return changes, nil
}
