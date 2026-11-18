package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/FaCoOm/A2A-Agnostic-Harness/contracts"
	"github.com/FaCoOm/A2A-Agnostic-Harness/internal/store"
	"github.com/FaCoOm/A2A-Agnostic-Harness/pkg/harnesskit"
)

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok | warn | fail
	Detail string `json:"detail"`
}

type doctorStateSummary struct {
	Total             int `json:"total"`
	Unknown           int `json:"unknown"`
	InputRequired     int `json:"inputRequired"`
	PendingAcceptance int `json:"pendingAcceptance"`
	Failed            int `json:"failed"`
}

type doctorReport struct {
	CheckedAt     time.Time           `json:"checkedAt"`
	OverallStatus string              `json:"overallStatus"` // ok | warn | fail
	Checks        []doctorCheck       `json:"checks"`
	State         *doctorStateSummary `json:"state,omitempty"`
}

func runDoctor(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	workerID := fs.String("worker", "all", "Worker check scope: agy | opencode | all")
	repoPath := fs.String("repo", ".", "Target repository path to validate")
	stateFile := fs.String("state-file", ".harness-state/state.json", "State persistence file")
	wtRoot := fs.String("worktree-root", ".worktrees", "Worktree directory to inspect")
	qualify := fs.Bool("qualify", false, "Run live ACP qualification against available selected worker(s)")
	strict := fs.Bool("strict", false, "Exit non-zero on warnings as well as failures")
	format := fs.String("format", "json", "Output format: json | table")
	timeout := fs.Duration("timeout", 15*time.Second, "Timeout for optional --qualify checks")
	if err := fs.Parse(args); err != nil {
		return err
	}

	rep := doctorReport{
		CheckedAt:     time.Now().UTC(),
		OverallStatus: "ok",
	}

	addCheck := func(name, status, detail string) {
		rep.Checks = append(rep.Checks, doctorCheck{Name: name, Status: status, Detail: detail})
		if status == "fail" {
			rep.OverallStatus = "fail"
		} else if status == "warn" && rep.OverallStatus == "ok" {
			rep.OverallStatus = "warn"
		}
	}

	checkBinary(&rep, addCheck, "toolchain.go", "go", true)
	checkBinary(&rep, addCheck, "toolchain.git", "git", true)

	workers, err := resolveDoctorWorkers(*workerID)
	if err != nil {
		return err
	}
	foundWorkers := checkDoctorWorkers(workers, *qualify, *repoPath, *timeout, addCheck)
	if *workerID == "all" && foundWorkers == 0 {
		addCheck("workers.any", "fail", "neither agy nor opencode was found on PATH")
	}

	checkRepoHygiene(*repoPath, addCheck)
	rep.State = checkStateGovernance(*stateFile, addCheck)
	checkWorktreeRoot(*wtRoot, rep.State, addCheck)

	switch strings.ToLower(strings.TrimSpace(*format)) {
	case "json", "":
		if err := encodeJSON(out, rep); err != nil {
			return err
		}
	case "table":
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintf(tw, "OVERALL\t%s\n", rep.OverallStatus)
		_, _ = fmt.Fprintln(tw, "CHECK\tSTATUS\tDETAIL")
		for _, c := range rep.Checks {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", c.Name, c.Status, c.Detail)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported --format %q: expected json or table", *format)
	}

	if rep.OverallStatus == "fail" || (*strict && rep.OverallStatus == "warn") {
		return fmt.Errorf("doctor checks finished with status %s", rep.OverallStatus)
	}
	return nil
}

func resolveDoctorWorkers(workerFlag string) ([]string, error) {
	switch strings.ToLower(strings.TrimSpace(workerFlag)) {
	case "", "all":
		return []string{"agy", "opencode"}, nil
	case "agy", "opencode":
		return []string{strings.ToLower(strings.TrimSpace(workerFlag))}, nil
	default:
		return nil, fmt.Errorf("unsupported --worker %q: expected agy, opencode, or all", workerFlag)
	}
}

