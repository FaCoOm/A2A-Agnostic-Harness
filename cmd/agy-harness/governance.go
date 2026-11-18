package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/artifacts"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/store"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/workspace"
)

type taskSummary struct {
	TaskID           string                     `json:"taskId"`
	RequestID        string                     `json:"requestId"`
	ContextID        string                     `json:"contextId"`
	AttemptID        string                     `json:"attemptId"`
	Route            contracts.Route            `json:"route"`
	WorkerID         string                     `json:"workerId,omitempty"`
	WorkspaceID      string                     `json:"workspaceId"`
	Operation        contracts.Operation        `json:"operation"`
	ExecutionStatus  contracts.ExecutionStatus  `json:"executionStatus"`
	ValidationStatus contracts.ValidationStatus `json:"validationStatus"`
	AcceptanceStatus contracts.AcceptanceStatus `json:"acceptanceStatus"`
	DurationMs       int64                      `json:"durationMs,omitempty"`
	UpdatedAt        time.Time                  `json:"updatedAt"`
	Summary          string                     `json:"summary,omitempty"`
}

func summarizeTask(rec *store.TaskRecord) taskSummary {
	workerID := rec.Request.WorkerID
	valStatus := contracts.ValidationNotRun
	accStatus := contracts.AcceptancePending
	var durationMs int64
	summary := ""

	if rec.Manifest != nil {
		if rec.Manifest.Identity.WorkerID != "" {
			workerID = rec.Manifest.Identity.WorkerID
		}
		if rec.Manifest.ValidationStatus != "" {
			valStatus = rec.Manifest.ValidationStatus
		}
		if rec.Manifest.AcceptanceStatus != "" {
			accStatus = rec.Manifest.AcceptanceStatus
		}
		durationMs = rec.Manifest.DurationMs
		summary = rec.Manifest.Summary
	}
	if workerID == "" {
		workerID = "agy"
	}

	return taskSummary{
		TaskID:           rec.TaskID,
		RequestID:        rec.RequestID,
		ContextID:        rec.ContextID,
		AttemptID:        rec.CurrentAttemptID,
		Route:            rec.Route,
		WorkerID:         workerID,
		WorkspaceID:      rec.Request.Workspace.ID,
		Operation:        rec.Request.Operation,
		ExecutionStatus:  rec.Status,
		ValidationStatus: valStatus,
		AcceptanceStatus: accStatus,
		DurationMs:       durationMs,
		UpdatedAt:        rec.UpdatedAt,
		Summary:          summary,
	}
}

func runTasks(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("tasks", flag.ContinueOnError)
	statusStr := fs.String("status", "", "Filter by executionStatus (pending|working|input-required|completed|failed|cancelled|unknown)")
	accStr := fs.String("acceptance", "", "Filter by acceptanceStatus (pending|accepted|rejected)")
	wsID := fs.String("workspace-id", "", "Filter by workspaceId")
	workerID := fs.String("worker", "", "Filter by workerId")
	limit := fs.Int("limit", 0, "Maximum number of tasks to return (0 = all)")
	format := fs.String("format", "table", "Output format: table | json")
	stateFile := fs.String("state-file", ".harness-state/state.json", "State persistence file")
	if err := fs.Parse(args); err != nil {
		return err
	}

	st, err := store.New(*stateFile)
	if err != nil {
		return err
	}
	recs := st.ListTasks(store.TaskFilter{
		Status:      contracts.ExecutionStatus(strings.TrimSpace(*statusStr)),
		Acceptance:  contracts.AcceptanceStatus(strings.TrimSpace(*accStr)),
		WorkspaceID: strings.TrimSpace(*wsID),
		WorkerID:    strings.TrimSpace(*workerID),
		Limit:       *limit,
	})

	summaries := make([]taskSummary, 0, len(recs))
	for _, rec := range recs {
		summaries = append(summaries, summarizeTask(rec))
	}

	switch strings.ToLower(strings.TrimSpace(*format)) {
	case "json":
		return encodeJSON(out, summaries)
	case "table", "":
		if len(summaries) == 0 {
			_, err := fmt.Fprintln(out, "no tasks found")
			return err
		}
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "TASK ID\tSTATUS\tVALIDATION\tACCEPTANCE\tWORKER\tROUTE\tWORKSPACE\tOP\tDURATION\tUPDATED")
		for _, s := range summaries {
			dur := "-"
			if s.DurationMs > 0 {
				dur = fmt.Sprintf("%dms", s.DurationMs)
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
				s.TaskID, s.ExecutionStatus, s.ValidationStatus, s.AcceptanceStatus,
				s.WorkerID, s.Route, s.WorkspaceID, s.Operation, dur, s.UpdatedAt.UTC().Format(time.RFC3339))
		}
		return tw.Flush()
	default:
		return fmt.Errorf("unsupported --format %q: expected table or json", *format)
	}
}

