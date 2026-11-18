// Command agy-harness provides Milestone 0 live qualification, dual-route
// delegation (Direct ACP or AGY-backed A2A 1.0), and an A2A 1.0 HTTP server.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
	mcpsrv "github.com/FaCoOm/A2A-Agnostic-Harness/integrations/mcp"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/a2a"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/artifacts"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/coordinator"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/store"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/workspace"
	"github.com/FaCoOm/A2A-Agnostic-Harness/pkg/harnesskit"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}

	var err error
	switch os.Args[1] {
	case "qualify":
		err = runQualify(os.Args[2:])
	case "delegate":
		err = runDelegate(os.Args[2:])
	case "serve-a2a":
		err = runServeA2A(os.Args[2:])
	case "serve-mcp":
		err = runServeMCP(os.Args[2:])
	case "reconcile":
		err = runReconcile(os.Args[2:])
	case "apply-patch":
		err = runApplyPatch(os.Args[2:])
	case "snapshot":
		err = runSnapshot(os.Args[2:])
	case "-h", "--help", "help":
		printUsage()
		return
	default:
		err = fmt.Errorf("unknown subcommand %q", os.Args[1])
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Print(`agy-harness — Multi-worker dual-route (Direct ACP / AGY-backed A2A 1.0 / MCP) delegation harness

Usage:
  agy-harness qualify     [--worker agy|opencode] [--cwd PATH] [--binary PATH] [--timeout 15s]
  agy-harness delegate    [--worker agy|opencode] [--route acp|a2a] [--workspace-id ID] [--repo PATH] [--instructions TEXT]
  agy-harness serve-a2a   [--worker agy|opencode] [--addr 127.0.0.1:8080] [--workspace-id ID] [--repo PATH] [--token SECRET]
  agy-harness serve-mcp   [--worker agy|opencode] [--workspace-id ID] [--repo PATH] [--state-file PATH]
  agy-harness reconcile   --task-id ID --status cancelled|failed [--note TEXT] [--state-file PATH]
  agy-harness apply-patch --task-id ID [--target-dir .] [--dry-run] [--accept] [--state-file PATH]
  agy-harness snapshot    --action create|restore --snapshot-file PATH [--state-file PATH]
`)
}