func checkBinary(_ *doctorReport, addCheck func(string, string, string), name, bin string, required bool) {
	path, err := exec.LookPath(bin)
	if err != nil {
		status := "warn"
		if required {
			status = "fail"
		}
		addCheck(name, status, fmt.Sprintf("%s not found on PATH", bin))
		return
	}
	addCheck(name, "ok", path)
}

func checkDoctorWorkers(workers []string, runLive bool, repoPath string, timeout time.Duration, addCheck func(string, string, string)) int {
	found := 0
	requireEach := len(workers) == 1
	for _, wID := range workers {
		prof, err := harnesskit.ResolveProfile(wID, false)
		if err != nil {
			addCheck("worker."+wID, "fail", err.Error())
			continue
		}
		path, err := exec.LookPath(prof.Binary)
		if err != nil {
			status := "warn"
			if requireEach {
				status = "fail"
			}
			addCheck("worker."+wID, status, fmt.Sprintf("%s not found on PATH", prof.Binary))
			continue
		}
		found++
		addCheck("worker."+wID, "ok", fmt.Sprintf("%s (defaultModel=%s)", path, prof.DefaultModel))

		if runLive {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			client, cErr := harnesskit.NewACPClientForProfile(ctx, prof, repoPath)
			if cErr != nil {
				cancel()
				addCheck("qualify."+wID, "fail", cErr.Error())
				continue
			}
			initRes, iErr := client.Initialize(ctx)
			if iErr != nil {
				_ = client.Close()
				cancel()
				addCheck("qualify."+wID, "fail", fmt.Sprintf("initialize: %v", iErr))
				continue
			}
			sessRes, sErr := client.NewSession(ctx, repoPath)
			_ = client.Close()
			cancel()
			if sErr != nil {
				addCheck("qualify."+wID, "fail", fmt.Sprintf("session/new: %v", sErr))
				continue
			}
			addCheck("qualify."+wID, "ok", fmt.Sprintf("%s %s (models=%d, session=%s)",
				initRes.AgentInfo.Name, initRes.AgentInfo.Version, len(sessRes.Models.AvailableModels), sessRes.SessionID))
		}
	}
	return found
}

func checkRepoHygiene(repoPath string, addCheck func(string, string, string)) {
	absRepo, err := filepath.Abs(repoPath)
	if err != nil {
		addCheck("repo.path", "fail", err.Error())
		return
	}
	info, err := os.Stat(absRepo)
	if err != nil || !info.IsDir() {
		addCheck("repo.path", "fail", fmt.Sprintf("%s is not an accessible directory", absRepo))
		return
	}
	cmd := exec.Command("git", "-C", absRepo, "rev-parse", "--verify", "HEAD^{commit}")
	out, err := cmd.CombinedOutput()
	if err != nil {
		addCheck("repo.git_head", "fail", fmt.Sprintf("git HEAD verification failed in %s: %s", absRepo, strings.TrimSpace(string(out))))
	} else {
		addCheck("repo.git_head", "ok", strings.TrimSpace(string(out)))
	}

	giPath := filepath.Join(absRepo, ".gitignore")
	rawGI, err := os.ReadFile(giPath)
	if err != nil {
		addCheck("repo.gitignore", "warn", "no .gitignore found; ensure .worktrees/ and .harness-state/ are ignored or run harness from an external runtime cwd")
		return
	}
	content := string(rawGI)
	var missing []string
	if !strings.Contains(content, ".worktrees") {
		missing = append(missing, ".worktrees/")
	}
	if !strings.Contains(content, ".harness-state") {
		missing = append(missing, ".harness-state/")
	}
	if len(missing) > 0 {
		addCheck("repo.gitignore", "warn", fmt.Sprintf(".gitignore missing %s", strings.Join(missing, ", ")))
		return
	}
	addCheck("repo.gitignore", "ok", ".worktrees/ and .harness-state/ ignored")
}