func runInspect(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	taskID := fs.String("task-id", "", "Task ID (local taskId or a2aTaskId)")
	showPatch := fs.Bool("patch", false, "Print raw ChangePackage patch diff")
	showCorr := fs.Bool("correlation", false, "Print non-sensitive CorrelationRecord JSON")
	showQuestions := fs.Bool("questions", false, "Print ApprovalQuestion records JSON")
	stateFile := fs.String("state-file", ".harness-state/state.json", "State persistence file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*taskID) == "" {
		return errors.New("--task-id is required")
	}

	st, err := store.New(*stateFile)
	if err != nil {
		return err
	}
	rec, err := st.GetTask("", strings.TrimSpace(*taskID))
	if err != nil {
		return err
	}

	switch {
	case *showPatch:
		if rec.Manifest == nil || rec.Manifest.ChangePackage == nil || strings.TrimSpace(rec.Manifest.ChangePackage.Patch) == "" {
			return fmt.Errorf("task %s has no non-empty ChangePackage patch", *taskID)
		}
		patch := rec.Manifest.ChangePackage.Patch
		if !strings.HasSuffix(patch, "\n") {
			patch += "\n"
		}
		_, err := io.WriteString(out, patch)
		return err
	case *showCorr:
		if rec.Manifest != nil {
			return encodeJSON(out, rec.Manifest.Correlation())
		}
		return encodeJSON(out, contracts.CorrelationRecord{
			PrincipalID:      rec.PrincipalID,
			RequestID:        rec.RequestID,
			A2ATaskID:        rec.TaskID,
			A2AContextID:     rec.ContextID,
			AttemptID:        rec.CurrentAttemptID,
			Route:            rec.Route,
			WorkerID:         rec.Request.WorkerID,
			WorkspaceID:      rec.Request.Workspace.ID,
			BaseCommit:       rec.Request.Workspace.BaseCommit,
			AGYSessionID:     rec.AGYSessionID,
			ExecutionStatus:  rec.Status,
			ValidationStatus: contracts.ValidationNotRun,
			AcceptanceStatus: contracts.AcceptancePending,
		})
	case *showQuestions:
		return encodeJSON(out, rec.Questions)
	default:
		return encodeJSON(out, rec)
	}
}

func runDecide(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("decide", flag.ContinueOnError)
	taskID := fs.String("task-id", "", "Task ID to update acceptanceStatus")
	statusStr := fs.String("status", "", "Acceptance decision: accepted | rejected | pending")
	stateFile := fs.String("state-file", ".harness-state/state.json", "State persistence file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*taskID) == "" {
		return errors.New("--task-id is required")
	}
	acc := contracts.AcceptanceStatus(strings.TrimSpace(*statusStr))
	if !acc.IsValid() {
		return fmt.Errorf("invalid --status %q: expected accepted, rejected, or pending", *statusStr)
	}

	st, err := store.New(*stateFile)
	if err != nil {
		return err
	}
	rec, err := st.SetAcceptance("", strings.TrimSpace(*taskID), acc)
	if err != nil {
		return err
	}
	return encodeJSON(out, rec)
}

func runReconcile(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("reconcile", flag.ContinueOnError)
	taskID := fs.String("task-id", "", "Task ID in 'unknown' state")
	statusStr := fs.String("status", "cancelled", "Terminal reconciliation status: cancelled | failed")
	note := fs.String("note", "", "Reconciliation note")
	stateFile := fs.String("state-file", ".harness-state/state.json", "State persistence file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *taskID == "" {
		return errors.New("--task-id is required")
	}

	st, err := store.New(*stateFile)
	if err != nil {
		return err
	}
	rec, err := st.ReconcileUnknown("", *taskID, contracts.ExecutionStatus(*statusStr), *note)
	if err != nil {
		return err
	}
	return encodeJSON(out, rec)
}