func runQualify(args []string) error {
	fs := flag.NewFlagSet("qualify", flag.ContinueOnError)
	workerID := fs.String("worker", "agy", "Worker profile: agy or opencode")
	cwd := fs.String("cwd", ".", "Working directory for ACP session/new")
	binary := fs.String("binary", "", "Optional override path to worker executable")
	includeCust := fs.Bool("include-customizations", false, "Include default .agents/ customizations (slow scan)")
	timeout := fs.Duration("timeout", 15*time.Second, "Qualification timeout")
	if err := fs.Parse(args); err != nil {
		return err
	}

	profile, err := harnesskit.ResolveProfile(*workerID, *includeCust)
	if err != nil {
		return err
	}
	if *binary != "" {
		profile.Binary = *binary
	}

	absCwd, err := filepath.Abs(*cwd)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	client, err := harnesskit.NewACPClientForProfile(ctx, profile, absCwd)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	initRes, err := client.Initialize(ctx)
	if err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	sessRes, err := client.NewSession(ctx, absCwd)
	if err != nil {
		return fmt.Errorf("session/new: %w", err)
	}

	var authIDs []string
	for _, a := range initRes.AuthMethods {
		authIDs = append(authIDs, a.ID)
	}
	var modeIDs []string
	for _, m := range sessRes.Modes.AvailableModes {
		modeIDs = append(modeIDs, m.ID)
	}

	report := map[string]any{
		"qualifiedAt":          time.Now().UTC().Format(time.RFC3339),
		"workerId":             profile.ID,
		"cwd":                  absCwd,
		"protocolVersion":      initRes.ProtocolVersion,
		"agentInfo":            initRes.AgentInfo,
		"authMethods":          authIDs,
		"sessionId":            sessRes.SessionID,
		"availableModelsCount": len(sessRes.Models.AvailableModels),
		"currentModelId":       sessRes.Models.CurrentModelID,
		"availableModes":       modeIDs,
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}

func runDelegate(args []string) error {
	fs := flag.NewFlagSet("delegate", flag.ContinueOnError)
	workerID := fs.String("worker", "agy", "Worker profile: agy or opencode")
	routeStr := fs.String("route", "acp", "Delegation route: acp or a2a")
	wsID := fs.String("workspace-id", "default", "Registered workspace ID")
	repoPath := fs.String("repo", ".", "Repository path to register")
	reqID := fs.String("request-id", "", "Idempotency requestId (auto-generated if omitted)")
	baseCommit := fs.String("base-commit", "", "Pinned base commit SHA (defaults to HEAD)")
	opStr := fs.String("operation", "review", "Operation: review | implement | validate")
	policy := fs.String("policy", "read-only-review", "Policy profile")
	validation := fs.String("validation", "none", "Validation profile")
	model := fs.String("model", "", "Model identifier (defaults to worker profile model)")
	instructions := fs.String("instructions", "", "Task instructions")
	a2aURL := fs.String("a2a-url", "", "Target A2A server URL when --route a2a")
	token := fs.String("token", "", "Bearer token for A2A server")
	stateFile := fs.String("state-file", ".harness-state/state.json", "State persistence file")
	includeCust := fs.Bool("include-customizations", false, "Include default .agents/ customizations")
	timeout := fs.Duration("timeout", 120*time.Second, "Execution timeout")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if strings.TrimSpace(*instructions) == "" {
		return errors.New("--instructions is required")
	}
	if *reqID == "" {
		*reqID = fmt.Sprintf("req-%d", time.Now().UnixNano())
	}

	coord, _, err := buildCoordinator(*workerID, *wsID, *repoPath, *stateFile, *a2aURL, *token, *includeCust)
	if err != nil {
		return err
	}

	req := contracts.DelegationRequest{
		SchemaVersion:     contracts.RequestSchemaVersion,
		RequestID:         *reqID,
		WorkerID:          *workerID,
		Operation:         contracts.Operation(*opStr),
		Workspace:         contracts.WorkspaceSpec{ID: *wsID, BaseCommit: *baseCommit},
		Instructions:      *instructions,
		Model:             *model,
		PolicyProfile:     *policy,
		ValidationProfile: *validation,
		Deliverables:      []string{"summary", "result-manifest"},
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	manifest, _, err := coord.Execute(ctx, "cli-owner", req, contracts.Route(*routeStr), coordinator.ExecOptions{
		CleanupWorktree: true,
		DefaultModel:    *model,
	})
	if err != nil {
		return err
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(manifest)
}

func runServeA2A(args []string) error {
	fs := flag.NewFlagSet("serve-a2a", flag.ContinueOnError)
	workerID := fs.String("worker", "agy", "Worker profile: agy or opencode")
	addr := fs.String("addr", "127.0.0.1:8080", "Listen address")
	wsID := fs.String("workspace-id", "default", "Registered workspace ID")
	repoPath := fs.String("repo", ".", "Repository path to register")
	token := fs.String("token", "", "Optional Bearer token required on A2A requests")
	stateFile := fs.String("state-file", ".harness-state/state.json", "State persistence file")
	includeCust := fs.Bool("include-customizations", false, "Include default .agents/ customizations")
	if err := fs.Parse(args); err != nil {
		return err
	}

	coord, _, err := buildCoordinator(*workerID, *wsID, *repoPath, *stateFile, "", "", *includeCust)
	if err != nil {
		return err
	}

	var tokens map[string]string
	if *token != "" {
		tokens = map[string]string{*token: "a2a-caller"}
	}

	srv, err := a2a.NewServer(a2a.ServerConfig{
		Coordinator:        coord,
		BaseURL:            "http://" + *addr,
		Tokens:             tokens,
		DefaultWorkspaceID: *wsID,
		CleanupWorktrees:   true,
	})
	if err != nil {
		return err
	}

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
	}()

	fmt.Fprintf(os.Stderr, "agy-harness A2A 1.0 server (%s) listening on http://%s\n", *workerID, *addr)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func runServeMCP(args []string) error {
	fs := flag.NewFlagSet("serve-mcp", flag.ContinueOnError)
	workerID := fs.String("worker", "agy", "Worker profile: agy or opencode")
	wsID := fs.String("workspace-id", "default", "Registered workspace ID")
	repoPath := fs.String("repo", ".", "Repository path to register")
	stateFile := fs.String("state-file", ".harness-state/state.json", "State persistence file")
	includeCust := fs.Bool("include-customizations", false, "Include default .agents/ customizations")
	if err := fs.Parse(args); err != nil {
		return err
	}

	coord, _, err := buildCoordinator(*workerID, *wsID, *repoPath, *stateFile, "", "", *includeCust)
	if err != nil {
		return err
	}

	srv, err := mcpsrv.NewServer(mcpsrv.Config{
		Coordinator:        coord,
		PrincipalID:        "mcp-caller",
		DefaultWorkspaceID: *wsID,
		CleanupWorktrees:   true,
	})
	if err != nil {
		return err
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return srv.Serve(ctx, os.Stdin, os.Stdout)
}

func buildCoordinator(workerID, wsID, repoPath, stateFile, a2aURL, token string, includeCust bool) (*coordinator.Coordinator, *workspace.Manager, error) {
	st, err := store.New(stateFile)
	if err != nil {
		return nil, nil, err
	}
	reg := workspace.NewRegistry()
	if err := reg.Register(wsID, repoPath); err != nil {
		return nil, nil, err
	}
	mgr, err := workspace.NewManager(reg, ".worktrees")
	if err != nil {
		return nil, nil, err
	}

	var a2aDisp coordinator.A2ADispatcher
	if a2aURL != "" {
		a2aDisp = a2a.NewClient(a2aURL, token, nil)
	}

	coord, err := coordinator.New(coordinator.Config{
		Store:                 st,
		Workspaces:            mgr,
		A2AClient:             a2aDisp,
		WorkerID:              workerID,
		IncludeCustomizations: includeCust,
	})
	return coord, mgr, err
}

func runReconcile(args []string) error {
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
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(rec)
}

func runApplyPatch(args []string) error {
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
		fmt.Printf("dry-run OK: patch for task %s applies cleanly to %s\n", *taskID, rec.Manifest.ChangePackage.BaseCommit)
		return nil
	}

	if err := artifacts.ApplyPatch(ctx, *targetDir, rec.Manifest.ChangePackage.Patch); err != nil {
		return err
	}
	if *accept {
		if _, err := st.SetAcceptance("", *taskID, contracts.AcceptanceAccepted); err != nil {
			return err
		}
	}
	fmt.Printf("applied patch for task %s to %s (accepted=%v)\n", *taskID, *targetDir, *accept)
	return nil
}

func runSnapshot(args []string) error {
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
		fmt.Printf("snapshot created at %s\n", *snapFile)
		return nil
	case "restore":
		if err := st.RestoreSnapshot(*snapFile); err != nil {
			return err
		}
		fmt.Printf("snapshot restored from %s into %s\n", *snapFile, *stateFile)
		return nil
	default:
		return fmt.Errorf("unknown snapshot action %q: expected create or restore", *action)
	}
}