func checkStateGovernance(stateFile string, addCheck func(string, string, string)) *doctorStateSummary {
	if _, err := os.Stat(stateFile); errors.Is(err, os.ErrNotExist) {
		addCheck("state.file", "ok", fmt.Sprintf("%s does not exist yet (will initialize on first task)", stateFile))
		return &doctorStateSummary{}
	}
	st, err := store.New(stateFile)
	if err != nil {
		addCheck("state.file", "fail", fmt.Sprintf("failed to load %s: %v", stateFile, err))
		return nil
	}
	recs := st.ListTasks(store.TaskFilter{})
	summary := &doctorStateSummary{Total: len(recs)}
	for _, r := range recs {
		switch r.Status {
		case contracts.StatusUnknown:
			summary.Unknown++
		case contracts.StatusInputRequired:
			summary.InputRequired++
		case contracts.StatusFailed:
			summary.Failed++
		}
		if r.Manifest != nil && r.Status == contracts.StatusCompleted && r.Manifest.AcceptanceStatus == contracts.AcceptancePending {
			summary.PendingAcceptance++
		}
	}
	addCheck("state.file", "ok", fmt.Sprintf("%s loaded (%d tasks)", stateFile, summary.Total))
	if summary.Unknown > 0 {
		addCheck("governance.unknown_tasks", "warn", fmt.Sprintf("%d task(s) in unknown state require `agy-harness reconcile`", summary.Unknown))
	}
	if summary.InputRequired > 0 {
		addCheck("governance.input_required", "warn", fmt.Sprintf("%d task(s) waiting in input-required state", summary.InputRequired))
	}
	return summary
}

func checkWorktreeRoot(wtRoot string, stSummary *doctorStateSummary, addCheck func(string, string, string)) {
	entries, err := os.ReadDir(wtRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			addCheck("workspace.worktrees", "ok", fmt.Sprintf("%s clean (not created)", wtRoot))
			return
		}
		addCheck("workspace.worktrees", "warn", err.Error())
		return
	}
	dirs := 0
	for _, e := range entries {
		if e.IsDir() {
			dirs++
		}
	}
	if dirs > 0 && (stSummary == nil || stSummary.Total == 0) {
		addCheck("workspace.worktrees", "warn", fmt.Sprintf("%d worktree dir(s) present under %s; consider `agy-harness prune --dry-run`", dirs, wtRoot))
		return
	}
	addCheck("workspace.worktrees", "ok", fmt.Sprintf("%d worktree dir(s) under %s", dirs, wtRoot))
}

func runSetup(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	harness := fs.String("harness", "", "Target harness: opencode | claude | codex | cursor | a2a")
	workerID := fs.String("worker", "agy", "Worker profile: agy | opencode")
	wsID := fs.String("workspace-id", "", "Workspace ID (defaults to repo directory name)")
	repoPath := fs.String("repo", ".", "Target repository path")
	stateFile := fs.String("state-file", ".harness-state/state.json", "State persistence file")
	binary := fs.String("binary", "", "Optional agy-harness executable path override")
	addr := fs.String("addr", "127.0.0.1:8080", "A2A listen address (for --harness a2a)")
	token := fs.String("token", "", "Bearer token (for --harness a2a)")
	writeCfg := fs.Bool("write", false, "Write config file into target repo (opencode | claude | cursor)")
	force := fs.Bool("force", false, "Overwrite existing config file when --write is set")
	if err := fs.Parse(args); err != nil {
		return err
	}

	targetHarness := strings.ToLower(strings.TrimSpace(*harness))
	if targetHarness == "" {
		return errors.New("--harness is required (opencode | claude | codex | cursor | a2a)")
	}
	if _, err := harnesskit.ResolveProfile(*workerID, false); err != nil {
		return err
	}

	absRepo, err := filepath.Abs(*repoPath)
	if err != nil {
		return err
	}
	absState := *stateFile
	if !filepath.IsAbs(absState) {
		absState = filepath.Join(absRepo, absState)
	}
	absState, err = filepath.Abs(absState)
	if err != nil {
		return err
	}

	resolvedWS := strings.TrimSpace(*wsID)
	if resolvedWS == "" {
		resolvedWS = filepath.Base(absRepo)
		if resolvedWS == "" || resolvedWS == "." || resolvedWS == string(filepath.Separator) {
			resolvedWS = "default"
		}
	}

	binPath := resolveHarnessBinary(*binary)
	mcpArgs := []string{
		"serve-mcp",
		"--worker", strings.ToLower(strings.TrimSpace(*workerID)),
		"--workspace-id", resolvedWS,
		"--repo", filepath.ToSlash(absRepo),
		"--state-file", filepath.ToSlash(absState),
	}

	content, destRel, err := buildSetupPayload(targetHarness, binPath, mcpArgs, *workerID, resolvedWS, absRepo, absState, *addr, *token)
	if err != nil {
		return err
	}

	if *writeCfg {
		if destRel == "" {
			return fmt.Errorf("--write is only supported for opencode, claude, and cursor (got %q)", targetHarness)
		}
		destPath := filepath.Join(absRepo, destRel)
		if !*force {
			if _, err := os.Stat(destPath); err == nil {
				return fmt.Errorf("%s already exists (pass --force to overwrite)", destPath)
			}
		}
		if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(destPath, []byte(content), 0o644); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "wrote %s\n", destPath)
		return err
	}

	_, err = io.WriteString(out, content)
	return err
}