func runApplyPatch(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("apply-patch", flag.ContinueOnError)
	taskID := fs.String("task-id", "", "Task ID carrying a ChangePackage")
	targetDir := fs.String("target-dir", ".", "Target repository checkout to patch")
	dryRun := fs.Bool("dry-run", false, "Verify patch applies to baseCommit without modifying target-dir")
	accept := fs.Bool("accept", false, "Mark task acceptanceStatus=accepted after successful apply")
	stateFile := fs.String("state-file", ".harness-state/state.json", "State persistence file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *taskID == "" {
		return errors.New("--task-id is required")
	}

	st, err := store.New(*stateFile)
	if err != nil {
		return err
	}
	rec, err := st.GetTask("", *taskID)
	if err != nil {
		return err
	}
	if rec.Manifest == nil || rec.Manifest.ChangePackage == nil || strings.TrimSpace(rec.Manifest.ChangePackage.Patch) == "" {
		return fmt.Errorf("task %s has no non-empty ChangePackage patch", *taskID)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if *dryRun {
		if err := artifacts.VerifyPatchApplies(ctx, *targetDir, rec.Manifest.ChangePackage.BaseCommit, rec.Manifest.ChangePackage.Patch); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "dry-run OK: patch for task %s applies cleanly to %s\n", *taskID, rec.Manifest.ChangePackage.BaseCommit)
		return err
	}

	if err := artifacts.ApplyPatch(ctx, *targetDir, rec.Manifest.ChangePackage.Patch); err != nil {
		return err
	}
	if *accept {
		if _, err := st.SetAcceptance("", *taskID, contracts.AcceptanceAccepted); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(out, "applied patch for task %s to %s (accepted=%v)\n", *taskID, *targetDir, *accept)
	return err
}

func runSnapshot(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("snapshot", flag.ContinueOnError)
	action := fs.String("action", "create", "Snapshot action: create | restore")
	snapFile := fs.String("snapshot-file", "", "Path to snapshot JSON file")
	stateFile := fs.String("state-file", ".harness-state/state.json", "State persistence file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *snapFile == "" {
		return errors.New("--snapshot-file is required")
	}

	st, err := store.New(*stateFile)
	if err != nil {
		return err
	}

	switch *action {
	case "create":
		if err := st.CreateSnapshot(*snapFile); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "snapshot created at %s\n", *snapFile)
		return err
	case "restore":
		if err := st.RestoreSnapshot(*snapFile); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "snapshot restored from %s into %s\n", *snapFile, *stateFile)
		return err
	default:
		return fmt.Errorf("unknown snapshot action %q: expected create or restore", *action)
	}
}

func runPrune(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("prune", flag.ContinueOnError)
	repoPath := fs.String("repo", ".", "Repository path for git worktree prune")
	wtRoot := fs.String("worktree-root", ".worktrees", "Directory containing isolated worktrees")
	stateFile := fs.String("state-file", ".harness-state/state.json", "State persistence file")
	dryRun := fs.Bool("dry-run", false, "Report worktrees that would be pruned without removing them")
	includeUnaccepted := fs.Bool("include-unaccepted", false, "Also prune terminal retained worktrees whose acceptanceStatus is not accepted")
	if err := fs.Parse(args); err != nil {
		return err
	}

	protectedAttempts := make(map[string]bool)
	if *stateFile != "" {
		if _, err := os.Stat(*stateFile); err == nil {
			st, err := store.New(*stateFile)
			if err != nil {
				return err
			}
			for _, rec := range st.ListTasks(store.TaskFilter{}) {
				if isProtectedWorktree(rec, *includeUnaccepted) {
					protectedAttempts[rec.CurrentAttemptID] = true
				}
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	report, err := workspace.PruneWorktrees(ctx, *repoPath, *wtRoot, func(dirName string) bool {
		for attID := range protectedAttempts {
			if strings.HasSuffix(dirName, "-"+attID) {
				return true
			}
		}
		return false
	}, *dryRun)
	if err != nil {
		return err
	}
	return encodeJSON(out, report)
}

func isProtectedWorktree(rec *store.TaskRecord, includeUnaccepted bool) bool {
	if !rec.Status.IsTerminal() {
		return true
	}
	if includeUnaccepted {
		return false
	}
	accepted := rec.Manifest != nil && rec.Manifest.AcceptanceStatus == contracts.AcceptanceAccepted
	if accepted {
		return false
	}
	switch rec.Request.RetentionPolicy {
	case contracts.RetentionKeepUntilAccepted:
		return true
	case contracts.RetentionKeepOnFailure:
		valFailed := rec.Manifest != nil && rec.Manifest.ValidationStatus == contracts.ValidationFailed
		return rec.Status != contracts.StatusCompleted || valFailed
	default:
		return false
	}
}

func encodeJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