func resolveHarnessBinary(override string) string {
	if strings.TrimSpace(override) != "" {
		return filepath.ToSlash(strings.TrimSpace(override))
	}
	if exe, err := os.Executable(); err == nil && !strings.Contains(exe, "go-build") && !strings.HasSuffix(exe, ".test") && !strings.HasSuffix(exe, ".test.exe") {
		return filepath.ToSlash(exe)
	}
	return "agy-harness"
}

func buildSetupPayload(harness, binPath string, mcpArgs []string, workerID, wsID, absRepo, absState, addr, token string) (string, string, error) {
	switch harness {
	case "opencode":
		cmd := append([]string{binPath}, mcpArgs...)
		raw, err := json.MarshalIndent(map[string]any{
			"$schema": "https://opencode.ai/config.json",
			"mcp": map[string]any{
				"agy-harness": map[string]any{
					"type":    "local",
					"command": cmd,
					"enabled": true,
				},
			},
		}, "", "  ")
		return string(raw) + "\n", "opencode.json", err
	case "claude", "cursor":
		raw, err := json.MarshalIndent(map[string]any{
			"mcpServers": map[string]any{
				"agy-harness": map[string]any{
					"command": binPath,
					"args":    mcpArgs,
				},
			},
		}, "", "  ")
		dest := ".mcp.json"
		if harness == "cursor" {
			dest = filepath.Join(".cursor", "mcp.json")
		}
		return string(raw) + "\n", dest, err
	case "codex":
		quoted := make([]string, len(mcpArgs))
		for i, a := range mcpArgs {
			quoted[i] = fmt.Sprintf("%q", a)
		}
		toml := fmt.Sprintf("[mcp_servers.agy-harness]\ncommand = %q\nargs = [%s]\n",
			binPath, strings.Join(quoted, ", "))
		return toml, "", nil
	case "a2a":
		tok := token
		if tok == "" {
			tok = "<SET_STRONG_BEARER_TOKEN>"
		}
		snippet := fmt.Sprintf(
			"# Start A2A 1.0 server:\n%s serve-a2a --worker %s --addr %s --workspace-id %s --repo %q --token %q --state-file %q\n\n"+
				"# Agent Card discovery:\ncurl -s http://%s/.well-known/agent-card.json\n",
			binPath, workerID, addr, wsID, filepath.ToSlash(absRepo), tok, filepath.ToSlash(absState), addr)
		return snippet, "", nil
	default:
		return "", "", fmt.Errorf("unsupported --harness %q: expected opencode, claude, codex, cursor, or a2a", harness)
	}
}
